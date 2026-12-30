package keeper

import (
	"context"
	"encoding/json"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"bluechipChain/x/liquidityvault/types"
)

// This file is the module's whole boundary with pool contracts: every query
// and every execute goes through it.

// contractCallGasLimit bounds the gas one pool contract call may burn where
// no transaction gas limit applies (end blocker, queries).
const contractCallGasLimit = 5_000_000

// moduleAccountAddress is the address holding all vault funds and pool
// positions at the contracts.
var moduleAccountAddress = authtypes.NewModuleAddress(types.ModuleName)

// poolState is the module's aggregate position as reported by a pool
// contract.
type poolState struct {
	// Liquidity is the position in the pool's liquidity units.
	Liquidity math.Int
	// Value is the position's current worth in the bond denom.
	Value math.Int
}

// valueOfShares prices internal shares. Dividing by whichever of liquidity
// and total shares is larger keeps units nobody holds shares for (a donation,
// or shares burned since a cached observation) from inflating anyone's value.
func (s poolState) valueOfShares(shares, totalShares math.Int) math.Int {
	units := math.MaxInt(s.Liquidity, totalShares)
	if !units.IsPositive() {
		return math.ZeroInt()
	}
	return s.Value.Mul(shares).Quo(units)
}

// queryPool reads the module's position from a pool contract, on the
// caller's gas meter.
func (k Keeper) queryPool(ctx context.Context, pool types.RegisteredPool) (poolState, error) {
	wasmKeeper, err := k.wasmKeeper()
	if err != nil {
		return poolState{}, err
	}
	contractAddr, err := sdk.AccAddressFromBech32(pool.ContractAddress)
	if err != nil {
		return poolState{}, err
	}
	bz, err := json.Marshal(types.PositionQuery{Position: types.PositionPayload{Address: moduleAccountAddress.String()}})
	if err != nil {
		return poolState{}, err
	}

	respBz, err := wasmKeeper.QuerySmart(ctx, contractAddr, bz)
	if err != nil {
		return poolState{}, errorsmod.Wrapf(types.ErrPoolValueUnavailable, "pool %d: %v", pool.PoolId, err)
	}
	var resp types.PositionResponse
	if err := json.Unmarshal(respBz, &resp); err != nil {
		return poolState{}, errorsmod.Wrapf(types.ErrPoolValueUnavailable, "pool %d: malformed response: %v", pool.PoolId, err)
	}
	liquidity, err := types.ParseUint128(resp.Liquidity)
	if err != nil {
		return poolState{}, errorsmod.Wrapf(types.ErrPoolValueUnavailable, "pool %d: liquidity: %v", pool.PoolId, err)
	}
	value, err := types.ParseUint128(resp.Value)
	if err != nil {
		return poolState{}, errorsmod.Wrapf(types.ErrPoolValueUnavailable, "pool %d: value: %v", pool.PoolId, err)
	}
	return poolState{Liquidity: liquidity, Value: value}, nil
}

// queryPoolGuarded is queryPool for contexts without a transaction gas limit:
// a contract that loops or panics yields an error.
func (k Keeper) queryPoolGuarded(ctx sdk.Context, pool types.RegisteredPool) (state poolState, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errorsmod.Wrapf(types.ErrPoolValueUnavailable, "pool %d query aborted: %v", pool.PoolId, r)
		}
	}()
	return k.queryPool(withContractGasLimit(ctx), pool)
}

func withContractGasLimit(ctx sdk.Context) sdk.Context {
	return ctx.WithGasMeter(storetypes.NewGasMeter(contractCallGasLimit))
}

// executePool calls a pool contract as the module account and returns the
// change in the module's bond-denom balance (negative when it paid).
//
// Vault messages are refused while the call runs. All vaults share one
// account, so a deposit dispatched from inside the call would be counted both
// as a deposit and as proceeds of the call.
func (k Keeper) executePool(ctx sdk.Context, pool types.RegisteredPool, msg any, funds sdk.Coins) (math.Int, error) {
	wasmKeeper, err := k.wasmKeeper()
	if err != nil {
		return math.Int{}, err
	}
	contractAddr, err := sdk.AccAddressFromBech32(pool.ContractAddress)
	if err != nil {
		return math.Int{}, err
	}
	bondDenom, err := k.stakingKeeper.BondDenom(ctx)
	if err != nil {
		return math.Int{}, err
	}
	msgBz, err := json.Marshal(msg)
	if err != nil {
		return math.Int{}, err
	}
	if err := k.requireNoContractCall(ctx); err != nil {
		return math.Int{}, err
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	store.Set(types.ContractCallActiveKey, []byte{1})
	defer store.Delete(types.ContractCallActiveKey)

	before := k.bankKeeper.GetBalance(ctx, moduleAccountAddress, bondDenom).Amount
	if _, err := wasmKeeper.Execute(ctx, contractAddr, moduleAccountAddress, msgBz, funds); err != nil {
		return math.Int{}, err
	}
	return k.bankKeeper.GetBalance(ctx, moduleAccountAddress, bondDenom).Amount.Sub(before), nil
}

// requireNoContractCall fails while a pool contract call is running.
func (k Keeper) requireNoContractCall(ctx context.Context) error {
	if runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx)).Has(types.ContractCallActiveKey) {
		return types.ErrReentrantCall
	}
	return nil
}
