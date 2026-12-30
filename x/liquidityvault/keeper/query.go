package keeper

import (
	"context"
	"sort"

	"cosmossdk.io/math"
	"cosmossdk.io/store/prefix"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"bluechipChain/x/liquidityvault/types"
)

var _ types.QueryServer = Keeper{}

// Params queries the parameters of the module.
func (k Keeper) Params(goCtx context.Context, req *types.QueryParamsRequest) (*types.QueryParamsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}

	return &types.QueryParamsResponse{Params: k.GetParams(goCtx)}, nil
}

// Vault queries a validator's Liquidity Vault and its pending withdrawals.
func (k Keeper) Vault(goCtx context.Context, req *types.QueryVaultRequest) (*types.QueryVaultResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	valAddr, err := sdk.ValAddressFromBech32(req.ValidatorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid validator address")
	}

	vault, found := k.GetVault(goCtx, valAddr)
	if !found {
		return nil, status.Error(codes.NotFound, "validator has no liquidity vault")
	}

	return &types.QueryVaultResponse{
		Vault:              vault,
		PendingWithdrawals: k.GetPendingWithdrawals(goCtx, valAddr),
	}, nil
}

// Vaults queries all Liquidity Vaults.
func (k Keeper) Vaults(goCtx context.Context, req *types.QueryVaultsRequest) (*types.QueryVaultsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(goCtx))
	vaultStore := prefix.NewStore(store, types.VaultKeyPrefix)

	var vaults []types.Vault
	pageRes, err := query.Paginate(vaultStore, req.Pagination, func(key []byte, value []byte) error {
		var vault types.Vault
		if err := k.cdc.Unmarshal(value, &vault); err != nil {
			return err
		}
		vaults = append(vaults, vault)
		return nil
	})
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	return &types.QueryVaultsResponse{Vaults: vaults, Pagination: pageRes}, nil
}

// CompositeScore queries a validator's composite score.
func (k Keeper) CompositeScore(goCtx context.Context, req *types.QueryCompositeScoreRequest) (*types.QueryCompositeScoreResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	valAddr, err := sdk.ValAddressFromBech32(req.ValidatorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid validator address")
	}

	score, err := k.GetCompositeScore(goCtx, valAddr)
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}

	return &types.QueryCompositeScoreResponse{
		StakedTokens:     score.StakedTokens,
		VaultBalance:     score.VaultBalance,
		PositionValue:    score.PositionValue,
		MedianVaultValue: score.MedianVaultValue,
		CompositeScore:   score.Score,
	}, nil
}

// ValuePosts queries a validator's value-post window and its median.
func (k Keeper) ValuePosts(goCtx context.Context, req *types.QueryValuePostsRequest) (*types.QueryValuePostsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	valAddr, err := sdk.ValAddressFromBech32(req.ValidatorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid validator address")
	}

	history := k.GetValuePostHistory(goCtx, valAddr)
	resp := &types.QueryValuePostsResponse{
		Posts:  history.Posts,
		Median: MedianOfPosts(history.Posts),
	}
	if next, found := k.NextScheduledValuePost(goCtx, valAddr); found {
		resp.NextWindowStart, resp.NextWindowEnd = &next.WindowStart, &next.WindowEnd
	}
	return resp, nil
}

// SetRanking queries the shadow complex-check ranking: validators ordered
// by staked tokens with the composite score as tiebreaker. Observability
// only; it has no effect on the actual validator set.
func (k Keeper) SetRanking(goCtx context.Context, req *types.QuerySetRankingRequest) (*types.QuerySetRankingResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}

	validators, err := k.stakingKeeper.GetAllValidators(goCtx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	sdkCtx := sdk.UnwrapSDKContext(goCtx)
	ranked := make([]types.RankedValidator, 0, len(validators))
	for _, validator := range validators {
		valAddr, err := sdk.ValAddressFromBech32(validator.GetOperator())
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}

		// Same definition as GetCompositeScore's vault component; dark
		// pools degrade to their cached values so one broken contract
		// cannot take down the whole ranking.
		vaultBalance := math.ZeroInt()
		positionValue := math.ZeroInt()
		if vault, found := k.GetVault(goCtx, valAddr); found {
			vaultBalance = vault.Cash()
			positionValue, err = k.positionsValueWithFallback(sdkCtx, valAddr, false)
			if err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
		}
		median := k.medianVaultValueOrLive(sdkCtx, valAddr, vaultBalance, positionValue)

		staked := validator.GetTokens()
		ranked = append(ranked, types.RankedValidator{
			ValidatorAddress: validator.GetOperator(),
			StakedTokens:     staked,
			MedianVaultValue: median,
			CompositeScore:   staked.Add(median),
		})
	}

	// The design document's complex check: staked tokens first, composite
	// score as the tiebreaker; address as a final deterministic tiebreak.
	sort.SliceStable(ranked, func(i, j int) bool {
		if !ranked[i].StakedTokens.Equal(ranked[j].StakedTokens) {
			return ranked[i].StakedTokens.GT(ranked[j].StakedTokens)
		}
		if !ranked[i].CompositeScore.Equal(ranked[j].CompositeScore) {
			return ranked[i].CompositeScore.GT(ranked[j].CompositeScore)
		}
		return ranked[i].ValidatorAddress < ranked[j].ValidatorAddress
	})

	return &types.QuerySetRankingResponse{Validators: ranked}, nil
}

// DelegatorReward queries a delegator's claimable vault rewards from one
// validator.
func (k Keeper) DelegatorReward(goCtx context.Context, req *types.QueryDelegatorRewardRequest) (*types.QueryDelegatorRewardResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	delAddr, err := sdk.AccAddressFromBech32(req.DelegatorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid delegator address")
	}
	valAddr, err := sdk.ValAddressFromBech32(req.ValidatorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid validator address")
	}

	claimable, err := k.ClaimableReward(goCtx, delAddr, valAddr)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryDelegatorRewardResponse{Claimable: claimable}, nil
}

// Pools queries all registered liquidity pools.
func (k Keeper) Pools(goCtx context.Context, req *types.QueryPoolsRequest) (*types.QueryPoolsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(goCtx))
	poolStore := prefix.NewStore(store, types.PoolKeyPrefix)

	var pools []types.RegisteredPool
	pageRes, err := query.Paginate(poolStore, req.Pagination, func(key []byte, value []byte) error {
		var pool types.RegisteredPool
		if err := k.cdc.Unmarshal(value, &pool); err != nil {
			return err
		}
		pools = append(pools, pool)
		return nil
	})
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	return &types.QueryPoolsResponse{Pools: pools, Pagination: pageRes}, nil
}

// Positions queries a validator's pool positions with current values.
func (k Keeper) Positions(goCtx context.Context, req *types.QueryPositionsRequest) (*types.QueryPositionsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	valAddr, err := sdk.ValAddressFromBech32(req.ValidatorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid validator address")
	}

	var views []types.PositionView
	for _, position := range k.GetValidatorPositions(goCtx, valAddr) {
		pool, found := k.GetPool(goCtx, position.PoolId)
		if !found {
			return nil, status.Errorf(codes.Internal, "position references unregistered pool %d", position.PoolId)
		}
		state, err := k.queryPoolGuarded(sdk.UnwrapSDKContext(goCtx), pool)
		if err != nil {
			return nil, status.Error(codes.Unavailable, err.Error())
		}
		views = append(views, types.PositionView{
			Position: position,
			Value:    state.valueOfShares(position.Shares, k.GetPoolTotalShares(goCtx, position.PoolId)),
		})
	}

	return &types.QueryPositionsResponse{
		Positions:            views,
		PendingDeallocations: k.GetPendingDeallocations(goCtx, valAddr),
	}, nil
}

// VaultBatches queries the batches of depositors' money in a vault.
func (k Keeper) VaultBatches(goCtx context.Context, req *types.QueryVaultBatchesRequest) (*types.QueryVaultBatchesResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	valAddr, err := sdk.ValAddressFromBech32(req.ValidatorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid validator address")
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(goCtx))
	var views []types.BatchView
	pageRes, err := query.Paginate(prefix.NewStore(store, types.BatchKeyPrefixForValidator(valAddr)), req.Pagination, func(_ []byte, value []byte) error {
		var batch types.VaultBatch
		if err := k.cdc.Unmarshal(value, &batch); err != nil {
			return err
		}
		views = append(views, types.BatchView{
			Batch:     batch,
			Positions: k.GetBatchPositions(goCtx, types.Fund{Validator: valAddr, BatchID: batch.BatchId}),
		})
		return nil
	})
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryVaultBatchesResponse{Batches: views, Pagination: pageRes}, nil
}

// VaultDeposits queries everything a depositor has in vaults, including what
// is on its way out.
func (k Keeper) VaultDeposits(goCtx context.Context, req *types.QueryVaultDepositsRequest) (*types.QueryVaultDepositsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	depositor, err := sdk.AccAddressFromBech32(req.DepositorAddress)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid depositor address")
	}

	sdkCtx := sdk.UnwrapSDKContext(goCtx)
	resp := &types.QueryVaultDepositsResponse{}
	states := make(map[uint64]poolState) // each contract is asked only once
	exits := make(map[string]bool)
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(goCtx))
	resp.Pagination, err = query.Paginate(prefix.NewStore(store, types.DepositKeyPrefixForDepositor(depositor)), req.Pagination, func(_ []byte, value []byte) error {
		var deposit types.VaultDeposit
		if err := k.cdc.Unmarshal(value, &deposit); err != nil {
			return err
		}
		valAddr, err := sdk.ValAddressFromBech32(deposit.ValidatorAddress)
		if err != nil {
			return err
		}
		fund := types.Fund{Validator: valAddr, BatchID: deposit.BatchId}
		batch, found := k.GetBatch(goCtx, fund)
		if !found {
			return types.ErrBatchNotFound.Wrap(fund.String())
		}
		if batch.ExitOwner != "" {
			exits[fund.String()] = true
		}

		view := types.DepositView{
			Deposit:       deposit,
			Cash:          batch.Cash.Mul(deposit.Shares).Quo(batch.Shares),
			PositionValue: math.ZeroInt(),
		}
		for _, position := range k.GetBatchPositions(goCtx, fund) {
			state, known := states[position.PoolId]
			if !known {
				state = k.poolStateWithFallback(sdkCtx, position.PoolId)
				states[position.PoolId] = state
			}
			slice := position.Shares.Mul(deposit.Shares).Quo(batch.Shares)
			view.PositionValue = view.PositionValue.Add(state.valueOfShares(slice, k.GetPoolTotalShares(goCtx, position.PoolId)))
		}
		if view.Claimable, err = k.ClaimableDepositRewards(goCtx, depositor, fund); err != nil {
			return err
		}
		resp.Deposits = append(resp.Deposits, view)
		return nil
	})
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	k.IteratePendingWithdrawals(goCtx, func(withdrawal types.PendingWithdrawal) bool {
		if withdrawal.RecipientAddress == req.DepositorAddress {
			resp.PendingWithdrawals = append(resp.PendingWithdrawals, withdrawal)
		}
		return false
	})
	k.IteratePendingDeallocations(goCtx, func(deallocation types.PendingDeallocation) bool {
		if fund, err := deallocation.Fund(); err == nil && exits[fund.String()] {
			resp.PendingDeallocations = append(resp.PendingDeallocations, deallocation)
		}
		return false
	})
	return resp, nil
}

// poolStateWithFallback reads a pool's state for display, using the last
// observed one, or zero, when its contract does not answer.
func (k Keeper) poolStateWithFallback(ctx sdk.Context, poolID uint64) poolState {
	if pool, found := k.GetPool(ctx, poolID); found {
		if state, err := k.queryPoolGuarded(ctx, pool); err == nil {
			return state
		}
	}
	if state, found := k.getCachedPoolState(ctx, poolID); found {
		return state
	}
	return poolState{Liquidity: math.ZeroInt(), Value: math.ZeroInt()}
}
