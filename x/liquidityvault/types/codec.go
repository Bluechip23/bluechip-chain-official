package types

import (
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/msgservice"
)

func RegisterInterfaces(registry cdctypes.InterfaceRegistry) {
	registry.RegisterImplementations((*sdk.Msg)(nil),
		&MsgDeposit{},
		&MsgInitiateWithdrawal{},
		&MsgSetRewardShare{},
		&MsgAllocateToPool{},
		&MsgDeallocateFromPool{},
		&MsgCollectPoolRewards{},
		&MsgClaimVaultRewards{},
		&MsgDepositToVault{},
		&MsgWithdrawFromVault{},
		&MsgClaimDepositRewards{},
		&MsgSetDelegationsClosed{},
		&MsgRegisterPool{},
		&MsgSetPoolEnabled{},
		&MsgUpdateParams{},
	)
	msgservice.RegisterMsgServiceDesc(registry, &_Msg_serviceDesc)
}
