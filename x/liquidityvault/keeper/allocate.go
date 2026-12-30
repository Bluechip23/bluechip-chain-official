package keeper

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/types"
)

// AllocateToPool moves amount from the validator's active vault balance into
// a registered pool and returns the shares minted, failing if they would be
// fewer than minShares.
//
// Shares are the liquidity units the contract added to the module's position.
// They must not be derived from the position's value: a deposit moves the
// pool's price, which revalues the liquidity other validators already hold,
// and a value-based mint would credit that gain to the depositor.
func (k Keeper) AllocateToPool(ctx context.Context, valAddr sdk.ValAddress, poolID uint64, amount sdk.Coin, minShares math.Int) (math.Int, error) {
	vault, found := k.GetVault(ctx, valAddr)
	if !found {
		return math.Int{}, errorsmod.Wrap(types.ErrVaultNotFound, valAddr.String())
	}

	bondDenom, err := k.stakingKeeper.BondDenom(ctx)
	if err != nil {
		return math.Int{}, err
	}
	if amount.Denom != bondDenom {
		return math.Int{}, errorsmod.Wrapf(types.ErrInvalidAllocation, "allocation must be in the bond denom %s, got %s", bondDenom, amount.Denom)
	}
	if vault.Balance.LT(amount.Amount) {
		return math.Int{}, errorsmod.Wrapf(types.ErrInvalidAllocation, "vault balance %s, requested %s", vault.Balance, amount.Amount)
	}

	pool, found := k.GetPool(ctx, poolID)
	if !found {
		return math.Int{}, errorsmod.Wrapf(types.ErrPoolNotFound, "pool %d", poolID)
	}
	if !pool.Enabled {
		return math.Int{}, errorsmod.Wrapf(types.ErrPoolDisabled, "pool %d", poolID)
	}

	// Fees earned so far belong to the current holders, so they are credited
	// before the share count changes.
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	if _, err := k.collectPoolFees(sdkCtx, poolID); err != nil {
		return math.Int{}, err
	}
	if err := k.settlePositionRewards(ctx, valAddr, poolID); err != nil {
		return math.Int{}, err
	}

	totalShares := k.GetPoolTotalShares(ctx, poolID)
	before, err := k.queryPool(ctx, pool)
	if err != nil {
		return math.Int{}, err
	}
	if before.Liquidity.LT(totalShares) {
		// A new allocation would be used to cover the existing shortfall.
		return math.Int{}, errorsmod.Wrapf(types.ErrPoolUndercollateralized, "pool %d holds %s units for %s shares", poolID, before.Liquidity, totalShares)
	}

	change, err := k.executePool(sdkCtx, pool, types.ProvideLiquidityMsg{}, sdk.NewCoins(amount))
	if err != nil {
		return math.Int{}, errorsmod.Wrapf(types.ErrInvalidAllocation, "pool %d rejected the deposit: %v", poolID, err)
	}
	// The contract may refund what it could not place.
	spent := change.Neg()
	if !spent.IsPositive() || spent.GT(amount.Amount) {
		return math.Int{}, errorsmod.Wrapf(types.ErrInvalidAllocation, "pool %d took %s of the %s offered", poolID, spent, amount)
	}

	after, err := k.queryPool(ctx, pool)
	if err != nil {
		return math.Int{}, err
	}
	shares := after.Liquidity.Sub(before.Liquidity)
	if !shares.IsPositive() {
		return math.Int{}, errorsmod.Wrapf(types.ErrInvalidAllocation, "pool %d added no liquidity for %s", poolID, amount)
	}
	if !minShares.IsNil() && shares.LT(minShares) {
		return math.Int{}, errorsmod.Wrapf(types.ErrSlippage, "allocation adds %s shares, minimum is %s", shares, minShares)
	}
	if err := k.setCachedPoolState(ctx, poolID, after); err != nil {
		return math.Int{}, err
	}

	// Settling rewards above may have updated the vault.
	vault, _ = k.GetVault(ctx, valAddr)
	vault.Balance = vault.Balance.Sub(spent)
	if err := k.SetVault(ctx, vault); err != nil {
		return math.Int{}, err
	}

	position, found := k.GetPosition(ctx, valAddr, poolID)
	if !found {
		pool, _ = k.GetPool(ctx, poolID)
		position = types.PoolPosition{
			ValidatorAddress: vault.ValidatorAddress,
			PoolId:           poolID,
			Shares:           math.ZeroInt(),
			RewardIndex:      pool.RewardIndex,
		}
	}
	position.Shares = position.Shares.Add(shares)
	if err := k.setPosition(ctx, position); err != nil {
		return math.Int{}, err
	}
	if err := k.setPoolTotalShares(ctx, poolID, totalShares.Add(shares)); err != nil {
		return math.Int{}, err
	}

	sdkCtx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeAllocation,
			sdk.NewAttribute(types.AttributeKeyValidator, vault.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyPoolID, fmtPoolID(poolID)),
			sdk.NewAttribute(types.AttributeKeyAmount, sdk.NewCoin(bondDenom, spent).String()),
			sdk.NewAttribute(types.AttributeKeyShares, shares.String()),
		),
	)

	return shares, nil
}

// DeallocateFromPool queues the removal of shares from a validator's pool
// position. The shares keep earning (and counting toward the composite
// score) until the universal deallocation grace period ends; the proceeds
// then go to the validator's own account, leaving the vault. Settlement pays
// at least minAmount or does not happen. Returns the queued deallocation.
func (k Keeper) DeallocateFromPool(ctx context.Context, valAddr sdk.ValAddress, poolID uint64, shares, minAmount math.Int) (types.PendingDeallocation, error) {
	position, found := k.GetPosition(ctx, valAddr, poolID)
	if !found {
		return types.PendingDeallocation{}, errorsmod.Wrapf(types.ErrInsufficientShares, "validator %s has no position in pool %d", valAddr, poolID)
	}

	pending := k.GetPendingShares(ctx, valAddr, poolID)
	available := position.Shares.Sub(pending)
	if available.LT(shares) {
		return types.PendingDeallocation{}, errorsmod.Wrapf(types.ErrInsufficientShares,
			"position has %s shares with %s already queued; requested %s", position.Shares, pending, shares)
	}

	sdkCtx := sdk.UnwrapSDKContext(ctx)
	deallocation := types.PendingDeallocation{
		ValidatorAddress: position.ValidatorAddress,
		PoolId:           poolID,
		Shares:           shares,
		MinAmount:        minAmount,
		CompleteTime:     sdkCtx.BlockTime().Add(k.GetParams(ctx).DeallocationGracePeriod),
	}
	if err := k.setPendingDeallocation(ctx, deallocation); err != nil {
		return types.PendingDeallocation{}, err
	}
	if err := k.setPendingShares(ctx, valAddr, poolID, pending.Add(shares)); err != nil {
		return types.PendingDeallocation{}, err
	}

	sdkCtx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeDeallocationInitiated,
			sdk.NewAttribute(types.AttributeKeyValidator, position.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyPoolID, fmtPoolID(poolID)),
			sdk.NewAttribute(types.AttributeKeyShares, shares.String()),
			sdk.NewAttribute(types.AttributeKeyCompleteTime, deallocation.CompleteTime.String()),
		),
	)

	return deallocation, nil
}
