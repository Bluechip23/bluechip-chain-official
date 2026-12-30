package keeper

import (
	"context"

	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/gogoproto/proto"

	"bluechipChain/x/liquidityvault/types"
)

// This file is the storage of depositors' money: batches, their pool
// positions, the per-pool sums of those, and the deposits. A record whose
// shares reach zero is deleted.

// record is a pointer to a stored message of type T.
type record[T any] interface {
	*T
	proto.Message
}

func getRecord[T any, P record[T]](ctx context.Context, k Keeper, key []byte) (value T, found bool) {
	bz := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx)).Get(key)
	if bz == nil {
		return value, false
	}
	k.cdc.MustUnmarshal(bz, P(&value))
	return value, true
}

// setShareRecord stores a record, or deletes it when it has no shares left.
func setShareRecord(ctx context.Context, k Keeper, key []byte, shares math.Int, value proto.Message) error {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	if shares.IsZero() {
		store.Delete(key)
		return nil
	}
	bz, err := k.cdc.Marshal(value)
	if err != nil {
		return err
	}
	store.Set(key, bz)
	return nil
}

func listRecords[T any, P record[T]](ctx context.Context, k Keeper, prefix []byte) []T {
	iterator := storetypes.KVStorePrefixIterator(runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx)), prefix)
	defer iterator.Close()

	var values []T
	for ; iterator.Valid(); iterator.Next() {
		var value T
		k.cdc.MustUnmarshal(iterator.Value(), P(&value))
		values = append(values, value)
	}
	return values
}

// GetBatch returns a batch, if it exists.
func (k Keeper) GetBatch(ctx context.Context, fund types.Fund) (types.VaultBatch, bool) {
	return getRecord[types.VaultBatch](ctx, k, types.BatchKey(fund))
}

// SetBatch stores a batch.
func (k Keeper) SetBatch(ctx context.Context, batch types.VaultBatch) error {
	fund, err := batch.Fund()
	if err != nil {
		return err
	}
	return setShareRecord(ctx, k, types.BatchKey(fund), batch.Shares, &batch)
}

// GetAllBatches returns every batch of every vault.
func (k Keeper) GetAllBatches(ctx context.Context) []types.VaultBatch {
	return listRecords[types.VaultBatch](ctx, k, types.BatchKeyPrefix)
}

// GetBatchPosition returns a batch's position in a pool, if it exists.
func (k Keeper) GetBatchPosition(ctx context.Context, fund types.Fund, poolID uint64) (types.BatchPosition, bool) {
	return getRecord[types.BatchPosition](ctx, k, types.BatchPositionKey(fund, poolID))
}

func (k Keeper) setBatchPosition(ctx context.Context, position types.BatchPosition) error {
	valAddr, err := sdk.ValAddressFromBech32(position.ValidatorAddress)
	if err != nil {
		return err
	}
	fund := types.Fund{Validator: valAddr, BatchID: position.BatchId}
	return setShareRecord(ctx, k, types.BatchPositionKey(fund, position.PoolId), position.Shares, &position)
}

// GetBatchPositions returns a batch's positions in pool-id order.
func (k Keeper) GetBatchPositions(ctx context.Context, fund types.Fund) []types.BatchPosition {
	return listRecords[types.BatchPosition](ctx, k, types.BatchPositionKeyPrefixForBatch(fund))
}

// GetAllBatchPositions returns every batch position.
func (k Keeper) GetAllBatchPositions(ctx context.Context) []types.BatchPosition {
	return listRecords[types.BatchPosition](ctx, k, types.BatchPositionKeyPrefix)
}

// GetDepositorPool returns the sum of a validator's batch positions in a
// pool, if it has any.
func (k Keeper) GetDepositorPool(ctx context.Context, valAddr sdk.ValAddress, poolID uint64) (types.DepositorPool, bool) {
	return getRecord[types.DepositorPool](ctx, k, types.DepositorPoolKey(valAddr, poolID))
}

// SetDepositorPool stores the sum of a validator's batch positions in a pool.
func (k Keeper) SetDepositorPool(ctx context.Context, pool types.DepositorPool) error {
	valAddr, err := sdk.ValAddressFromBech32(pool.ValidatorAddress)
	if err != nil {
		return err
	}
	return setShareRecord(ctx, k, types.DepositorPoolKey(valAddr, pool.PoolId), pool.Shares, &pool)
}

// GetValidatorDepositorPools returns a validator's depositor pools in pool-id
// order.
func (k Keeper) GetValidatorDepositorPools(ctx context.Context, valAddr sdk.ValAddress) []types.DepositorPool {
	return listRecords[types.DepositorPool](ctx, k, types.DepositorPoolKeyPrefixForValidator(valAddr))
}

// GetAllDepositorPools returns every depositor pool.
func (k Keeper) GetAllDepositorPools(ctx context.Context) []types.DepositorPool {
	return listRecords[types.DepositorPool](ctx, k, types.DepositorPoolKeyPrefix)
}

// GetDeposit returns a depositor's stake in a batch, if it exists.
func (k Keeper) GetDeposit(ctx context.Context, depositor sdk.AccAddress, fund types.Fund) (types.VaultDeposit, bool) {
	return getRecord[types.VaultDeposit](ctx, k, types.DepositKey(depositor, fund))
}

// SetDeposit stores a depositor's stake in a batch.
func (k Keeper) SetDeposit(ctx context.Context, deposit types.VaultDeposit) error {
	depositor, err := sdk.AccAddressFromBech32(deposit.DepositorAddress)
	if err != nil {
		return err
	}
	valAddr, err := sdk.ValAddressFromBech32(deposit.ValidatorAddress)
	if err != nil {
		return err
	}
	fund := types.Fund{Validator: valAddr, BatchID: deposit.BatchId}
	return setShareRecord(ctx, k, types.DepositKey(depositor, fund), deposit.Shares, &deposit)
}

// GetAllDeposits returns every deposit of every depositor.
func (k Keeper) GetAllDeposits(ctx context.Context) []types.VaultDeposit {
	return listRecords[types.VaultDeposit](ctx, k, types.DepositKeyPrefix)
}
