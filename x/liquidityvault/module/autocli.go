package liquidityvault

import (
	autocliv1 "cosmossdk.io/api/cosmos/autocli/v1"

	modulev1 "bluechipChain/api/bluechipchain/liquidityvault"
)

// AutoCLIOptions implements the autocli.HasAutoCLIConfig interface.
func (am AppModule) AutoCLIOptions() *autocliv1.ModuleOptions {
	return &autocliv1.ModuleOptions{
		Query: &autocliv1.ServiceCommandDescriptor{
			Service: modulev1.Query_ServiceDesc.ServiceName,
			RpcCommandOptions: []*autocliv1.RpcCommandOptions{
				{
					RpcMethod: "Params",
					Use:       "params",
					Short:     "Shows the parameters of the module",
				},
				{
					RpcMethod:      "Vault",
					Use:            "vault [validator-address]",
					Short:          "Shows a validator's liquidity vault and pending withdrawals",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "validator_address"}},
				},
				{
					RpcMethod: "Vaults",
					Use:       "vaults",
					Short:     "Lists all liquidity vaults",
				},
				{
					RpcMethod:      "CompositeScore",
					Use:            "composite-score [validator-address]",
					Short:          "Shows a validator's composite score (staked tokens + vault balance + position value)",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "validator_address"}},
				},
				{
					RpcMethod: "Pools",
					Use:       "pools",
					Short:     "Lists all registered liquidity pools",
				},
				{
					RpcMethod:      "Positions",
					Use:            "positions [validator-address]",
					Short:          "Shows a validator's pool positions and pending deallocations",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "validator_address"}},
				},
				{
					RpcMethod:      "ValuePosts",
					Use:            "value-posts [validator-address]",
					Short:          "Shows a validator's vault value posts, their median, and the next post time",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "validator_address"}},
				},
				{
					RpcMethod: "SetRanking",
					Use:       "set-ranking",
					Short:     "Shows the shadow complex-check ranking (staked tokens, composite score tiebreaker)",
				},
				{
					RpcMethod: "DelegatorReward",
					Use:       "delegator-reward [delegator-address] [validator-address]",
					Short:     "Shows a delegator's claimable vault rewards from one validator",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{
						{ProtoField: "delegator_address"},
						{ProtoField: "validator_address"},
					},
				},
				{
					RpcMethod:      "VaultBatches",
					Use:            "vault-batches [validator-address]",
					Short:          "Lists the batches of delegators' deposits in a validator's vault",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "validator_address"}},
				},
				{
					RpcMethod:      "VaultDeposits",
					Use:            "vault-deposits [depositor-address]",
					Short:          "Shows a depositor's vault deposits, what they are worth, and pending payouts",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "depositor_address"}},
				},
			},
		},
		Tx: &autocliv1.ServiceCommandDescriptor{
			Service:              modulev1.Msg_ServiceDesc.ServiceName,
			EnhanceCustomCommand: true,
			RpcCommandOptions: []*autocliv1.RpcCommandOptions{
				{
					RpcMethod:      "Deposit",
					Use:            "deposit [amount]",
					Short:          "Deposit bond-denom tokens from the validator account into its liquidity vault",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "amount"}},
				},
				{
					RpcMethod:      "InitiateWithdrawal",
					Use:            "initiate-withdrawal [amount]",
					Short:          "Start a grace-period withdrawal from the validator's liquidity vault",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "amount"}},
				},
				{
					RpcMethod: "SetRewardShare",
					Skip:      true, // see GetTxCmd: autocli cannot parse decimal fractions
				},
				{
					RpcMethod: "AllocateToPool",
					Use:       "allocate-to-pool [pool-id] [amount]",
					Short:     "Move vault cash, your own or a batch of deposits, into a registered liquidity pool",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{
						{ProtoField: "pool_id"},
						{ProtoField: "amount"},
					},
				},
				{
					RpcMethod: "DeallocateFromPool",
					Use:       "deallocate-from-pool [pool-id] [shares]",
					Short:     "Request removal of pool liquidity after the universal grace period",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{
						{ProtoField: "pool_id"},
						{ProtoField: "shares"},
					},
				},
				{
					RpcMethod: "CollectPoolRewards",
					Use:       "collect-pool-rewards [pool-id]",
					Short:     "Collect and distribute a pool's accrued liquidity fees",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{
						{ProtoField: "pool_id"},
					},
				},
				{
					RpcMethod: "ClaimVaultRewards",
					Use:       "claim-vault-rewards [validator-address]",
					Short:     "Claim your accrued vault rewards from one validator",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{
						{ProtoField: "validator_address"},
					},
				},
				{
					RpcMethod: "DepositToVault",
					Use:       "deposit-to-vault [validator-address] [amount]",
					Short:     "Put your own tokens into a validator's vault, sharing its pools' fees and losses",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{
						{ProtoField: "validator_address"},
						{ProtoField: "amount"},
					},
				},
				{
					RpcMethod: "WithdrawFromVault",
					Use:       "withdraw-from-vault [validator-address] [batch-id] [shares]",
					Short:     "Take your part of a batch out after the grace periods",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{
						{ProtoField: "validator_address"},
						{ProtoField: "batch_id"},
						{ProtoField: "shares"},
					},
				},
				{
					RpcMethod: "ClaimDepositRewards",
					Use:       "claim-deposit-rewards [validator-address] [batch-id]",
					Short:     "Claim the fees your deposit in a batch has earned",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{
						{ProtoField: "validator_address"},
						{ProtoField: "batch_id"},
					},
				},
				{
					RpcMethod:      "SetDelegationsClosed",
					Use:            "set-delegations-closed [true|false]",
					Short:          "Refuse, or accept again, new regular delegations to your validator",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "closed"}},
				},
				{
					RpcMethod: "RegisterPool",
					Skip:      true, // skipped because authority gated
				},
				{
					RpcMethod: "SetPoolEnabled",
					Skip:      true, // skipped because authority gated
				},
				{
					RpcMethod: "UpdateParams",
					Skip:      true, // skipped because authority gated
				},
			},
		},
	}
}
