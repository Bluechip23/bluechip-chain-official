package keeper

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/types"
)

// AllocateToPool moves amount of a fund's cash into a registered pool and
// returns the shares minted, failing if they would be fewer than minShares.
// The first allocation from a batch of deposits closes it to new ones.
//
// Shares are the liquidity units the contract added to the module's position.
// They must not be derived from the position's value: a deposit moves the
// pool's price, which revalues the liquidity other validators already hold,
// and a value-based mint would credit that gain to the depositor.
func (k Keeper) AllocateToPool(ctx context.Context, fund types.Fund, poolID uint64, amount sdk.Coin, minShares math.Int) (math.Int, error) {
	cash, err := k.investableCash(ctx, fund)
	if err != nil {
		return math.Int{}, err
	}

	bondDenom, err := k.stakingKeeper.BondDenom(ctx)
	if err != nil {
		return math.Int{}, err
	}
	if amount.Denom != bondDenom {
		return math.Int{}, errorsmod.Wrapf(types.ErrInvalidAllocation, "allocation must be in the bond denom %s, got %s", bondDenom, amount.Denom)
	}
	if cash.LT(amount.Amount) {
		return math.Int{}, errorsmod.Wrapf(types.ErrInvalidAllocation, "%s hold %s, requested %s", fund, cash, amount.Amount)
	}

	pool, found := k.GetPool(ctx, poolID)
	if !found {
		return math.Int{}, errorsmod.Wrapf(types.ErrPoolNotFound, "pool %d", poolID)
	}
	if !pool.Enabled {
		return math.Int{}, errorsmod.Wrapf(types.ErrPoolDisabled, "pool %d", poolID)
	}
	if !fund.IsOperator() && k.fundShares(ctx, fund, poolID).IsZero() && len(k.GetBatchPositions(ctx, fund)) >= maxPoolsPerBatch {
		return math.Int{}, errorsmod.Wrapf(types.ErrInvalidAllocation, "%s is already in %d pools", fund, maxPoolsPerBatch)
	}

	// Fees earned so far belong to the current holders, so they are credited
	// before the share count changes.
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	if _, err := k.collectPoolFees(sdkCtx, poolID); err != nil {
		return math.Int{}, err
	}
	if err := k.settleFundRewards(ctx, fund, poolID); err != nil {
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

	if err := k.changeFundCash(ctx, fund, spent.Neg()); err != nil {
		return math.Int{}, err
	}
	if err := k.changeFundShares(ctx, fund, poolID, shares); err != nil {
		return math.Int{}, err
	}
	if !fund.IsOperator() {
		if err := k.closeBatch(ctx, fund); err != nil {
			return math.Int{}, err
		}
	}

	sdkCtx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeAllocation,
			sdk.NewAttribute(types.AttributeKeyValidator, fund.Validator.String()),
			sdk.NewAttribute(types.AttributeKeyBatchID, fmtBatchID(fund.BatchID)),
			sdk.NewAttribute(types.AttributeKeyPoolID, fmtPoolID(poolID)),
			sdk.NewAttribute(types.AttributeKeyAmount, sdk.NewCoin(bondDenom, spent).String()),
			sdk.NewAttribute(types.AttributeKeyShares, shares.String()),
		),
	)

	return shares, nil
}

// closeBatch marks a batch as invested, which ends its deposit phase.
func (k Keeper) closeBatch(ctx context.Context, fund types.Fund) error {
	batch, err := k.managedBatch(ctx, fund)
	if err != nil {
		return err
	}
	if batch.Invested {
		return nil
	}
	batch.Invested = true
	if err := k.SetBatch(ctx, batch); err != nil {
		return err
	}
	vault, found := k.GetVault(ctx, fund.Validator)
	if !found {
		return errorsmod.Wrap(types.ErrVaultNotFound, fund.Validator.String())
	}
	if vault.OpenBatchId == fund.BatchID {
		vault.OpenBatchId = 0
	}
	return k.SetVault(ctx, vault)
}

// DeallocateFromPool queues the removal of shares from a fund's pool position
// at the validator's request. The shares keep earning, and counting toward the
// composite score, until the universal deallocation grace period ends. The
// proceeds of the operator's own shares then go to the operator's account,
// leaving the vault; those of a batch go back to the batch's cash. Settlement
// pays at least minAmount or does not happen.
func (k Keeper) DeallocateFromPool(ctx context.Context, fund types.Fund, poolID uint64, shares, minAmount math.Int) (types.PendingDeallocation, error) {
	if !fund.IsOperator() {
		if _, err := k.managedBatch(ctx, fund); err != nil {
			return types.PendingDeallocation{}, err
		}
	}
	return k.queueDeallocation(ctx, fund, poolID, shares, minAmount)
}

// queueDeallocation reserves shares of a position and queues their removal.
func (k Keeper) queueDeallocation(ctx context.Context, fund types.Fund, poolID uint64, shares, minAmount math.Int) (types.PendingDeallocation, error) {
	held := k.fundShares(ctx, fund, poolID)
	pending := k.GetPendingShares(ctx, fund, poolID)
	if held.Sub(pending).LT(shares) {
		return types.PendingDeallocation{}, errorsmod.Wrapf(types.ErrInsufficientShares,
			"%s have %s shares in pool %d with %s already queued; requested %s", fund, held, poolID, pending, shares)
	}

	sdkCtx := sdk.UnwrapSDKContext(ctx)
	deallocation := types.PendingDeallocation{
		ValidatorAddress: fund.Validator.String(),
		BatchId:          fund.BatchID,
		PoolId:           poolID,
		Shares:           shares,
		MinAmount:        minAmount,
		CompleteTime:     sdkCtx.BlockTime().Add(k.GetParams(ctx).DeallocationGracePeriod),
	}
	if err := k.setPendingDeallocation(ctx, deallocation); err != nil {
		return types.PendingDeallocation{}, err
	}
	if err := k.setPendingShares(ctx, fund, poolID, pending.Add(shares)); err != nil {
		return types.PendingDeallocation{}, err
	}

	sdkCtx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeDeallocationInitiated,
			sdk.NewAttribute(types.AttributeKeyValidator, deallocation.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyBatchID, fmtBatchID(fund.BatchID)),
			sdk.NewAttribute(types.AttributeKeyPoolID, fmtPoolID(poolID)),
			sdk.NewAttribute(types.AttributeKeyShares, shares.String()),
			sdk.NewAttribute(types.AttributeKeyCompleteTime, deallocation.CompleteTime.String()),
		),
	)

	return deallocation, nil
}
