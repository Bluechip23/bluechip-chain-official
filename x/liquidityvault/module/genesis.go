package liquidityvault

import (
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/keeper"
	"bluechipChain/x/liquidityvault/types"
)

// InitGenesis initializes the module's state from a provided genesis state.
// Pool total shares and pending-share reservations are derived state,
// recomputed here from the position and deallocation lists.
func InitGenesis(ctx sdk.Context, k keeper.Keeper, genState types.GenesisState) {
	k.EnsureModuleAccount(ctx)
	if err := k.SetParams(ctx, genState.Params); err != nil {
		panic(err)
	}
	for _, vault := range genState.Vaults {
		if err := k.SetVault(ctx, vault); err != nil {
			panic(err)
		}
	}
	for _, withdrawal := range genState.PendingWithdrawals {
		if err := k.SetPendingWithdrawal(ctx, withdrawal); err != nil {
			panic(err)
		}
	}
	for _, pool := range genState.Pools {
		if err := k.SetPool(ctx, pool); err != nil {
			panic(err)
		}
	}
	if genState.NextPoolId > 0 {
		k.SetNextPoolID(ctx, genState.NextPoolId)
	}
	if err := k.ImportPositions(ctx, genState.Positions, genState.BatchPositions); err != nil {
		panic(err)
	}
	if err := k.ImportPendingDeallocations(ctx, genState.PendingDeallocations); err != nil {
		panic(err)
	}
	for _, history := range genState.ValuePostHistories {
		if err := k.SetValuePostHistory(ctx, history); err != nil {
			panic(err)
		}
	}
	if err := k.ImportValuePostSchedule(ctx, genState.Vaults, genState.ScheduledValuePosts); err != nil {
		panic(err)
	}
	if err := k.ImportCachedPoolValues(ctx, genState.CachedPoolValues); err != nil {
		panic(err)
	}
	for _, reward := range genState.DelegatorRewards {
		if err := k.SetDelegatorReward(ctx, reward); err != nil {
			panic(err)
		}
	}
	for _, batch := range genState.Batches {
		if err := k.SetBatch(ctx, batch); err != nil {
			panic(err)
		}
	}
	for _, sum := range genState.DepositorPools {
		if err := k.SetDepositorPool(ctx, sum); err != nil {
			panic(err)
		}
	}
	for _, deposit := range genState.Deposits {
		if err := k.SetDeposit(ctx, deposit); err != nil {
			panic(err)
		}
	}
}

// ExportGenesis returns the module's exported genesis.
func ExportGenesis(ctx sdk.Context, k keeper.Keeper) *types.GenesisState {
	genesis := types.DefaultGenesis()
	genesis.Params = k.GetParams(ctx)
	genesis.Vaults = k.GetAllVaults(ctx)
	genesis.PendingWithdrawals = k.GetAllPendingWithdrawals(ctx)
	genesis.Pools = k.GetAllPools(ctx)
	genesis.NextPoolId = k.GetNextPoolID(ctx)
	genesis.Positions = k.GetAllPositions(ctx)
	genesis.PendingDeallocations = k.GetAllPendingDeallocations(ctx)
	genesis.ValuePostHistories = k.GetAllValuePostHistories(ctx)
	genesis.ScheduledValuePosts = k.GetAllScheduledValuePosts(ctx)
	genesis.CachedPoolValues = k.GetAllCachedPoolValues(ctx)
	genesis.DelegatorRewards = k.GetAllDelegatorRewards(ctx)
	genesis.Batches = k.GetAllBatches(ctx)
	genesis.BatchPositions = k.GetAllBatchPositions(ctx)
	genesis.DepositorPools = k.GetAllDepositorPools(ctx)
	genesis.Deposits = k.GetAllDeposits(ctx)

	return genesis
}
