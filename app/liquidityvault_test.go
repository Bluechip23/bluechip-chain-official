package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"math/rand"
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmttypes "github.com/cometbft/cometbft/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	vestingtypes "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"bluechipChain/app"
	lvkeeper "bluechipChain/x/liquidityvault/keeper"
	liquidityvault "bluechipChain/x/liquidityvault/module"
	lvtypes "bluechipChain/x/liquidityvault/types"
)

// These tests run the liquidityvault module against the real app: real bank,
// auth and staking keepers, and a pool whose price moves when it is traded.

var denom = sdk.DefaultBondDenom

// xykPool is an adapter over a fee-less constant-product pool. It keeps its
// state in the app's store, so a rolled-back call rolls the pool back too.
type xykPool struct {
	app  *app.App
	addr sdk.AccAddress
	// onWithdraw runs inside withdraw_liquidity, as code the pool calls into.
	onWithdraw func(sdk.Context) error
}

// poolReserves: X bond-denom and Y creator-token reserves, LP the pool's
// liquidity units, Mod the module's units, Fees its uncollected fees.
type poolReserves struct{ X, Y, LP, Mod, Fees *big.Int }

func (p *xykPool) load(ctx context.Context) (r poolReserves) {
	bz := sdk.UnwrapSDKContext(ctx).KVStore(p.app.GetKey("wasm")).Get(p.addr)
	if err := json.Unmarshal(bz, &r); err != nil {
		panic(err)
	}
	return r
}

func (p *xykPool) save(ctx context.Context, r poolReserves) {
	bz, err := json.Marshal(r)
	if err != nil {
		panic(err)
	}
	sdk.UnwrapSDKContext(ctx).KVStore(p.app.GetKey("wasm")).Set(p.addr, bz)
}

// tradeTo moves the bond-denom reserve to x along the curve, as an outside
// trader would, minting or removing the coins they pay or take.
func (p *xykPool) tradeTo(t *testing.T, ctx sdk.Context, x int64) {
	t.Helper()
	r := p.load(ctx)
	k := new(big.Int).Mul(r.X, r.Y)
	diff := math.NewInt(x).Sub(math.NewIntFromBigInt(r.X))
	if diff.IsPositive() {
		require.NoError(t, p.app.BankKeeper.SendCoins(ctx, acc("trader"), p.addr, coins(diff)))
	} else if diff.IsNegative() {
		require.NoError(t, p.app.BankKeeper.SendCoins(ctx, p.addr, acc("trader"), coins(diff.Neg())))
	}
	r.X = big.NewInt(x)
	r.Y = new(big.Int).Quo(k, r.X)
	p.save(ctx, r)
}

func (p *xykPool) earnFees(t *testing.T, ctx sdk.Context, amount int64) {
	t.Helper()
	require.NoError(t, p.app.BankKeeper.SendCoins(ctx, acc("trader"), p.addr, coins(math.NewInt(amount))))
	r := p.load(ctx)
	r.Fees.Add(r.Fees, big.NewInt(amount))
	p.save(ctx, r)
}

func (p *xykPool) Execute(ctx sdk.Context, _, caller sdk.AccAddress, msg []byte, funds sdk.Coins) ([]byte, error) {
	var m struct {
		Provide  *struct{}                         `json:"provide_liquidity"`
		Collect  *struct{}                         `json:"collect_rewards"`
		Withdraw *lvtypes.WithdrawLiquidityPayload `json:"withdraw_liquidity"`
	}
	if err := json.Unmarshal(msg, &m); err != nil {
		return nil, err
	}
	bank, r := p.app.BankKeeper, p.load(ctx)
	switch {
	case m.Provide != nil:
		// A single-sided deposit equals swapping half and adding both sides:
		// the units minted are LP * (sqrt((X+a)/X) - 1).
		if err := bank.SendCoins(ctx, caller, p.addr, funds); err != nil {
			return nil, err
		}
		x := new(big.Int).Add(r.X, funds.AmountOf(denom).BigInt())
		units := new(big.Int).Mul(r.LP, r.LP)
		units.Mul(units, x).Quo(units, r.X).Sqrt(units).Sub(units, r.LP)
		r.X = x
		r.LP.Add(r.LP, units)
		r.Mod.Add(r.Mod, units)
		p.save(ctx, r)
		return nil, nil
	case m.Collect != nil:
		fees := math.NewIntFromBigInt(r.Fees)
		r.Fees = big.NewInt(0)
		p.save(ctx, r)
		if fees.IsZero() {
			return nil, nil
		}
		return nil, bank.SendCoins(ctx, p.addr, caller, coins(fees))
	case m.Withdraw != nil:
		units, err := lvtypes.ParseUint128(m.Withdraw.Liquidity)
		if err != nil {
			return nil, err
		}
		if units.BigInt().Cmp(r.Mod) > 0 {
			return nil, errors.New("not enough liquidity")
		}
		// X keeps (1 - u/LP)^2 of itself, rounded up.
		left := new(big.Int).Sub(r.LP, units.BigInt())
		keep := new(big.Int).Mul(left, left)
		keep.Mul(keep, r.X)
		den := new(big.Int).Mul(r.LP, r.LP)
		keep.Add(keep, new(big.Int).Sub(den, big.NewInt(1))).Quo(keep, den)
		out := math.NewIntFromBigInt(new(big.Int).Sub(r.X, keep))
		r.X, r.LP = keep, left
		r.Mod.Sub(r.Mod, units.BigInt())
		p.save(ctx, r)
		if p.onWithdraw != nil {
			if err := p.onWithdraw(ctx); err != nil {
				return nil, err
			}
		}
		if out.IsZero() {
			return nil, nil
		}
		return nil, bank.SendCoins(ctx, p.addr, caller, coins(out))
	}
	return nil, errors.New("unknown message")
}

func (p *xykPool) QuerySmart(ctx context.Context, _ sdk.AccAddress, _ []byte) ([]byte, error) {
	r := p.load(ctx)
	value := new(big.Int).Mul(r.X, r.Mod)
	value.Lsh(value, 1).Quo(value, r.LP)
	return json.Marshal(lvtypes.PositionResponse{Liquidity: r.Mod.String(), Value: value.String()})
}

func (p *xykPool) HasContractInfo(context.Context, sdk.AccAddress) bool { return true }

func acc(name string) sdk.AccAddress {
	return sdk.AccAddress((name + "--------------------")[:20])
}
func val(name string) sdk.ValAddress  { return sdk.ValAddress(acc(name)) }
func coin(amount int64) sdk.Coin      { return sdk.NewInt64Coin(denom, amount) }
func coins(amount math.Int) sdk.Coins { return sdk.NewCoins(sdk.NewCoin(denom, amount)) }
func noMinimum() math.Int             { return math.ZeroInt() }

const startBalance = int64(1e15)

type env struct {
	*app.App
	t    *testing.T
	ctx  sdk.Context
	k    lvkeeper.Keeper
	msgs stakingtypes.MsgServer
	pool *xykPool
	id   uint64
}

// newApp boots the app through InitChain and one block.
func newApp(t *testing.T) (*app.App, sdk.Context) {
	t.Helper()
	// The wasm VM locks its directory, which the app takes from this global.
	home := app.DefaultNodeHome
	app.DefaultNodeHome = t.TempDir()
	t.Cleanup(func() { app.DefaultNodeHome = home })

	bApp, err := app.New(log.NewNopLogger(), dbm.NewMemDB(), nil, true,
		simtestutil.AppOptionsMap{flags.FlagHome: app.DefaultNodeHome}, baseapp.SetChainID("test"))
	require.NoError(t, err)

	pubKey, err := cryptocodec.ToCmtPubKeyInterface(ed25519.GenPrivKeyFromSecret([]byte("genesis")).PubKey())
	require.NoError(t, err)
	valSet := cmttypes.NewValidatorSet([]*cmttypes.Validator{cmttypes.NewValidator(pubKey, 1)})
	var accounts []authtypes.GenesisAccount
	var balances []banktypes.Balance
	for i, name := range []string{"genesis", "val1", "val2", "val3", "alice", "bob", "carol", "trader"} {
		accounts = append(accounts, authtypes.NewBaseAccount(acc(name), nil, uint64(i), 0))
		balances = append(balances, banktypes.Balance{Address: acc(name).String(), Coins: sdk.NewCoins(coin(startBalance))})
	}
	genesis, err := simtestutil.GenesisStateWithValSet(bApp.AppCodec(), bApp.DefaultGenesis(), valSet, accounts, balances...)
	require.NoError(t, err)
	bz, err := json.Marshal(genesis)
	require.NoError(t, err)

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = bApp.InitChain(&abci.RequestInitChain{ChainId: "test", Time: now, ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: bz})
	require.NoError(t, err)
	_, err = bApp.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 1, Time: now})
	require.NoError(t, err)
	_, err = bApp.Commit()
	require.NoError(t, err)
	return bApp, bApp.NewUncachedContext(false, cmtproto.Header{Height: 2, Time: now, ChainID: "test"})
}

// setup adds three validators with 1000 self-staked each, vaults funded with
// deposit each, and a registered pool of 1e9 / 1e9.
func setup(t *testing.T, deposit int64) *env {
	t.Helper()
	bApp, ctx := newApp(t)
	e := &env{App: bApp, t: t, ctx: ctx, k: bApp.LiquidityvaultKeeper, msgs: stakingkeeper.NewMsgServerImpl(bApp.StakingKeeper)}
	for _, name := range []string{"val1", "val2", "val3"} {
		msg, err := stakingtypes.NewMsgCreateValidator(val(name).String(), ed25519.GenPrivKeyFromSecret([]byte(name)).PubKey(), coin(1000),
			stakingtypes.Description{Moniker: name}, stakingtypes.NewCommissionRates(math.LegacyNewDecWithPrec(5, 2), math.LegacyOneDec(), math.LegacyOneDec()), math.OneInt())
		require.NoError(t, err)
		_, err = e.msgs.CreateValidator(ctx, msg)
		require.NoError(t, err)
		require.NoError(t, e.k.Deposit(ctx, val(name), coin(deposit)))
	}

	e.pool = &xykPool{app: bApp, addr: acc("pool")}
	require.NoError(t, bApp.BankKeeper.SendCoins(ctx, acc("trader"), e.pool.addr, sdk.NewCoins(coin(1e9))))
	e.pool.save(ctx, poolReserves{X: big.NewInt(1e9), Y: big.NewInt(1e9), LP: big.NewInt(1e9), Mod: big.NewInt(0), Fees: big.NewInt(0)})
	e.k.SetWasmKeeper(e.pool)
	id, err := e.k.RegisterPool(ctx, e.pool.addr.String(), "test pool")
	require.NoError(t, err)
	e.id = id
	return e
}

func (e *env) balance(name string) int64 {
	return e.BankKeeper.GetBalance(e.ctx, acc(name), denom).Amount.Int64()
}

func (e *env) allocate(name string, amount int64) math.Int {
	e.t.Helper()
	got, err := e.k.AllocateToPool(e.ctx, val(name), e.id, coin(amount), noMinimum())
	require.NoError(e.t, err)
	return got
}

// exit deallocates and settles, returning what the operator was paid.
func (e *env) exit(name string, amount math.Int) int64 {
	e.t.Helper()
	before := e.balance(name)
	_, err := e.k.DeallocateFromPool(e.ctx, val(name), e.id, amount, noMinimum())
	require.NoError(e.t, err)
	e.advance(lvtypes.DefaultDeallocationGracePeriod)
	require.Empty(e.t, e.k.GetPendingDeallocations(e.ctx, val(name)))
	return e.balance(name) - before
}

// advance moves time forward and runs the module's end blocker.
func (e *env) advance(d time.Duration) {
	e.ctx = e.ctx.WithBlockTime(e.ctx.BlockTime().Add(d))
	e.k.EndBlocker(e.ctx)
}

func (e *env) delegate(name, validator string, amount int64) error {
	_, err := e.msgs.Delegate(e.ctx, stakingtypes.NewMsgDelegate(acc(name).String(), val(validator).String(), coin(amount)))
	return err
}

func (e *env) undelegate(name, validator string, amount int64) error {
	_, err := e.msgs.Undelegate(e.ctx, stakingtypes.NewMsgUndelegate(acc(name).String(), val(validator).String(), coin(amount)))
	return err
}

// slash removes tokens without touching shares, which is all that slashing
// does to a validator's exchange rate.
func (e *env) slash(validator string, tokens int64) {
	e.t.Helper()
	v, err := e.StakingKeeper.GetValidator(e.ctx, val(validator))
	require.NoError(e.t, err)
	_, err = e.StakingKeeper.RemoveValidatorTokens(e.ctx, v, math.NewInt(tokens))
	require.NoError(e.t, err)
}

func (e *env) checkSolvent(step string) {
	e.t.Helper()
	for _, invariant := range []sdk.Invariant{lvkeeper.ModuleAccountInvariant(e.k), lvkeeper.PoolSharesInvariant(e.k)} {
		msg, broken := invariant(e.ctx)
		require.False(e.t, broken, "after %s: %s", step, msg)
	}
}

func TestVaultSurvivesAccountSquatting(t *testing.T) {
	module := authtypes.NewModuleAddress(lvtypes.ModuleName)
	squatters := map[string]func(*app.App, sdk.Context) sdk.AccountI{
		"plain account": func(a *app.App, ctx sdk.Context) sdk.AccountI {
			return a.AccountKeeper.NewAccountWithAddress(ctx, module)
		},
		"permanently locked vesting account": func(a *app.App, ctx sdk.Context) sdk.AccountI {
			base := a.AccountKeeper.NewAccountWithAddress(ctx, module).(*authtypes.BaseAccount)
			vesting, err := vestingtypes.NewPermanentLockedAccount(base, sdk.NewCoins(coin(1)))
			require.NoError(t, err)
			return vesting
		},
	}
	for name, squat := range squatters {
		t.Run(name, func(t *testing.T) {
			bApp, ctx := newApp(t)
			k := bApp.LiquidityvaultKeeper

			// Rewind to a chain that has not run the module's InitGenesis.
			bApp.AccountKeeper.RemoveAccount(ctx, bApp.AccountKeeper.GetAccount(ctx, module))
			squatter := squat(bApp, ctx)
			bApp.AccountKeeper.SetAccount(ctx, squatter)
			require.NoError(t, bApp.BankKeeper.SendCoins(ctx, acc("trader"), module, sdk.NewCoins(coin(1))))
			validators, err := bApp.StakingKeeper.GetAllValidators(ctx)
			require.NoError(t, err)
			operator, err := sdk.ValAddressFromBech32(validators[0].OperatorAddress)
			require.NoError(t, err)
			require.NoError(t, bApp.BankKeeper.SendCoins(ctx, acc("alice"), sdk.AccAddress(operator), sdk.NewCoins(coin(100))))
			require.Panics(t, func() { _ = k.Deposit(ctx, operator, coin(100)) })

			liquidityvault.InitGenesis(ctx, k, *lvtypes.DefaultGenesis())

			require.NoError(t, k.Deposit(ctx, operator, coin(100)))
			got := bApp.AccountKeeper.GetModuleAccount(ctx, lvtypes.ModuleName)
			require.Equal(t, squatter.GetAccountNumber(), got.GetAccountNumber())
			require.Equal(t, int64(101), bApp.BankKeeper.SpendableCoins(ctx, module).AmountOf(denom).Int64())
		})
	}
}

func TestLargeAllocationTakesNothingFromHolders(t *testing.T) {
	alone := setup(t, 3e9)
	want := alone.exit("val1", alone.allocate("val1", 5e8))

	e := setup(t, 3e9)
	first := e.allocate("val1", 5e8)
	second := e.allocate("val2", 2e9) // twice the pool's reserve: a large price move
	require.LessOrEqual(t, e.exit("val2", second), int64(2e9), "a round trip must not profit")
	require.InDelta(t, want, e.exit("val1", first), 2)
	e.checkSolvent("exits")
}

func TestPriceManipulationDoesNotChangeShares(t *testing.T) {
	e := setup(t, 1e9)
	e.allocate("val1", 1e8)
	poolBefore := e.pool.load(e.ctx)

	// Whatever the price when val2 joins, its stake is the units it added.
	e.pool.tradeTo(t, e.ctx, 1e8)
	got := e.allocate("val2", 1e7)
	added := new(big.Int).Sub(e.pool.load(e.ctx).Mod, poolBefore.Mod)
	require.Equal(t, added.String(), got.String())
}

func TestSlippageLimits(t *testing.T) {
	e := setup(t, 1e9)
	fair := e.allocate("val1", 1e8)

	// Allocation sandwiched by a trader who made the bond side expensive.
	e.pool.tradeTo(t, e.ctx, 4e9)
	cacheCtx, _ := e.ctx.CacheContext()
	_, err := e.k.AllocateToPool(cacheCtx, val("val2"), e.id, coin(1e8), fair.MulRaw(9).QuoRaw(10))
	require.ErrorIs(t, err, lvtypes.ErrSlippage)
	e.pool.tradeTo(t, e.ctx, 11e8)

	// Exit sandwiched in the settlement block: nothing moves, the entry is
	// retried, and it settles once the price is back.
	before, reserves := e.balance("val1"), e.pool.load(e.ctx)
	_, err = e.k.DeallocateFromPool(e.ctx, val("val1"), e.id, fair, math.NewInt(9e7))
	require.NoError(t, err)
	e.pool.tradeTo(t, e.ctx, 1e8)
	manipulated := e.pool.load(e.ctx)
	e.advance(lvtypes.DefaultDeallocationGracePeriod)
	require.Equal(t, before, e.balance("val1"))
	require.Equal(t, manipulated, e.pool.load(e.ctx))
	require.Len(t, e.k.GetPendingDeallocations(e.ctx, val("val1")), 1)
	e.checkSolvent("rejected settlement")

	e.pool.tradeTo(t, e.ctx, reserves.X.Int64())
	e.advance(time.Hour)
	require.GreaterOrEqual(t, e.balance("val1")-before, int64(9e7))
	require.Empty(t, e.k.GetPendingDeallocations(e.ctx, val("val1")))
}

func TestFeesBelongToWhoEarnedThem(t *testing.T) {
	e := setup(t, 1e9)
	for _, name := range []string{"val1", "val2"} {
		require.NoError(t, e.k.SetRewardShare(e.ctx, val(name), math.LegacyZeroDec()))
	}
	mine := e.allocate("val1", 1e6)
	e.pool.earnFees(t, e.ctx, 1_000_000)

	// val2 joins with far more and collects at once.
	e.allocate("val2", 9e8)
	before := e.balance("val2")
	_, err := e.k.CollectPoolRewards(e.ctx, val("val2"), e.id)
	require.NoError(t, err)
	require.Equal(t, before, e.balance("val2"))

	// Leaving also pays the fees earned until then.
	e.pool.earnFees(t, e.ctx, 5)
	require.Greater(t, e.exit("val1", mine), int64(999_000+999_990))
	e.checkSolvent("exit")
}

func TestNewDelegatorGetsNoShareOfCollectedFees(t *testing.T) {
	e := setup(t, 1e9)
	e.allocate("val1", 1e6)
	e.allocate("val2", 1e6)
	e.pool.earnFees(t, e.ctx, 1_000_000)

	// val2 collects for the pool, which leaves val1's cut unsettled. Whoever
	// delegates to val1 now arrived after those fees were collected.
	_, err := e.k.CollectPoolRewards(e.ctx, val("val2"), e.id)
	require.NoError(t, err)
	require.NoError(t, e.delegate("alice", "val1", 1e9))
	claimable, err := e.k.ClaimableReward(e.ctx, acc("alice"), val("val1"))
	require.NoError(t, err)
	require.True(t, claimable.IsZero(), "got %s", claimable)

	claimable, err = e.k.ClaimableReward(e.ctx, acc("val1"), val("val1"))
	require.NoError(t, err)
	require.InDelta(t, 250_000, claimable.Int64(), 500)
}

func TestLoweringRewardShareIsNotRetroactive(t *testing.T) {
	e := setup(t, 1e9)
	require.NoError(t, e.k.SetRewardShare(e.ctx, val("val1"), math.LegacyOneDec()))
	require.NoError(t, e.delegate("alice", "val1", 9000)) // 90% of the stake
	e.allocate("val1", 1e6)
	e.pool.earnFees(t, e.ctx, 1_000_000)

	require.NoError(t, e.k.SetRewardShare(e.ctx, val("val1"), math.LegacyZeroDec()))
	_, err := e.k.CollectPoolRewards(e.ctx, val("val1"), e.id)
	require.NoError(t, err)

	claimable, err := e.k.ClaimableReward(e.ctx, acc("alice"), val("val1"))
	require.NoError(t, err)
	require.InDelta(t, 900_000, claimable.Int64(), 1)
}

func TestRewardsStaySolventAfterSlashing(t *testing.T) {
	// A fractional tokens-per-share rate makes every tiny undelegation leave
	// rounding behind for whoever remains.
	e := setup(t, 1e9)
	require.NoError(t, e.k.SetRewardShare(e.ctx, val("val1"), math.LegacyOneDec()))
	e.allocate("val1", 1e6)
	for _, name := range []string{"alice", "bob"} {
		require.NoError(t, e.delegate(name, "val1", 1000))
	}
	e.slash("val1", 30)
	for _, name := range []string{"val1", "alice", "bob"} {
		require.NoError(t, e.undelegate(name, "val1", 988))
	}
	e.pool.earnFees(t, e.ctx, 1_000_000)
	_, err := e.k.CollectPoolRewards(e.ctx, val("val1"), e.id)
	require.NoError(t, err)

	var paid int64
	for _, name := range []string{"val1", "alice", "bob"} {
		if name != "bob" {
			for i := 0; i < 6 && e.undelegate(name, "val1", 1) == nil; i++ {
			}
		}
		payout, err := e.k.ClaimVaultRewards(e.ctx, acc(name), val("val1"))
		require.NoError(t, err)
		paid += payout.Amount.Int64()
		e.checkSolvent("claim by " + name)
	}
	require.LessOrEqual(t, paid, int64(1_000_000))
}

func TestReentrantDepositIsNotCountedTwice(t *testing.T) {
	e := setup(t, 1e9)
	units := e.allocate("val1", 1e6)
	server := lvkeeper.NewMsgServerImpl(e.k)
	var inner error
	e.pool.onWithdraw = func(ctx sdk.Context) error {
		_, inner = server.Deposit(ctx, &lvtypes.MsgDeposit{ValidatorAddress: val("val2").String(), Amount: coin(1e8)})
		return nil
	}
	require.LessOrEqual(t, e.exit("val1", units), int64(1e6))
	require.ErrorIs(t, inner, lvtypes.ErrReentrantCall)
	e.checkSolvent("reentrant exit")

	e.pool.onWithdraw = nil
	_, err := server.Deposit(e.ctx, &lvtypes.MsgDeposit{ValidatorAddress: val("val2").String(), Amount: coin(1)})
	require.NoError(t, err)
}

// hostilePool answers everything with nonsense or a panic.
type hostilePool struct {
	*xykPool
	response string
}

func (hostilePool) Execute(sdk.Context, sdk.AccAddress, sdk.AccAddress, []byte, sdk.Coins) ([]byte, error) {
	panic("contract exploded")
}

func (p hostilePool) QuerySmart(context.Context, sdk.AccAddress, []byte) ([]byte, error) {
	return []byte(p.response), nil
}

func TestChainKeepsRunningThroughFailures(t *testing.T) {
	huge := new(big.Int).Lsh(big.NewInt(1), 255).String()
	for name, response := range map[string]string{
		"oversized value":     `{"liquidity":"1","value":"` + huge + `"}`,
		"oversized liquidity": `{"liquidity":"` + huge + `","value":"1"}`,
		"negative value":      `{"liquidity":"1","value":"-1"}`,
		"missing liquidity":   `{"value":"1"}`,
		"not json":            `boom`,
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, 1e9)
			units := e.allocate("val1", 1e6)
			_, err := e.k.DeallocateFromPool(e.ctx, val("val1"), e.id, units, noMinimum())
			require.NoError(t, err)
			_, err = e.k.InitiateWithdrawal(e.ctx, val("val2"), coin(1e9))
			require.NoError(t, err)

			// Break the pool, and leave the module unable to pay val2.
			e.k.SetWasmKeeper(hostilePool{e.pool, response})
			module := authtypes.NewModuleAddress(lvtypes.ModuleName)
			held := e.BankKeeper.GetBalance(e.ctx, module, denom)
			require.NoError(t, e.BankKeeper.SendCoins(e.ctx, module, acc("trader"), sdk.NewCoins(held)))

			// Whole blocks through the app, across every due time.
			height, now := int64(2), e.ctx.BlockTime()
			block := func(d time.Duration) {
				now = now.Add(d)
				_, err := e.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Time: now, Hash: []byte{byte(height)}})
				require.NoError(t, err)
				_, err = e.Commit()
				require.NoError(t, err)
				height++
			}
			for i := 0; i < 12; i++ {
				block(10 * time.Hour)
			}
			ctx := e.NewUncachedContext(false, cmtproto.Header{Height: height, Time: now})
			require.Len(t, e.k.GetPendingWithdrawals(ctx, val("val2")), 1, "an unpaid withdrawal must stay queued")
			require.Len(t, e.k.GetPendingDeallocations(ctx, val("val1")), 1)
			require.NotEmpty(t, e.k.GetValuePostHistory(ctx, val("val1")).Posts)

			// Once both recover, everyone is paid.
			e.k.SetWasmKeeper(e.pool)
			require.NoError(t, e.BankKeeper.SendCoins(ctx, acc("trader"), module, sdk.NewCoins(held)))
			before := e.BankKeeper.GetBalance(ctx, acc("val2"), denom)
			block(2 * time.Hour)
			ctx = e.NewUncachedContext(false, cmtproto.Header{Height: height, Time: now})
			require.Empty(t, e.k.GetPendingWithdrawals(ctx, val("val2")))
			require.Empty(t, e.k.GetPendingDeallocations(ctx, val("val1")))
			require.Equal(t, before.AddAmount(math.NewInt(1e9)), e.BankKeeper.GetBalance(ctx, acc("val2"), denom))
		})
	}
}

func TestShortfallIsSharedNotRaced(t *testing.T) {
	e := setup(t, 1e9)
	a, b := e.allocate("val1", 1e6), e.allocate("val2", 1e6)

	// The contract loses half the module's liquidity.
	r := e.pool.load(e.ctx)
	r.Mod.Rsh(r.Mod, 1)
	e.pool.save(e.ctx, r)

	_, err := e.k.AllocateToPool(e.ctx, val("val3"), e.id, coin(1e6), noMinimum())
	require.ErrorIs(t, err, lvtypes.ErrPoolUndercollateralized)
	first, second := e.exit("val1", a), e.exit("val2", b)
	require.InDelta(t, first, second, float64(first)/100)
	require.InDelta(t, 5e5, first, 5e4)
}

// TestRandomOperationsStaySolvent drives random staking, vault and pool
// activity and checks after every step that the module can pay everything it
// owes, then that everybody can actually get out.
func TestRandomOperationsStaySolvent(t *testing.T) {
	for seed := int64(1); seed <= 6; seed++ {
		e := setup(t, 1e9)
		rng := rand.New(rand.NewSource(seed))
		validators := []string{"val1", "val2", "val3"}
		delegators := []string{"alice", "bob", "carol", "val1", "val2", "val3"}
		done := map[string]int{}
		var fees, claimed int64

		steps := map[string]func(v, d string) error{
			"allocate": func(v, _ string) error {
				_, err := e.k.AllocateToPool(e.ctx, val(v), e.id, coin(1+rng.Int63n(1e7)), noMinimum())
				return err
			},
			"deallocate": func(v, _ string) error {
				p, found := e.k.GetPosition(e.ctx, val(v), e.id)
				if !found {
					return errors.New("no position")
				}
				free := p.Shares.Sub(e.k.GetPendingShares(e.ctx, val(v), e.id))
				if !free.IsPositive() {
					return errors.New("all queued")
				}
				_, err := e.k.DeallocateFromPool(e.ctx, val(v), e.id, math.NewInt(1+rng.Int63n(free.Int64())), noMinimum())
				return err
			},
			"collect": func(v, _ string) error { _, err := e.k.CollectPoolRewards(e.ctx, val(v), e.id); return err },
			"claim": func(v, d string) error {
				c, err := e.k.ClaimVaultRewards(e.ctx, acc(d), val(v))
				if err == nil {
					claimed += c.Amount.Int64()
				}
				return err
			},
			"share": func(v, _ string) error {
				return e.k.SetRewardShare(e.ctx, val(v), math.LegacyNewDecWithPrec(rng.Int63n(101), 2))
			},
			"withdraw": func(v, _ string) error {
				_, err := e.k.InitiateWithdrawal(e.ctx, val(v), coin(1+rng.Int63n(1e7)))
				return err
			},
			"fees": func(_, _ string) error {
				n := 1 + rng.Int63n(1e6)
				fees += n
				e.pool.earnFees(t, e.ctx, n)
				return nil
			},
			"trade":      func(_, _ string) error { e.pool.tradeTo(t, e.ctx, 1e8+rng.Int63n(3e9)); return nil },
			"delegate":   func(v, d string) error { return e.delegate(d, v, 1+rng.Int63n(50)) },
			"undelegate": func(v, d string) error { return e.undelegate(d, v, 1+rng.Int63n(40)) },
			"redelegate": func(v, d string) error {
				dst := validators[rng.Intn(3)]
				_, err := e.msgs.BeginRedelegate(e.ctx, stakingtypes.NewMsgBeginRedelegate(acc(d).String(), val(v).String(), val(dst).String(), coin(1+rng.Int63n(40))))
				return err
			},
			"slash": func(v, _ string) error {
				s, err := e.StakingKeeper.GetValidator(e.ctx, val(v))
				if err != nil || s.Tokens.LT(math.NewInt(20)) {
					return errors.New("too small")
				}
				e.slash(v, 1+rng.Int63n(9))
				return nil
			},
			"time": func(_, _ string) error { e.advance(time.Duration(rng.Int63n(int64(60 * time.Hour)))); return nil },
		}
		names := make([]string, 0, len(steps))
		for _, n := range []string{"allocate", "deallocate", "collect", "claim", "share", "withdraw", "fees", "trade", "delegate", "undelegate", "redelegate", "slash", "time"} {
			names = append(names, n)
		}
		for i := 0; i < 500; i++ {
			name := names[rng.Intn(len(names))]
			v, d := validators[rng.Intn(3)], delegators[rng.Intn(len(delegators))]
			// Commit only what succeeds, like a transaction.
			parent := e.ctx
			cacheCtx, write := parent.CacheContext()
			e.ctx = cacheCtx
			err := steps[name](v, d)
			now := e.ctx.BlockTime()
			e.ctx = parent
			if err == nil {
				write()
				e.ctx = parent.WithBlockTime(now)
				done[name]++
			}
			e.checkSolvent(name)
		}
		for _, n := range names {
			require.Positive(t, done[n], "seed %d never managed to %s", seed, n)
		}

		// Everybody leaves.
		e.advance(100 * time.Hour)
		for _, v := range validators {
			if p, found := e.k.GetPosition(e.ctx, val(v), e.id); found {
				e.exit(v, p.Shares)
			}
			vault, _ := e.k.GetVault(e.ctx, val(v))
			if vault.Balance.IsPositive() {
				_, err := e.k.InitiateWithdrawal(e.ctx, val(v), sdk.NewCoin(denom, vault.Balance))
				require.NoError(t, err)
			}
			for _, d := range delegators {
				c, err := e.k.ClaimVaultRewards(e.ctx, acc(d), val(v))
				require.NoError(t, err)
				claimed += c.Amount.Int64()
			}
		}
		e.advance(100 * time.Hour)
		e.checkSolvent("everybody leaving")
		require.LessOrEqual(t, claimed, fees)
		left := e.BankKeeper.GetBalance(e.ctx, authtypes.NewModuleAddress(lvtypes.ModuleName), denom).Amount.Int64()
		require.Less(t, left, int64(2000), "only rounding dust may remain")
	}
}
