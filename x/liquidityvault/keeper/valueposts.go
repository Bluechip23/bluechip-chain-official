package keeper

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"sort"
	"time"

	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/types"
)

// maxValuePostsPerBlock caps how many due value posts one end blocker
// takes, so a backlog is worked off over several blocks.
const maxValuePostsPerBlock = 10

// maxWindowChecksPerBlock caps how many open windows one end blocker draws
// for, oldest first.
const maxWindowChecksPerBlock = 500

// nominalBlockTime scales the per-block draw so that posts spread evenly over
// their window. Faster or slower blocks skew the spread, never the bounds.
const nominalBlockTime = 6 * time.Second

// GetValuePostHistory returns a validator's rolling value-post window.
func (k Keeper) GetValuePostHistory(ctx context.Context, valAddr sdk.ValAddress) types.ValuePostHistory {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	bz := store.Get(types.ValuePostHistoryKey(valAddr))
	if bz == nil {
		return types.ValuePostHistory{ValidatorAddress: valAddr.String()}
	}

	var history types.ValuePostHistory
	k.cdc.MustUnmarshal(bz, &history)
	return history
}

// SetValuePostHistory stores a validator's value-post window.
func (k Keeper) SetValuePostHistory(ctx context.Context, history types.ValuePostHistory) error {
	valAddr, err := sdk.ValAddressFromBech32(history.ValidatorAddress)
	if err != nil {
		return err
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	bz, err := k.cdc.Marshal(&history)
	if err != nil {
		return err
	}
	store.Set(types.ValuePostHistoryKey(valAddr), bz)
	return nil
}

// GetAllValuePostHistories returns every validator's value-post window.
func (k Keeper) GetAllValuePostHistories(ctx context.Context) []types.ValuePostHistory {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	iterator := storetypes.KVStorePrefixIterator(store, types.ValuePostHistoryKeyPrefix)
	defer iterator.Close()

	var histories []types.ValuePostHistory
	for ; iterator.Valid(); iterator.Next() {
		var history types.ValuePostHistory
		k.cdc.MustUnmarshal(iterator.Value(), &history)
		histories = append(histories, history)
	}
	return histories
}

// MedianOfPosts returns the median of the given posts' values, averaging
// the two middle values (truncated) for an even count, and zero for none.
func MedianOfPosts(posts []types.ValuePost) math.Int {
	if len(posts) == 0 {
		return math.ZeroInt()
	}
	values := make([]math.Int, len(posts))
	for i, post := range posts {
		values[i] = post.Value
	}
	sort.Slice(values, func(i, j int) bool { return values[i].LT(values[j]) })

	mid := len(values) / 2
	if len(values)%2 == 1 {
		return values[mid]
	}
	return values[mid-1].Add(values[mid]).QuoRaw(2)
}

// SetScheduledValuePost inserts a schedule entry.
func (k Keeper) SetScheduledValuePost(ctx context.Context, scheduled types.ScheduledValuePost) error {
	valAddr, err := sdk.ValAddressFromBech32(scheduled.ValidatorAddress)
	if err != nil {
		return err
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	bz, err := k.cdc.Marshal(&scheduled)
	if err != nil {
		return err
	}
	store.Set(types.ValuePostScheduleKey(scheduled.WindowStart, valAddr), bz)
	return nil
}

// GetAllScheduledValuePosts returns the whole schedule in time order.
func (k Keeper) GetAllScheduledValuePosts(ctx context.Context) []types.ScheduledValuePost {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	iterator := storetypes.KVStorePrefixIterator(store, types.ValuePostScheduleKeyPrefix)
	defer iterator.Close()

	var scheduled []types.ScheduledValuePost
	for ; iterator.Valid(); iterator.Next() {
		var entry types.ScheduledValuePost
		k.cdc.MustUnmarshal(iterator.Value(), &entry)
		scheduled = append(scheduled, entry)
	}
	return scheduled
}

// NextScheduledValuePost returns a validator's next post window, if any.
// It scans the time-ordered schedule and stops at the first match.
func (k Keeper) NextScheduledValuePost(ctx context.Context, valAddr sdk.ValAddress) (types.ScheduledValuePost, bool) {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	iterator := storetypes.KVStorePrefixIterator(store, types.ValuePostScheduleKeyPrefix)
	defer iterator.Close()

	valStr := valAddr.String()
	for ; iterator.Valid(); iterator.Next() {
		var entry types.ScheduledValuePost
		k.cdc.MustUnmarshal(iterator.Value(), &entry)
		if entry.ValidatorAddress == valStr {
			return entry, true
		}
	}
	return types.ScheduledValuePost{}, false
}

// scheduleNextValuePost opens a validator's next post window,
// [interval/2, interval*3/2] from now.
func (k Keeper) scheduleNextValuePost(ctx sdk.Context, valAddr sdk.ValAddress) error {
	interval := k.GetParams(ctx).ValuePostInterval
	return k.SetScheduledValuePost(ctx, types.ScheduledValuePost{
		ValidatorAddress: valAddr.String(),
		WindowStart:      ctx.BlockTime().Add(interval / 2),
		WindowEnd:        ctx.BlockTime().Add(interval + interval/2),
	})
}

// drawValuePost decides whether an open window's post is taken in this block.
// The draw is on the block's own hash, so nobody can prepare a vault or a
// pool price for a post they know is coming. A time fixed in advance would be
// readable from state by everyone.
func drawValuePost(ctx sdk.Context, scheduled types.ScheduledValuePost) bool {
	remaining := scheduled.WindowEnd.Sub(ctx.BlockTime())
	if remaining <= nominalBlockTime {
		return true
	}
	seed := sha256.Sum256(append(append([]byte{}, ctx.HeaderHash()...), scheduled.ValidatorAddress...))
	return binary.BigEndian.Uint64(seed[:8])%uint64(remaining) < uint64(nominalBlockTime)
}

// getCachedPoolState returns the last successfully observed state of a pool.
func (k Keeper) getCachedPoolState(ctx context.Context, poolID uint64) (poolState, bool) {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	bz := store.Get(types.CachedPoolValueKey(poolID))
	if bz == nil {
		return poolState{}, false
	}

	var cached types.CachedPoolValue
	k.cdc.MustUnmarshal(bz, &cached)
	return poolState{Liquidity: cached.Liquidity, Value: cached.Value}, true
}

// setCachedPoolState stores a pool's last observed state.
func (k Keeper) setCachedPoolState(ctx context.Context, poolID uint64, state poolState) error {
	return k.ImportCachedPoolValues(ctx, []types.CachedPoolValue{{PoolId: poolID, Value: state.Value, Liquidity: state.Liquidity}})
}

// GetAllCachedPoolValues returns every pool's cached state in pool-id
// order, for genesis export.
func (k Keeper) GetAllCachedPoolValues(ctx context.Context) []types.CachedPoolValue {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	iterator := storetypes.KVStorePrefixIterator(store, types.CachedPoolValueKeyPrefix)
	defer iterator.Close()

	var all []types.CachedPoolValue
	for ; iterator.Valid(); iterator.Next() {
		var cached types.CachedPoolValue
		k.cdc.MustUnmarshal(iterator.Value(), &cached)
		all = append(all, cached)
	}
	return all
}

// ImportCachedPoolValues writes cached pool states.
func (k Keeper) ImportCachedPoolValues(ctx context.Context, cached []types.CachedPoolValue) error {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	for _, entry := range cached {
		bz, err := k.cdc.Marshal(&entry)
		if err != nil {
			return err
		}
		store.Set(types.CachedPoolValueKey(entry.PoolId), bz)
	}
	return nil
}

// positionsValueWithFallback values a validator's pool positions, falling
// back per pool to the last cached value — and to zero with a log line when
// no cache exists — so a broken pool degrades the valuation gracefully
// rather than erroring or aborting the block. refresh controls whether
// successful observations update the cache (state-machine paths only; gRPC
// query handlers run on ephemeral stores where writes are meaningless).
func (k Keeper) positionsValueWithFallback(ctx sdk.Context, valAddr sdk.ValAddress, refresh bool) (math.Int, error) {
	total := math.ZeroInt()
	for _, position := range k.GetValidatorPositions(ctx, valAddr) {
		pool, found := k.GetPool(ctx, position.PoolId)
		if !found {
			return math.Int{}, types.ErrPoolNotFound.Wrapf("position references pool %d", position.PoolId)
		}

		state, err := k.queryPoolGuarded(ctx, pool)
		if err == nil {
			if refresh {
				if err := k.setCachedPoolState(ctx, position.PoolId, state); err != nil {
					return math.Int{}, err
				}
			}
		} else {
			cached, found := k.getCachedPoolState(ctx, position.PoolId)
			if !found {
				k.Logger().Error("pool unreachable with no cached value; valuing its positions at zero",
					"pool", position.PoolId, "validator", position.ValidatorAddress, "error", err)
				continue
			}
			k.Logger().Info("pool unreachable; using cached value",
				"pool", position.PoolId, "validator", position.ValidatorAddress)
			state = cached
		}

		total = total.Add(state.valueOfShares(position.Shares, k.GetPoolTotalShares(ctx, position.PoolId)))
	}
	return total, nil
}

// vaultTotalValueForPost values a vault (active balance plus positions) for
// a value post, refreshing the pool value cache on success.
func (k Keeper) vaultTotalValueForPost(ctx sdk.Context, valAddr sdk.ValAddress) (math.Int, error) {
	total := math.ZeroInt()
	if vault, found := k.GetVault(ctx, valAddr); found {
		total = total.Add(vault.Balance)
	}

	positions, err := k.positionsValueWithFallback(ctx, valAddr, true)
	if err != nil {
		return math.Int{}, err
	}
	return total.Add(positions), nil
}

// ProcessDueValuePosts takes the value posts drawn for this block and opens
// each vault's next window.
func (k Keeper) ProcessDueValuePosts(ctx sdk.Context) error {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))

	end := storetypes.PrefixEndBytes(types.ValuePostScheduleTimeKey(ctx.BlockTime()))
	iterator := store.Iterator(types.ValuePostScheduleKeyPrefix, end)
	defer iterator.Close()

	var due []types.ScheduledValuePost
	for checked := 0; iterator.Valid() && checked < maxWindowChecksPerBlock && len(due) < maxValuePostsPerBlock; checked++ {
		var entry types.ScheduledValuePost
		k.cdc.MustUnmarshal(iterator.Value(), &entry)
		if drawValuePost(ctx, entry) {
			due = append(due, entry)
		}
		iterator.Next()
	}
	if err := iterator.Close(); err != nil {
		return err
	}

	for _, entry := range due {
		valAddr, err := sdk.ValAddressFromBech32(entry.ValidatorAddress)
		if err != nil {
			return err
		}
		store.Delete(types.ValuePostScheduleKey(entry.WindowStart, valAddr))
		// The next window opens even if this post fails, so one bad pool
		// costs a vault a single post rather than its whole cadence.
		if err := k.scheduleNextValuePost(ctx, valAddr); err != nil {
			return err
		}
		if err := isolated(ctx, func(ctx sdk.Context) error {
			return k.takeValuePost(ctx, valAddr)
		}); err != nil {
			k.Logger().Error("value post failed", "validator", entry.ValidatorAddress, "error", err)
		}
	}
	return nil
}

// takeValuePost appends the vault's current value to its rolling window.
func (k Keeper) takeValuePost(ctx sdk.Context, valAddr sdk.ValAddress) error {
	value, err := k.vaultTotalValueForPost(ctx, valAddr)
	if err != nil {
		return err
	}
	history := k.GetValuePostHistory(ctx, valAddr)
	history.Posts = append(history.Posts, types.ValuePost{Value: value, PostTime: ctx.BlockTime()})
	if len(history.Posts) > types.ValuePostWindow {
		history.Posts = history.Posts[len(history.Posts)-types.ValuePostWindow:]
	}
	if err := k.SetValuePostHistory(ctx, history); err != nil {
		return err
	}

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeValuePost,
			sdk.NewAttribute(types.AttributeKeyValidator, history.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyAmount, value.String()),
		),
	)
	return nil
}
