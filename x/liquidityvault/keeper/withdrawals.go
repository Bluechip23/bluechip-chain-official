package keeper

import (
	"context"
	"time"

	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/types"
)

// SetPendingWithdrawal inserts a pending withdrawal into the time-ordered
// queue. If the recipient already has a withdrawal from this vault completing
// at the same time (e.g. two withdrawals in one block), the amounts are merged.
func (k Keeper) SetPendingWithdrawal(ctx context.Context, withdrawal types.PendingWithdrawal) error {
	valAddr, err := sdk.ValAddressFromBech32(withdrawal.ValidatorAddress)
	if err != nil {
		return err
	}

	recipient, err := sdk.AccAddressFromBech32(withdrawal.RecipientAddress)
	if err != nil {
		return err
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	key := types.PendingWithdrawalKey(withdrawal.CompleteTime, recipient, valAddr)

	if bz := store.Get(key); bz != nil {
		var existing types.PendingWithdrawal
		k.cdc.MustUnmarshal(bz, &existing)
		withdrawal.Amount = withdrawal.Amount.Add(existing.Amount)
	}

	bz, err := k.cdc.Marshal(&withdrawal)
	if err != nil {
		return err
	}
	store.Set(key, bz)

	return nil
}

// IteratePendingWithdrawals iterates over the whole withdrawal queue in
// completion-time order, stopping when cb returns true.
func (k Keeper) IteratePendingWithdrawals(ctx context.Context, cb func(withdrawal types.PendingWithdrawal) (stop bool)) {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	iterator := storetypes.KVStorePrefixIterator(store, types.PendingWithdrawalKeyPrefix)
	defer iterator.Close()

	for ; iterator.Valid(); iterator.Next() {
		var withdrawal types.PendingWithdrawal
		k.cdc.MustUnmarshal(iterator.Value(), &withdrawal)
		if cb(withdrawal) {
			break
		}
	}
}

// GetAllPendingWithdrawals returns the whole withdrawal queue in
// completion-time order.
func (k Keeper) GetAllPendingWithdrawals(ctx context.Context) []types.PendingWithdrawal {
	var withdrawals []types.PendingWithdrawal
	k.IteratePendingWithdrawals(ctx, func(withdrawal types.PendingWithdrawal) bool {
		withdrawals = append(withdrawals, withdrawal)
		return false
	})
	return withdrawals
}

// GetPendingWithdrawals returns the pending withdrawals from a validator's
// vault, the operator's and the depositors', in completion-time order.
func (k Keeper) GetPendingWithdrawals(ctx context.Context, valAddr sdk.ValAddress) []types.PendingWithdrawal {
	valStr := valAddr.String()
	var withdrawals []types.PendingWithdrawal
	k.IteratePendingWithdrawals(ctx, func(withdrawal types.PendingWithdrawal) bool {
		if withdrawal.ValidatorAddress == valStr {
			withdrawals = append(withdrawals, withdrawal)
		}
		return false
	})
	return withdrawals
}

// withdrawalRetryDelay is how long a matured withdrawal waits before retrying
// after its payout fails.
const withdrawalRetryDelay = time.Hour

// maxWithdrawalsPerBlock caps how many withdrawals one end blocker pays.
const maxWithdrawalsPerBlock = 100

// ProcessMaturedWithdrawals pays out pending withdrawals whose grace period
// has ended. One that cannot be paid is requeued, however often it fails: the
// amount has already left the vault, so dropping it would lose the funds.
func (k Keeper) ProcessMaturedWithdrawals(ctx sdk.Context) error {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	bondDenom, err := k.stakingKeeper.BondDenom(ctx)
	if err != nil {
		return err
	}

	// Collect matured entries first: the store must not be mutated while an
	// iterator over it is open.
	end := storetypes.PrefixEndBytes(types.PendingWithdrawalTimeKey(ctx.BlockTime()))
	iterator := store.Iterator(types.PendingWithdrawalKeyPrefix, end)
	defer iterator.Close()

	var matured []types.PendingWithdrawal
	for ; iterator.Valid() && len(matured) < maxWithdrawalsPerBlock; iterator.Next() {
		var withdrawal types.PendingWithdrawal
		k.cdc.MustUnmarshal(iterator.Value(), &withdrawal)
		matured = append(matured, withdrawal)
	}
	if err := iterator.Close(); err != nil {
		return err
	}

	for _, withdrawal := range matured {
		valAddr, err := sdk.ValAddressFromBech32(withdrawal.ValidatorAddress)
		if err != nil {
			return err
		}
		recipient, err := sdk.AccAddressFromBech32(withdrawal.RecipientAddress)
		if err != nil {
			return err
		}
		store.Delete(types.PendingWithdrawalKey(withdrawal.CompleteTime, recipient, valAddr))

		coins := sdk.NewCoins(sdk.NewCoin(bondDenom, withdrawal.Amount))
		if err := isolated(ctx, func(ctx sdk.Context) error {
			return k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.ModuleName, recipient, coins)
		}); err != nil {
			k.Logger().Error("withdrawal payout failed; requeueing", "validator", withdrawal.ValidatorAddress, "recipient", withdrawal.RecipientAddress, "amount", coins, "error", err)
			withdrawal.CompleteTime = ctx.BlockTime().Add(withdrawalRetryDelay)
			if err := k.SetPendingWithdrawal(ctx, withdrawal); err != nil {
				return err
			}
			continue
		}

		ctx.EventManager().EmitEvent(
			sdk.NewEvent(
				types.EventTypeWithdrawalCompleted,
				sdk.NewAttribute(types.AttributeKeyValidator, withdrawal.ValidatorAddress),
				sdk.NewAttribute(types.AttributeKeyRecipient, withdrawal.RecipientAddress),
				sdk.NewAttribute(types.AttributeKeyAmount, coins.String()),
			),
		)
	}
	return nil
}
