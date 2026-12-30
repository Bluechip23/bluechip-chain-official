package keeper_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	keepertest "bluechipChain/testutil/keeper"
	"bluechipChain/x/liquidityvault/keeper"
	"bluechipChain/x/liquidityvault/types"
)

func post(v int64) types.ValuePost {
	return types.ValuePost{Value: math.NewInt(v), PostTime: time.Now().UTC()}
}

func TestMedianOfPosts(t *testing.T) {
	require.True(t, keeper.MedianOfPosts(nil).IsZero())
	require.Equal(t, math.NewInt(5), keeper.MedianOfPosts([]types.ValuePost{post(5)}))
	require.Equal(t, math.NewInt(7), keeper.MedianOfPosts([]types.ValuePost{post(9), post(5), post(7)}))
	// Even count: average of the two middles, truncated.
	require.Equal(t, math.NewInt(6), keeper.MedianOfPosts([]types.ValuePost{post(9), post(4), post(5), post(8)}))
	// Outliers are damped: one manipulated spike doesn't move the median.
	require.Equal(t, math.NewInt(10), keeper.MedianOfPosts([]types.ValuePost{post(10), post(10), post(10), post(10), post(10), post(1_000_000)}))
}

func TestValuePostLifecycle(t *testing.T) {
	k, ctx, stakingKeeper, bankKeeper, _ := keepertest.LiquidityvaultKeeper(t)
	start := time.Now().UTC()
	ctx = ctx.WithBlockTime(start)

	stakingKeeper.SetValidatorTokens(valAddr, math.NewInt(1_000))
	bankKeeper.SetBalance(valAccAddr, sdk.NewCoins(coin(500)))

	// The first deposit creates the vault and opens its first post window.
	require.NoError(t, k.Deposit(ctx, valAddr, coin(500)))
	next, found := k.NextScheduledValuePost(ctx, valAddr)
	require.True(t, found)
	interval := types.DefaultValuePostInterval
	require.Equal(t, start.Add(interval/2), next.WindowStart)
	require.Equal(t, start.Add(interval*3/2), next.WindowEnd)

	// Nothing posts before the window opens, whatever the block hash.
	for i := byte(0); i < 200; i++ {
		early := ctx.WithBlockTime(next.WindowStart.Add(-time.Second)).WithHeaderHash([]byte{i})
		require.NoError(t, k.ProcessDueValuePosts(early))
	}
	require.Empty(t, k.GetValuePostHistory(ctx, valAddr).Posts)

	// At the end of the window the post is taken for certain and the next
	// window opens.
	postCtx := ctx.WithBlockTime(next.WindowEnd)
	require.NoError(t, k.ProcessDueValuePosts(postCtx))
	history := k.GetValuePostHistory(ctx, valAddr)
	require.Len(t, history.Posts, 1)
	require.Equal(t, math.NewInt(500), history.Posts[0].Value)

	next2, found := k.NextScheduledValuePost(ctx, valAddr)
	require.True(t, found)
	require.True(t, next2.WindowEnd.After(next.WindowEnd))
}

func TestValuePostTimeDependsOnBlockHash(t *testing.T) {
	// Replay the same window under many block-hash histories. Posts must land
	// all over the window: a time derivable from state would always be equal.
	var early, late int
	seen := map[time.Time]bool{}
	const runs = 60
	for run := byte(0); run < runs; run++ {
		k, ctx, stakingKeeper, bankKeeper, _ := keepertest.LiquidityvaultKeeper(t)
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		ctx = ctx.WithBlockTime(start)
		params := types.DefaultParams()
		params.ValuePostInterval = time.Hour
		require.NoError(t, k.SetParams(ctx, params))
		stakingKeeper.SetValidatorTokens(valAddr, math.NewInt(1))
		bankKeeper.SetBalance(valAccAddr, sdk.NewCoins(coin(1)))
		require.NoError(t, k.Deposit(ctx, valAddr, coin(1)))

		for n := 1; len(k.GetValuePostHistory(ctx, valAddr).Posts) == 0; n++ {
			block := ctx.WithBlockTime(start.Add(time.Duration(n) * 6 * time.Second)).WithHeaderHash([]byte{run, byte(n), byte(n >> 8)})
			require.NoError(t, k.ProcessDueValuePosts(block))
		}
		at := k.GetValuePostHistory(ctx, valAddr).Posts[0].PostTime
		require.False(t, at.Before(start.Add(30*time.Minute)))
		require.False(t, at.After(start.Add(90*time.Minute)))
		seen[at] = true
		if at.Before(start.Add(time.Hour)) {
			early++
		} else {
			late++
		}
	}
	require.Greater(t, len(seen), runs/2)
	require.Greater(t, early, runs/4, "posts should be spread over the window")
	require.Greater(t, late, runs/4, "posts should be spread over the window")
}

func TestValuePostWindowTrimsToSix(t *testing.T) {
	k, ctx, stakingKeeper, bankKeeper, _ := keepertest.LiquidityvaultKeeper(t)
	ctx = ctx.WithBlockTime(time.Now().UTC())
	stakingKeeper.SetValidatorTokens(valAddr, math.NewInt(1))
	bankKeeper.SetBalance(valAccAddr, sdk.NewCoins(coin(100)))
	require.NoError(t, k.Deposit(ctx, valAddr, coin(100)))

	blockTime := ctx.BlockTime()
	for i := 0; i < 9; i++ {
		next, found := k.NextScheduledValuePost(ctx, valAddr)
		require.True(t, found)
		blockTime = next.WindowEnd
		require.NoError(t, k.ProcessDueValuePosts(ctx.WithBlockTime(blockTime)))
	}

	history := k.GetValuePostHistory(ctx, valAddr)
	require.Len(t, history.Posts, 6)
}

func TestCompositeScoreUsesMedianOncePostsExist(t *testing.T) {
	k, ctx, _, _, wasmKeeper, poolID := setupPool(t)
	_, err := k.AllocateToPool(ctx, types.OperatorFund(valAddr), poolID, coin(600), math.ZeroInt())
	require.NoError(t, err)

	// Take one post at the current value (400 active + 600 position).
	next, found := k.NextScheduledValuePost(ctx, valAddr)
	require.True(t, found)
	require.NoError(t, k.ProcessDueValuePosts(ctx.WithBlockTime(next.WindowEnd)))

	// The pool then spikes to 60_000. The live position value follows, but
	// the median (single post at 1_000) keeps the score damped.
	wasmKeeper.SetPoolValue(poolContract, math.NewInt(60_000))
	score, err := k.GetCompositeScore(ctx, valAddr)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(60_000), score.PositionValue)
	require.Equal(t, math.NewInt(1_000), score.MedianVaultValue)
	require.Equal(t, math.NewInt(1_000+1_000), score.Score) // staked 1000 + median 1000
}

func TestValuePostFallsBackToCachedPoolValue(t *testing.T) {
	k, ctx, _, _, wasmKeeper, poolID := setupPool(t)
	_, err := k.AllocateToPool(ctx, types.OperatorFund(valAddr), poolID, coin(600), math.ZeroInt())
	require.NoError(t, err)

	// First post succeeds and caches the pool value (600).
	next, _ := k.NextScheduledValuePost(ctx, valAddr)
	require.NoError(t, k.ProcessDueValuePosts(ctx.WithBlockTime(next.WindowEnd)))
	history := k.GetValuePostHistory(ctx, valAddr)
	require.Equal(t, math.NewInt(1_000), history.Posts[0].Value) // 400 active + 600 position

	// The pool goes dark; the next post uses the cached 600 instead of
	// zeroing the position or aborting the end blocker.
	wasmKeeper.Pools[poolContract.String()].FailQuery = true
	next, _ = k.NextScheduledValuePost(ctx, valAddr)
	require.NoError(t, k.ProcessDueValuePosts(ctx.WithBlockTime(next.WindowEnd)))
	history = k.GetValuePostHistory(ctx, valAddr)
	require.Len(t, history.Posts, 2)
	require.Equal(t, math.NewInt(1_000), history.Posts[1].Value)
}

func TestFirstPostUsesAllocationCachedValueWhenPoolDark(t *testing.T) {
	// The allocation itself caches the observed pool value, so a pool that
	// goes dark before the vault's FIRST post still gets valued from that
	// observation instead of zero.
	k, ctx, _, _, wasmKeeper, poolID := setupPool(t)
	_, err := k.AllocateToPool(ctx, types.OperatorFund(valAddr), poolID, coin(600), math.ZeroInt())
	require.NoError(t, err)

	wasmKeeper.Pools[poolContract.String()].FailQuery = true
	next, found := k.NextScheduledValuePost(ctx, valAddr)
	require.True(t, found)
	require.NoError(t, k.ProcessDueValuePosts(ctx.WithBlockTime(next.WindowEnd)))

	history := k.GetValuePostHistory(ctx, valAddr)
	require.Len(t, history.Posts, 1)
	require.Equal(t, math.NewInt(1_000), history.Posts[0].Value) // 400 active + cached 600
}

func TestSetRankingShadowQuery(t *testing.T) {
	k, ctx, stakingKeeper, bankKeeper, _, poolID := setupPool(t)
	_ = poolID

	// val1: 1000 staked, 1000 vault. val2: 1000 staked, 200 vault.
	// val3: 5000 staked, no vault.
	stakingKeeper.SetValidatorTokens(val2Addr, math.NewInt(1_000))
	bankKeeper.SetBalance(val2AccAddr, sdk.NewCoins(coin(200)))
	require.NoError(t, k.Deposit(ctx, val2Addr, coin(200)))

	val3 := sdk.ValAddress([]byte("validator-operator-3"))
	stakingKeeper.SetValidatorTokens(val3, math.NewInt(5_000))

	resp, err := k.SetRanking(ctx, &types.QuerySetRankingRequest{})
	require.NoError(t, err)
	require.Len(t, resp.Validators, 3)

	// Highest stake first; the equal-stake pair is broken by composite
	// score (vault value), per the design document's complex check.
	require.Equal(t, val3.String(), resp.Validators[0].ValidatorAddress)
	require.Equal(t, valAddr.String(), resp.Validators[1].ValidatorAddress)
	require.Equal(t, math.NewInt(2_000), resp.Validators[1].CompositeScore)
	require.Equal(t, val2Addr.String(), resp.Validators[2].ValidatorAddress)
	require.Equal(t, math.NewInt(1_200), resp.Validators[2].CompositeScore)
}

func TestValuePostsQuery(t *testing.T) {
	k, ctx, stakingKeeper, bankKeeper, _ := keepertest.LiquidityvaultKeeper(t)
	ctx = ctx.WithBlockTime(time.Now().UTC())
	stakingKeeper.SetValidatorTokens(valAddr, math.NewInt(1))
	bankKeeper.SetBalance(valAccAddr, sdk.NewCoins(coin(300)))
	require.NoError(t, k.Deposit(ctx, valAddr, coin(300)))

	next, _ := k.NextScheduledValuePost(ctx, valAddr)
	require.NoError(t, k.ProcessDueValuePosts(ctx.WithBlockTime(next.WindowEnd)))

	resp, err := k.ValuePosts(ctx, &types.QueryValuePostsRequest{ValidatorAddress: valAddr.String()})
	require.NoError(t, err)
	require.Len(t, resp.Posts, 1)
	require.Equal(t, math.NewInt(300), resp.Median)
	require.True(t, resp.NextWindowEnd.After(*resp.NextWindowStart))
}
