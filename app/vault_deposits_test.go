package app_test

import (
	"math/big"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	lvkeeper "bluechipChain/x/liquidityvault/keeper"
	liquidityvault "bluechipChain/x/liquidityvault/module"
	lvtypes "bluechipChain/x/liquidityvault/types"
)

// Delegators' deposits in vaults, against the real app (see
// liquidityvault_test.go for the setup).

func batchOf(validator string, id uint64) lvtypes.Fund {
	return lvtypes.Fund{Validator: val(validator), BatchID: id}
}

func deposits(e *env, name string) []lvtypes.VaultDeposit {
	var mine []lvtypes.VaultDeposit
	for _, deposit := range e.k.GetAllDeposits(e.ctx) {
		if deposit.DepositorAddress == acc(name).String() {
			mine = append(mine, deposit)
		}
	}
	return mine
}

func (e *env) deposit(name, validator string, amount int64) lvtypes.Fund {
	e.t.Helper()
	id, err := e.k.DepositToVault(e.ctx, acc(name), val(validator), coin(amount))
	require.NoError(e.t, err)
	return batchOf(validator, id)
}

func (e *env) invest(fund lvtypes.Fund, amount int64) math.Int {
	e.t.Helper()
	got, err := e.k.AllocateToPool(e.ctx, fund, e.id, coin(amount), noMinimum())
	require.NoError(e.t, err)
	return got
}

// leave takes a whole deposit out and returns everything that was paid.
func (e *env) leave(name string, fund lvtypes.Fund) int64 {
	e.t.Helper()
	before := e.balance(name)
	deposit, found := e.k.GetDeposit(e.ctx, acc(name), fund)
	require.True(e.t, found)
	_, _, err := e.k.WithdrawFromVault(e.ctx, acc(name), fund, deposit.Shares, nil)
	require.NoError(e.t, err)
	e.advance(lvtypes.DefaultDeallocationGracePeriod)
	e.checkSolvent("leaving")
	return e.balance(name) - before
}

func TestDepositorsShareGainsAndLossesByStake(t *testing.T) {
	for name, price := range map[string]int64{"loss": 25e7, "gain": 4e9} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, 1e9)
			fund := e.deposit("alice", "val1", 1e7)
			require.Equal(t, fund, e.deposit("bob", "val1", 3e7))
			e.invest(fund, 3e7) // a quarter stays in cash
			e.pool.tradeTo(t, e.ctx, price)

			alice, bob := e.leave("alice", fund), e.leave("bob", fund)
			require.InDelta(t, 3*alice, bob, float64(bob)/100)
			if name == "loss" {
				require.Less(t, alice, int64(1e7))
			} else {
				require.Greater(t, alice, int64(1e7))
			}
			_, found := e.k.GetBatch(e.ctx, fund)
			require.False(t, found)
		})
	}
}

func TestJoiningAnInvestedVaultCannotTakeFromEarlierDepositors(t *testing.T) {
	e := setup(t, 1e9)
	first := e.deposit("alice", "val1", 1e8)
	e.invest(first, 1e8)
	e.pool.earnFees(t, e.ctx, 1_000_000)
	fair, _ := e.ctx.CacheContext()
	want := (&env{App: e.App, t: t, ctx: fair, k: e.k, pool: e.pool, id: e.id}).leave("alice", first)

	// Crash the price, join, restore it, leave.
	price := e.pool.load(e.ctx).X.Int64()
	e.pool.tradeTo(t, e.ctx, 1e7)
	second := e.deposit("bob", "val1", 5e8)
	require.NotEqual(t, first, second)
	e.pool.tradeTo(t, e.ctx, price)
	require.Equal(t, int64(5e8), e.leave("bob", second))
	require.InDelta(t, want, e.leave("alice", first), 2)
}

func TestDepositFeesAndCommission(t *testing.T) {
	e := setup(t, 1e9)
	require.NoError(t, e.k.SetRewardShare(e.ctx, val("val1"), math.LegacyNewDecWithPrec(8, 1)))
	fund := e.deposit("alice", "val1", 1e7)
	require.Equal(t, fund, e.deposit("bob", "val1", 3e7))
	e.invest(fund, 4e7)
	e.pool.earnFees(t, e.ctx, 1_000_000)

	// A cut to the share applies only to later fees.
	require.NoError(t, e.k.SetRewardShare(e.ctx, val("val1"), math.LegacyZeroDec()))
	e.pool.earnFees(t, e.ctx, 500_000)
	operator := e.balance("val1")
	_, err := e.k.CollectPoolRewards(e.ctx, val("val1"), e.id)
	require.NoError(t, err)
	require.InDelta(t, 200_000+500_000, e.balance("val1")-operator, 2)

	for name, want := range map[string]int64{"alice": 200_000, "bob": 600_000} {
		paid, err := e.k.ClaimDepositRewards(e.ctx, acc(name), fund)
		require.NoError(t, err)
		require.InDelta(t, want, paid.Amount.Int64(), 1)
		again, err := e.k.ClaimDepositRewards(e.ctx, acc(name), fund)
		require.NoError(t, err)
		require.True(t, again.IsZero())
		e.checkSolvent("claim")
	}

	// val1's stakers get nothing from money that is not the operator's.
	claimable, err := e.k.ClaimableReward(e.ctx, acc("val1"), val("val1"))
	require.NoError(t, err)
	require.True(t, claimable.IsZero())
}

func TestValidatorCannotTakeDepositorsMoney(t *testing.T) {
	e := setup(t, 1e6)
	fund := e.deposit("alice", "val1", 1e8)
	_, err := e.k.InitiateWithdrawal(e.ctx, val("val1"), coin(1e6+1))
	require.ErrorIs(t, err, lvtypes.ErrInsufficientVaultBalance)
	_, err = e.k.AllocateToPool(e.ctx, lvtypes.OperatorFund(val("val1")), e.id, coin(1e6+1), noMinimum())
	require.ErrorIs(t, err, lvtypes.ErrInvalidAllocation)
	_, err = e.k.AllocateToPool(e.ctx, batchOf("val2", fund.BatchID), e.id, coin(1), noMinimum())
	require.ErrorIs(t, err, lvtypes.ErrBatchNotFound)
	_, _, err = e.k.WithdrawFromVault(e.ctx, acc("val1"), fund, math.NewInt(1e8), nil)
	require.ErrorIs(t, err, lvtypes.ErrDepositNotFound)

	// What the validator takes out of a pool returns to the batch.
	units := e.invest(fund, 1e8)
	before := e.balance("val1")
	_, err = e.k.DeallocateFromPool(e.ctx, fund, e.id, units, noMinimum())
	require.NoError(t, err)
	e.advance(lvtypes.DefaultDeallocationGracePeriod)
	require.Equal(t, before, e.balance("val1"))
	batch, _ := e.k.GetBatch(e.ctx, fund)
	require.InDelta(t, 1e8, batch.Cash.Int64(), 2)

	// Once a depositor is leaving, the validator has no say over their part.
	e.invest(fund, batch.Cash.Int64())
	_, exit, err := e.k.WithdrawFromVault(e.ctx, acc("alice"), fund, math.NewInt(1e8), nil)
	require.NoError(t, err)
	_, err = e.k.DeallocateFromPool(e.ctx, batchOf("val1", exit), e.id, math.OneInt(), noMinimum())
	require.ErrorIs(t, err, lvtypes.ErrBatchNotFound)
	_, err = e.k.AllocateToPool(e.ctx, batchOf("val1", exit), e.id, coin(1), noMinimum())
	require.ErrorIs(t, err, lvtypes.ErrBatchNotFound)
}

func TestLeavingWhileTheValidatorIsAlsoTakingLiquidityOut(t *testing.T) {
	e := setup(t, 1e9)
	fund := e.deposit("alice", "val1", 5e7)
	e.deposit("bob", "val1", 5e7)
	units := e.invest(fund, 1e8)
	_, err := e.k.DeallocateFromPool(e.ctx, fund, e.id, units, math.NewInt(9e7))
	require.NoError(t, err)
	before := e.balance("alice")
	_, _, err = e.k.WithdrawFromVault(e.ctx, acc("alice"), fund, math.NewInt(5e7), nil)
	require.NoError(t, err)
	e.checkSolvent("leaving mid-queue")
	e.advance(lvtypes.DefaultDeallocationGracePeriod)

	// Whoever's part leaves the pool first gets the better price.
	alice := e.balance("alice") - before
	batch, _ := e.k.GetBatch(e.ctx, fund)
	require.InDelta(t, 5e7, alice, 1e6)
	require.InDelta(t, 1e8, alice+batch.Cash.Int64(), 2)
	require.Empty(t, e.k.GetAllPendingDeallocations(e.ctx))
	e.checkSolvent("settlement")

	// An entry left behind by a batch that no longer exists just disappears.
	again := e.invest(fund, batch.Cash.Int64())
	_, err = e.k.DeallocateFromPool(e.ctx, fund, e.id, again, noMinimum())
	require.NoError(t, err)
	require.InDelta(t, batch.Cash.Int64(), e.leave("bob", fund), 2)
	require.Empty(t, e.k.GetAllPendingDeallocations(e.ctx))
	require.Empty(t, e.k.GetAllBatches(e.ctx))
}

func TestBrokenPoolOnlyHoldsBackItsOwnPart(t *testing.T) {
	e := setup(t, 1e9)
	fund := e.deposit("alice", "val1", 1e8)
	e.invest(fund, 6e7)
	e.k.SetWasmKeeper(hostilePool{e.pool, `boom`})

	require.Equal(t, int64(4e7), e.leave("alice", fund))
	for i := 0; i < 30; i++ {
		e.advance(time.Hour)
	}
	require.Empty(t, e.k.GetAllPendingDeallocations(e.ctx), "given up after enough attempts")
	e.checkSolvent("giving up")

	// The pool recovers: naming the exit batch tries again, with a new limit.
	e.k.SetWasmKeeper(e.pools)
	exit := batchOf("val1", deposits(e, "alice")[0].BatchId)
	require.NotEqual(t, fund, exit)
	_, _, err := e.k.WithdrawFromVault(e.ctx, acc("bob"), exit, math.OneInt(), nil)
	require.ErrorIs(t, err, lvtypes.ErrDepositNotFound)
	limit := []lvtypes.PoolMinimum{{PoolId: e.id, MinAmount: math.NewInt(59e6)}}
	_, _, err = e.k.WithdrawFromVault(e.ctx, acc("alice"), exit, math.ZeroInt(), limit)
	require.NoError(t, err)
	_, _, err = e.k.WithdrawFromVault(e.ctx, acc("alice"), exit, math.ZeroInt(), nil)
	require.ErrorIs(t, err, lvtypes.ErrInvalidWithdrawal)
	before := e.balance("alice")
	e.advance(lvtypes.DefaultDeallocationGracePeriod)
	require.InDelta(t, 6e7, e.balance("alice")-before, 2)
	require.Empty(t, e.k.GetAllBatches(e.ctx))
}

func TestExitMinimumHoldsWhileThePoolPaysLess(t *testing.T) {
	e := setup(t, 1e9)
	fund := e.deposit("alice", "val1", 1e8)
	e.invest(fund, 1e8)
	limit := func(pool uint64) []lvtypes.PoolMinimum {
		return []lvtypes.PoolMinimum{{PoolId: pool, MinAmount: math.NewInt(9e7)}}
	}
	cacheCtx, _ := e.ctx.CacheContext()
	_, _, err := e.k.WithdrawFromVault(cacheCtx, acc("alice"), fund, math.NewInt(1e8), limit(99))
	require.ErrorIs(t, err, lvtypes.ErrInvalidWithdrawal)
	_, _, err = e.k.WithdrawFromVault(e.ctx, acc("alice"), fund, math.NewInt(1e8), limit(e.id))
	require.NoError(t, err)

	price, before := e.pool.load(e.ctx).X.Int64(), e.balance("alice")
	e.pool.tradeTo(t, e.ctx, 1e8)
	e.advance(lvtypes.DefaultDeallocationGracePeriod)
	require.Equal(t, before, e.balance("alice"))
	e.pool.tradeTo(t, e.ctx, price)
	e.advance(time.Hour)
	require.InDelta(t, 1e8, e.balance("alice")-before, 2)
}

func TestDepositRules(t *testing.T) {
	e := setup(t, 1e9)
	_, err := e.k.DepositToVault(e.ctx, acc("alice"), val("val1"), coin(999_999))
	require.ErrorIs(t, err, lvtypes.ErrInvalidDeposit)
	_, err = e.k.DepositToVault(e.ctx, acc("alice"), val("val1"), sdk.NewInt64Coin("other", 1e7))
	require.ErrorIs(t, err, lvtypes.ErrInvalidDeposit)
	_, err = e.k.DepositToVault(e.ctx, acc("alice"), val("nobody"), coin(1e7))
	require.ErrorIs(t, err, lvtypes.ErrValidatorNotFound)
	validators, err := e.StakingKeeper.GetAllValidators(e.ctx)
	require.NoError(t, err)
	for _, validator := range validators {
		operator, err := sdk.ValAddressFromBech32(validator.OperatorAddress)
		require.NoError(t, err)
		if _, found := e.k.GetVault(e.ctx, operator); !found {
			_, err = e.k.DepositToVault(e.ctx, acc("alice"), operator, coin(1e7))
			require.ErrorIs(t, err, lvtypes.ErrVaultNotFound, "it never set up a vault")
		}
	}
	require.Len(t, validators, 4)

	fund := e.deposit("alice", "val1", 5e6)
	_, _, err = e.k.WithdrawFromVault(e.ctx, acc("alice"), fund, math.NewInt(5e6+1), nil)
	require.ErrorIs(t, err, lvtypes.ErrInsufficientShares)
	_, _, err = e.k.WithdrawFromVault(e.ctx, acc("alice"), fund, math.NewInt(10), nil)
	require.ErrorIs(t, err, lvtypes.ErrInvalidWithdrawal)
	// Emptying the open batch makes room for a new one.
	require.Equal(t, int64(5e6), e.leave("alice", fund))
	require.NotEqual(t, fund, e.deposit("alice", "val1", 5e6))
}

func TestLeavingRoundsInFavorOfWhoStays(t *testing.T) {
	e := setup(t, 1e9)
	fund := e.deposit("alice", "val1", 1e6)
	e.deposit("bob", "val1", 2e6)
	e.invest(fund, 1e6+1)
	cash, _, err := e.k.WithdrawFromVault(e.ctx, acc("alice"), fund, math.NewInt(1e6), nil)
	require.NoError(t, err)
	require.Equal(t, int64(666_666), cash.Int64()) // a third of 1,999,999
}

func TestBatchCannotBeSpreadOverTooManyPools(t *testing.T) {
	e := setup(t, 1e9)
	fund := e.deposit("alice", "val1", 1e8)
	e.invest(fund, 1e6)
	for i := 0; i < 9; i++ {
		_, id := e.addPool("extra" + string(rune('a'+i)))
		_, err := e.k.AllocateToPool(e.ctx, fund, id, coin(1e6), noMinimum())
		require.NoError(t, err)
	}
	_, id := e.addPool("onemore")
	_, err := e.k.AllocateToPool(e.ctx, fund, id, coin(1e6), noMinimum())
	require.ErrorIs(t, err, lvtypes.ErrInvalidAllocation)
	e.invest(fund, 1e6) // adding to a pool it is in stays possible
	require.InDelta(t, 1e8, e.leave("alice", fund), 30)
}

func TestDepositsCountTowardTheCompositeScore(t *testing.T) {
	e := setup(t, 1e9)
	fund := e.deposit("alice", "val1", 1e8)
	score := func() int64 {
		s, err := e.k.GetCompositeScore(e.ctx, val("val1"))
		require.NoError(t, err)
		return s.Score.Int64()
	}
	require.Equal(t, int64(1e9+1e8+1000), score())
	e.invest(fund, 1e8)
	require.InDelta(t, 1e9+1e8+1000, score(), 5e6)
}

func TestClosingDelegations(t *testing.T) {
	e := setup(t, 1e9)
	closeIt := func() error { return e.k.SetDelegationsClosed(e.ctx, val("val1"), true) }
	require.ErrorIs(t, closeIt(), lvtypes.ErrDelegationsClosed, "there is no stake cap")

	params := lvtypes.DefaultParams()
	params.StakeCap = math.NewInt(10_000)
	require.NoError(t, e.k.SetParams(e.ctx, params))
	require.NoError(t, e.delegate("alice", "val1", 3999))
	require.ErrorIs(t, closeIt(), lvtypes.ErrDelegationsClosed, "4,999 of the 5,000 needed")
	require.NoError(t, e.delegate("alice", "val1", 1))
	require.NoError(t, closeIt())

	// tx commits only on success, as the chain does.
	tx := func(run func() error) error {
		parent := e.ctx
		cacheCtx, write := parent.CacheContext()
		e.ctx = cacheCtx
		err := run()
		e.ctx = parent
		if err == nil {
			write()
		}
		return err
	}
	redelegate := func() error {
		_, err := e.msgs.BeginRedelegate(e.ctx, stakingtypes.NewMsgBeginRedelegate(acc("val2").String(), val("val2").String(), val("val1").String(), coin(10)))
		return err
	}
	require.ErrorIs(t, tx(func() error { return e.delegate("bob", "val1", 1) }), lvtypes.ErrDelegationsClosed)
	require.ErrorIs(t, tx(func() error { return e.delegate("alice", "val1", 1) }), lvtypes.ErrDelegationsClosed)
	require.ErrorIs(t, tx(redelegate), lvtypes.ErrDelegationsClosed)
	require.NoError(t, tx(func() error { return e.delegate("val1", "val1", 100) }), "self-delegation")
	require.NoError(t, tx(func() error { return e.delegate("bob", "val2", 1) }), "other validators")
	e.deposit("bob", "val1", 1e7)

	// Nobody is locked in, and below the minimum the door opens by itself.
	require.NoError(t, tx(func() error { return e.undelegate("alice", "val1", 200) }))
	require.NoError(t, tx(func() error { return e.delegate("bob", "val1", 200) }))
	require.ErrorIs(t, tx(func() error { return e.delegate("bob", "val1", 200) }), lvtypes.ErrDelegationsClosed)

	require.NoError(t, e.k.SetDelegationsClosed(e.ctx, val("val1"), false))
	require.NoError(t, tx(func() error { return e.delegate("bob", "val1", 200) }))
}

func TestDepositMessagesAreRefusedDuringAContractCall(t *testing.T) {
	e := setup(t, 1e9)
	fund := e.deposit("alice", "val1", 1e7)
	units := e.allocate("val2", 1e6)
	server := lvkeeper.NewMsgServerImpl(e.k)
	calls := 0
	e.pool.onWithdraw = func(ctx sdk.Context) error {
		calls++
		who, where := acc("alice").String(), val("val1").String()
		_, err := server.DepositToVault(ctx, &lvtypes.MsgDepositToVault{DepositorAddress: who, ValidatorAddress: where, Amount: coin(1e7)})
		require.ErrorIs(t, err, lvtypes.ErrReentrantCall)
		_, err = server.WithdrawFromVault(ctx, &lvtypes.MsgWithdrawFromVault{DepositorAddress: who, ValidatorAddress: where, BatchId: fund.BatchID, Shares: math.NewInt(1e7)})
		require.ErrorIs(t, err, lvtypes.ErrReentrantCall)
		_, err = server.ClaimDepositRewards(ctx, &lvtypes.MsgClaimDepositRewards{DepositorAddress: who, ValidatorAddress: where, BatchId: fund.BatchID})
		require.ErrorIs(t, err, lvtypes.ErrReentrantCall)
		_, err = server.SetDelegationsClosed(ctx, &lvtypes.MsgSetDelegationsClosed{ValidatorAddress: where})
		require.ErrorIs(t, err, lvtypes.ErrReentrantCall)
		return nil
	}
	e.exit("val2", units)
	require.Equal(t, 1, calls)
}

func TestHugeMinimumsAreRejected(t *testing.T) {
	// Two such entries merging would overflow and hold up the whole queue.
	huge := math.NewIntFromBigInt(new(big.Int).Lsh(big.NewInt(1), 254))
	where := val("val1").String()
	require.Error(t, (&lvtypes.MsgDeallocateFromPool{ValidatorAddress: where, PoolId: 1, Shares: math.OneInt(), MinAmount: huge}).ValidateBasic())
	require.Error(t, (&lvtypes.MsgWithdrawFromVault{DepositorAddress: acc("alice").String(), ValidatorAddress: where, BatchId: 1, Shares: math.OneInt(),
		MinAmounts: []lvtypes.PoolMinimum{{PoolId: 1, MinAmount: huge}}}).ValidateBasic())
}

func TestDepositsSurviveExportAndImport(t *testing.T) {
	e := setup(t, 1e9)
	fund := e.deposit("alice", "val1", 4e7)
	e.deposit("bob", "val1", 6e7)
	e.invest(fund, 7e7)
	e.pool.earnFees(t, e.ctx, 1_000_000)
	_, err := e.k.CollectPoolRewards(e.ctx, val("val1"), e.id)
	require.NoError(t, err)
	_, _, err = e.k.WithdrawFromVault(e.ctx, acc("alice"), fund, math.NewInt(1e7), nil)
	require.NoError(t, err)
	e.deposit("carol", "val1", 1e7)

	exported := liquidityvault.ExportGenesis(e.ctx, e.k)
	require.NoError(t, exported.Validate())
	module := authtypes.NewModuleAddress(lvtypes.ModuleName)
	other, ctx := newApp(t)
	require.NoError(t, other.BankKeeper.SendCoins(ctx, acc("trader"), module, sdk.NewCoins(e.BankKeeper.GetBalance(e.ctx, module, denom))))
	liquidityvault.InitGenesis(ctx, other.LiquidityvaultKeeper, *exported)
	require.Equal(t, exported, liquidityvault.ExportGenesis(ctx, other.LiquidityvaultKeeper))
	imported := &env{App: other, t: t, ctx: ctx, k: other.LiquidityvaultKeeper}
	imported.checkSolvent("import")

	// Tampering with any level is caught.
	for name, tamper := range map[string]func(*lvtypes.GenesisState){
		"deposit":        func(g *lvtypes.GenesisState) { g.Deposits[0].Shares = g.Deposits[0].Shares.AddRaw(1) },
		"batch position": func(g *lvtypes.GenesisState) { g.BatchPositions[0].Shares = g.BatchPositions[0].Shares.AddRaw(1) },
		"vault cash":     func(g *lvtypes.GenesisState) { g.Vaults[0].DepositedCash = g.Vaults[0].DepositedCash.AddRaw(1) },
		"accrual":        func(g *lvtypes.GenesisState) { g.Deposits[0].Accrued = math.LegacyNewDec(1e9) },
		"missing batch":  func(g *lvtypes.GenesisState) { g.Batches = g.Batches[1:] },
	} {
		tampered := liquidityvault.ExportGenesis(e.ctx, e.k)
		tamper(tampered)
		require.Error(t, tampered.Validate(), name)
	}
}

func TestDepositQueries(t *testing.T) {
	e := setup(t, 1e9)
	fund := e.deposit("alice", "val1", 4e7)
	e.deposit("bob", "val1", 6e7)
	e.invest(fund, 5e7)
	e.pool.earnFees(t, e.ctx, 1_000_000)
	_, err := e.k.CollectPoolRewards(e.ctx, val("val1"), e.id)
	require.NoError(t, err)

	mine, err := e.k.VaultDeposits(e.ctx, &lvtypes.QueryVaultDepositsRequest{DepositorAddress: acc("alice").String()})
	require.NoError(t, err)
	require.Len(t, mine.Deposits, 1)
	require.Equal(t, int64(2e7), mine.Deposits[0].Cash.Int64())
	require.InDelta(t, 2e7, mine.Deposits[0].PositionValue.Int64(), 1e6)
	require.InDelta(t, 200_000, mine.Deposits[0].Claimable.Int64(), 1)

	_, exit, err := e.k.WithdrawFromVault(e.ctx, acc("alice"), fund, math.NewInt(4e7), nil)
	require.NoError(t, err)
	mine, err = e.k.VaultDeposits(e.ctx, &lvtypes.QueryVaultDepositsRequest{DepositorAddress: acc("alice").String()})
	require.NoError(t, err)
	require.Equal(t, exit, mine.Deposits[0].Deposit.BatchId)
	require.Equal(t, int64(2e7), mine.PendingWithdrawals[0].Amount.Int64())
	require.Equal(t, exit, mine.PendingDeallocations[0].BatchId)

	batches, err := e.k.VaultBatches(e.ctx, &lvtypes.QueryVaultBatchesRequest{ValidatorAddress: val("val1").String()})
	require.NoError(t, err)
	require.Len(t, batches.Batches, 2)
	require.Equal(t, acc("alice").String(), batches.Batches[1].Batch.ExitOwner)
}
