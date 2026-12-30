package keeper

import (
	"context"
	"time"

	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/types"
)

// deallocationRetryDelay is how long a matured deallocation waits before
// retrying after it could not settle (e.g. the pool is paused, or pays less
// than the validator's minimum).
const deallocationRetryDelay = time.Hour

// maxDeallocationRetries is how many failed settlement attempts a
// deallocation gets before it is abandoned: the entry is dropped and the
// shares simply stay in the validator's position (nothing is lost), so a
// permanently broken pool cannot wedge the queue in an eternal retry loop.
const maxDeallocationRetries = 24

// maxSettlementsPerBlock caps how many matured deallocations one end
// blocker settles, so a backlog (e.g. after downtime) is worked off over
// several blocks instead of stalling one block with unbounded contract
// executions.
const maxSettlementsPerBlock = 20

// setPendingDeallocation inserts a pending deallocation into the
// time-ordered queue, merging with an entry for the same fund, pool, and
// completion time.
func (k Keeper) setPendingDeallocation(ctx context.Context, deallocation types.PendingDeallocation) error {
	fund, err := deallocation.Fund()
	if err != nil {
		return err
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	key := types.PendingDeallocationKey(deallocation.CompleteTime, fund, deallocation.PoolId)

	if bz := store.Get(key); bz != nil {
		var existing types.PendingDeallocation
		k.cdc.MustUnmarshal(bz, &existing)
		deallocation.Shares = deallocation.Shares.Add(existing.Shares)
		deallocation.MinAmount = deallocation.MinAmount.Add(existing.MinAmount)
		deallocation.Retries = max(deallocation.Retries, existing.Retries)
	}

	bz, err := k.cdc.Marshal(&deallocation)
	if err != nil {
		return err
	}
	store.Set(key, bz)
	return nil
}

// IteratePendingDeallocations iterates over the whole deallocation queue in
// completion-time order, stopping when cb returns true.
func (k Keeper) IteratePendingDeallocations(ctx context.Context, cb func(deallocation types.PendingDeallocation) (stop bool)) {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	iterator := storetypes.KVStorePrefixIterator(store, types.PendingDeallocationKeyPrefix)
	defer iterator.Close()

	for ; iterator.Valid(); iterator.Next() {
		var deallocation types.PendingDeallocation
		k.cdc.MustUnmarshal(iterator.Value(), &deallocation)
		if cb(deallocation) {
			break
		}
	}
}

// GetAllPendingDeallocations returns the whole deallocation queue in
// completion-time order.
func (k Keeper) GetAllPendingDeallocations(ctx context.Context) []types.PendingDeallocation {
	var deallocations []types.PendingDeallocation
	k.IteratePendingDeallocations(ctx, func(deallocation types.PendingDeallocation) bool {
		deallocations = append(deallocations, deallocation)
		return false
	})
	return deallocations
}

// GetPendingDeallocations returns a validator's pending deallocations in
// completion-time order.
func (k Keeper) GetPendingDeallocations(ctx context.Context, valAddr sdk.ValAddress) []types.PendingDeallocation {
	valStr := valAddr.String()
	var deallocations []types.PendingDeallocation
	k.IteratePendingDeallocations(ctx, func(deallocation types.PendingDeallocation) bool {
		if deallocation.ValidatorAddress == valStr {
			deallocations = append(deallocations, deallocation)
		}
		return false
	})
	return deallocations
}

// ProcessMaturedDeallocations settles pending deallocations whose grace
// period has ended. One that cannot settle is rolled back and requeued.
func (k Keeper) ProcessMaturedDeallocations(ctx sdk.Context) error {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))

	// Collect matured entries first: the store must not be mutated while an
	// iterator over it is open. Settlement is capped per block; entries
	// beyond the cap stay matured in the queue and are picked up next
	// block.
	end := storetypes.PrefixEndBytes(types.PendingDeallocationTimeKey(ctx.BlockTime()))
	iterator := store.Iterator(types.PendingDeallocationKeyPrefix, end)
	defer iterator.Close()

	var matured []types.PendingDeallocation
	for ; iterator.Valid() && len(matured) < maxSettlementsPerBlock; iterator.Next() {
		var deallocation types.PendingDeallocation
		k.cdc.MustUnmarshal(iterator.Value(), &deallocation)
		matured = append(matured, deallocation)
	}
	if err := iterator.Close(); err != nil {
		return err
	}

	for _, deallocation := range matured {
		fund, err := deallocation.Fund()
		if err != nil {
			return err
		}
		store.Delete(types.PendingDeallocationKey(deallocation.CompleteTime, fund, deallocation.PoolId))
		if err := isolated(ctx, func(ctx sdk.Context) error {
			return k.settleDeallocation(ctx, fund, deallocation)
		}); err != nil {
			if err := k.handleFailedDeallocation(ctx, deallocation, err); err != nil {
				return err
			}
		}
	}
	return nil
}

// handleFailedDeallocation requeues a deallocation that could not settle, or
// abandons it after too many attempts (releasing the reservation so the
// shares stay usable in the position — nothing is lost).
func (k Keeper) handleFailedDeallocation(ctx sdk.Context, deallocation types.PendingDeallocation, cause error) error {
	if deallocation.Retries+1 >= maxDeallocationRetries {
		k.Logger().Error("deallocation abandoned after repeated failures; shares remain in the position",
			"validator", deallocation.ValidatorAddress,
			"pool", deallocation.PoolId,
			"error", cause,
		)
		fund, err := deallocation.Fund()
		if err != nil {
			return err
		}
		if err := k.releasePendingShares(ctx, fund, deallocation.PoolId, deallocation.Shares); err != nil {
			return err
		}
		ctx.EventManager().EmitEvent(
			sdk.NewEvent(
				types.EventTypeDeallocationAbandoned,
				sdk.NewAttribute(types.AttributeKeyValidator, deallocation.ValidatorAddress),
				sdk.NewAttribute(types.AttributeKeyBatchID, fmtBatchID(deallocation.BatchId)),
				sdk.NewAttribute(types.AttributeKeyPoolID, fmtPoolID(deallocation.PoolId)),
				sdk.NewAttribute(types.AttributeKeyShares, deallocation.Shares.String()),
				sdk.NewAttribute(types.AttributeKeyError, cause.Error()),
			),
		)
		return nil
	}

	k.Logger().Error("deallocation failed; requeueing",
		"validator", deallocation.ValidatorAddress,
		"pool", deallocation.PoolId,
		"attempt", deallocation.Retries+1,
		"error", cause,
	)
	requeued := deallocation
	requeued.Retries++
	requeued.CompleteTime = ctx.BlockTime().Add(deallocationRetryDelay)
	if err := k.setPendingDeallocation(ctx, requeued); err != nil {
		return err
	}
	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeDeallocationRequeued,
			sdk.NewAttribute(types.AttributeKeyValidator, deallocation.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyBatchID, fmtBatchID(deallocation.BatchId)),
			sdk.NewAttribute(types.AttributeKeyPoolID, fmtPoolID(deallocation.PoolId)),
			sdk.NewAttribute(types.AttributeKeyCompleteTime, requeued.CompleteTime.String()),
			sdk.NewAttribute(types.AttributeKeyError, cause.Error()),
		),
	)
	return nil
}

// settleDeallocation removes the shares' liquidity from the pool and passes the
// proceeds on: to the operator's own account for its own money (the funds
// leave the vault, per the LPV design document), to a departing depositor for
// an exit batch, and otherwise back to the batch's cash.
func (k Keeper) settleDeallocation(ctx sdk.Context, fund types.Fund, deallocation types.PendingDeallocation) error {
	poolID, shares, minAmount := deallocation.PoolId, deallocation.Shares, deallocation.MinAmount
	pool, found := k.GetPool(ctx, poolID)
	if !found {
		return types.ErrPoolNotFound.Wrapf("pool %d", poolID)
	}
	if err := k.releasePendingShares(ctx, fund, poolID, shares); err != nil {
		return err
	}
	held := k.fundShares(ctx, fund, poolID)
	if held.LT(shares) {
		if fund.IsOperator() {
			return types.ErrInsufficientShares.Wrapf("position in pool %d no longer covers %s shares", poolID, shares)
		}
		// Depositors have left since the validator queued this and took their
		// part of the position along. Remove what is left of it.
		minAmount = minAmount.Mul(held).Quo(shares)
		shares = held
		if shares.IsZero() {
			return nil
		}
	}

	// Credit fees to the shares that earned them before the count changes. A
	// contract that cannot pay fees must not trap the principal, so a failed
	// collection is skipped and the fees stay with the remaining holders.
	if err := isolated(ctx, func(ctx sdk.Context) error {
		_, err := k.collectPoolFees(withContractGasLimit(ctx), poolID)
		return err
	}); err != nil {
		k.Logger().Error("could not collect fees before a deallocation", "pool", poolID, "error", err)
	}
	if err := k.settleFundRewards(ctx, fund, poolID); err != nil {
		return err
	}

	totalShares := k.GetPoolTotalShares(ctx, poolID)

	// One share redeems one liquidity unit, unless the contract holds fewer
	// units than there are shares: then everyone takes the same haircut
	// rather than the last to leave taking all of it.
	state, err := k.queryPool(withContractGasLimit(ctx), pool)
	if err != nil {
		return err
	}
	liquidity := shares
	if state.Liquidity.LT(totalShares) {
		liquidity = state.Liquidity.Mul(shares).Quo(totalShares)
	}
	if !liquidity.IsPositive() {
		return types.ErrPoolUndercollateralized.Wrapf("pool %d holds no liquidity for %s shares", poolID, shares)
	}

	received, err := k.executePool(withContractGasLimit(ctx), pool, types.WithdrawLiquidityMsg{
		WithdrawLiquidity: types.WithdrawLiquidityPayload{Liquidity: liquidity.String()},
	}, nil)
	if err != nil {
		return types.ErrInvalidDeallocation.Wrapf("pool %d rejected the withdrawal: %v", poolID, err)
	}
	if received.IsNegative() || received.LT(minAmount) {
		return types.ErrSlippage.Wrapf("pool %d paid %s, minimum is %s", poolID, received, minAmount)
	}

	if err := k.changeFundShares(ctx, fund, poolID, shares.Neg()); err != nil {
		return err
	}
	if totalShares.Equal(shares) {
		// Only rounding dust is left, and nobody holds a claim on it.
		pool, _ = k.GetPool(ctx, poolID)
		pool.OutstandingRewards = math.ZeroInt()
		if err := k.SetPool(ctx, pool); err != nil {
			return err
		}
	}
	if state, err := k.queryPoolGuarded(ctx, pool); err == nil {
		if err := k.setCachedPoolState(ctx, poolID, state); err != nil {
			return err
		}
	}

	if fund.IsOperator() {
		if err := k.payFromModule(ctx, sdk.AccAddress(fund.Validator), received); err != nil {
			return err
		}
		if err := k.payOperatorRewards(ctx, fund.Validator); err != nil {
			return err
		}
	} else {
		batch, found := k.GetBatch(ctx, fund)
		if !found {
			return types.ErrBatchNotFound.Wrap(fund.String())
		}
		settle := func() error { return k.changeFundCash(ctx, fund, received) }
		if batch.ExitOwner != "" {
			settle = func() error { return k.settleExit(ctx, batch, received) }
		}
		if err := settle(); err != nil {
			return err
		}
	}

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeDeallocationCompleted,
			sdk.NewAttribute(types.AttributeKeyValidator, deallocation.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyBatchID, fmtBatchID(deallocation.BatchId)),
			sdk.NewAttribute(types.AttributeKeyPoolID, fmtPoolID(poolID)),
			sdk.NewAttribute(types.AttributeKeyShares, shares.String()),
			sdk.NewAttribute(types.AttributeKeyAmount, received.String()),
		),
	)
	return nil
}

// releasePendingShares drops a queue entry's share reservation.
func (k Keeper) releasePendingShares(ctx sdk.Context, fund types.Fund, poolID uint64, shares math.Int) error {
	pending := k.GetPendingShares(ctx, fund, poolID)
	return k.setPendingShares(ctx, fund, poolID, math.MaxInt(pending.Sub(shares), math.ZeroInt()))
}
