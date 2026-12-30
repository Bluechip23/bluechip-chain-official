package liquidityvault_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	keepertest "bluechipChain/testutil/keeper"
	"bluechipChain/testutil/nullify"
	liquidityvault "bluechipChain/x/liquidityvault/module"
	"bluechipChain/x/liquidityvault/types"
)

func TestGenesisRoundTrip(t *testing.T) {
	valAddr := sdk.ValAddress([]byte("validator-operator-1")).String()
	genesisState := types.GenesisState{
		Params: types.NewParams(math.NewInt(1_000_000), 48*time.Hour, 24*time.Hour, 20*time.Hour, types.DefaultDelegationCloseRatio, types.DefaultMinVaultDeposit),
		Vaults: []types.Vault{
			{
				ValidatorAddress:     valAddr,
				Balance:              math.NewInt(750),
				DelegatorRewardShare: math.LegacyNewDecWithPrec(6, 1),
				RewardIndex:          math.LegacyNewDecWithPrec(5, 1),
				OutstandingRewards:   math.LegacyNewDec(40),
				OperatorRewards:      math.NewInt(7),
				DepositedCash:        math.ZeroInt(),
				NextBatchId:          1,
			},
		},
		PendingWithdrawals: []types.PendingWithdrawal{
			{
				ValidatorAddress: valAddr,
				RecipientAddress: sdk.AccAddress([]byte("validator-operator-1")).String(),
				Amount:           math.NewInt(250),
				CompleteTime:     time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC),
			},
		},
		ValuePostHistories: []types.ValuePostHistory{
			{
				ValidatorAddress: valAddr,
				Posts: []types.ValuePost{
					{Value: math.NewInt(700), PostTime: time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)},
					{Value: math.NewInt(750), PostTime: time.Date(2026, 9, 2, 4, 0, 0, 0, time.UTC)},
				},
			},
		},
		ScheduledValuePosts: []types.ScheduledValuePost{
			{
				ValidatorAddress: valAddr,
				WindowStart:      time.Date(2026, 9, 3, 1, 30, 0, 0, time.UTC),
				WindowEnd:        time.Date(2026, 9, 3, 21, 30, 0, 0, time.UTC),
			},
		},
		Pools: []types.RegisteredPool{
			{
				PoolId:             1,
				ContractAddress:    sdk.AccAddress([]byte("pool-contract-1-----")).String(),
				Description:        "creator pool one",
				Enabled:            true,
				RewardIndex:        math.LegacyNewDecWithPrec(3, 1),
				OutstandingRewards: math.NewInt(9),
			},
		},
		NextPoolId: 2,
		Positions: []types.PoolPosition{
			{
				ValidatorAddress: valAddr,
				PoolId:           1,
				Shares:           math.NewInt(120),
				RewardIndex:      math.LegacyNewDecWithPrec(1, 1),
			},
		},
		CachedPoolValues: []types.CachedPoolValue{
			{PoolId: 1, Value: math.NewInt(180), Liquidity: math.NewInt(120)},
		},
		DelegatorRewards: []types.DelegatorReward{
			{
				DelegatorAddress: sdk.AccAddress([]byte("delegator-1---------")).String(),
				ValidatorAddress: valAddr,
				Index:            math.LegacyNewDecWithPrec(25, 2),
				Accrued:          math.LegacyNewDecWithPrec(125, 1),
			},
		},
	}
	require.NoError(t, genesisState.Validate())

	k, ctx, _, _, _ := keepertest.LiquidityvaultKeeper(t)
	liquidityvault.InitGenesis(ctx, k, genesisState)
	got := liquidityvault.ExportGenesis(ctx, k)
	require.NotNil(t, got)

	nullify.Fill(&genesisState)
	nullify.Fill(got)

	require.Equal(t, genesisState.Params, got.Params)
	require.ElementsMatch(t, genesisState.Vaults, got.Vaults)
	require.ElementsMatch(t, genesisState.PendingWithdrawals, got.PendingWithdrawals)
	require.ElementsMatch(t, genesisState.ValuePostHistories, got.ValuePostHistories)
	require.ElementsMatch(t, genesisState.ScheduledValuePosts, got.ScheduledValuePosts)
	require.ElementsMatch(t, genesisState.Pools, got.Pools)
	require.Equal(t, genesisState.NextPoolId, got.NextPoolId)
	require.ElementsMatch(t, genesisState.Positions, got.Positions)
	require.ElementsMatch(t, genesisState.CachedPoolValues, got.CachedPoolValues)
	require.ElementsMatch(t, genesisState.DelegatorRewards, got.DelegatorRewards)
}
