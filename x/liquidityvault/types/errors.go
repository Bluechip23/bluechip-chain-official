package types

// DONTCOVER

import (
	sdkerrors "cosmossdk.io/errors"
)

// x/liquidityvault module sentinel errors
var (
	ErrInvalidSigner            = sdkerrors.Register(ModuleName, 1100, "expected gov account as only signer for proposal message")
	ErrValidatorNotFound        = sdkerrors.Register(ModuleName, 1101, "validator does not exist")
	ErrVaultNotFound            = sdkerrors.Register(ModuleName, 1102, "validator has no liquidity vault")
	ErrInvalidDeposit           = sdkerrors.Register(ModuleName, 1103, "invalid vault deposit")
	ErrInsufficientVaultBalance = sdkerrors.Register(ModuleName, 1104, "insufficient vault balance")
	ErrInvalidRewardShare       = sdkerrors.Register(ModuleName, 1105, "delegator reward share must be between 0 and 1")
	ErrStakeCapExceeded         = sdkerrors.Register(ModuleName, 1106, "delegation would exceed the validator stake cap")
	ErrInvalidWithdrawal        = sdkerrors.Register(ModuleName, 1107, "invalid vault withdrawal")
	ErrPoolNotFound             = sdkerrors.Register(ModuleName, 1108, "pool is not registered")
	ErrPoolDisabled             = sdkerrors.Register(ModuleName, 1109, "pool is disabled for new allocations")
	ErrPoolAlreadyRegistered    = sdkerrors.Register(ModuleName, 1110, "a pool is already registered for this contract")
	ErrPoolBridgeUnavailable    = sdkerrors.Register(ModuleName, 1111, "pool bridge (wasm keeper) is not available")
	ErrInvalidAllocation        = sdkerrors.Register(ModuleName, 1112, "invalid pool allocation")
	ErrInsufficientShares       = sdkerrors.Register(ModuleName, 1113, "insufficient pool shares")
	ErrPoolValueUnavailable     = sdkerrors.Register(ModuleName, 1114, "pool position value unavailable")
	ErrInvalidDeallocation      = sdkerrors.Register(ModuleName, 1115, "invalid pool deallocation")
	ErrSlippage                 = sdkerrors.Register(ModuleName, 1116, "pool result is below the requested minimum")
	ErrReentrantCall            = sdkerrors.Register(ModuleName, 1117, "vault messages are not allowed while a pool contract call is running")
	ErrPoolUndercollateralized  = sdkerrors.Register(ModuleName, 1118, "pool holds less liquidity than the shares issued against it")
	ErrDelegationsClosed        = sdkerrors.Register(ModuleName, 1119, "validator does not accept regular delegations")
	ErrBatchNotFound            = sdkerrors.Register(ModuleName, 1120, "vault has no such batch")
	ErrDepositNotFound          = sdkerrors.Register(ModuleName, 1121, "no deposit in this batch")
)
