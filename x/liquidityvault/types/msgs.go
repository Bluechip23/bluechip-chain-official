package types

import (
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

var (
	_ sdk.Msg = &MsgDeposit{}
	_ sdk.Msg = &MsgInitiateWithdrawal{}
	_ sdk.Msg = &MsgSetRewardShare{}
	_ sdk.Msg = &MsgAllocateToPool{}
	_ sdk.Msg = &MsgDeallocateFromPool{}
	_ sdk.Msg = &MsgCollectPoolRewards{}
	_ sdk.Msg = &MsgClaimVaultRewards{}
	_ sdk.Msg = &MsgDepositToVault{}
	_ sdk.Msg = &MsgWithdrawFromVault{}
	_ sdk.Msg = &MsgClaimDepositRewards{}
	_ sdk.Msg = &MsgSetDelegationsClosed{}
	_ sdk.Msg = &MsgRegisterPool{}
	_ sdk.Msg = &MsgSetPoolEnabled{}
	_ sdk.Msg = &MsgUpdateParams{}
)

// ValidateBasic does a sanity check on the provided data.
func (m *MsgDeposit) ValidateBasic() error {
	if _, err := sdk.ValAddressFromBech32(m.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid validator address")
	}
	if err := m.Amount.Validate(); err != nil {
		return errorsmod.Wrap(ErrInvalidDeposit, err.Error())
	}
	if m.Amount.IsZero() {
		return errorsmod.Wrap(ErrInvalidDeposit, "deposit amount cannot be zero")
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgInitiateWithdrawal) ValidateBasic() error {
	if _, err := sdk.ValAddressFromBech32(m.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid validator address")
	}
	if err := m.Amount.Validate(); err != nil {
		return errorsmod.Wrap(ErrInvalidWithdrawal, err.Error())
	}
	if m.Amount.IsZero() {
		return errorsmod.Wrap(ErrInvalidWithdrawal, "withdrawal amount cannot be zero")
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgSetRewardShare) ValidateBasic() error {
	if _, err := sdk.ValAddressFromBech32(m.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid validator address")
	}
	return ValidateRewardShare(m.DelegatorRewardShare)
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgAllocateToPool) ValidateBasic() error {
	if _, err := sdk.ValAddressFromBech32(m.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid validator address")
	}
	if m.PoolId == 0 {
		return errorsmod.Wrap(ErrInvalidAllocation, "pool id cannot be zero")
	}
	if err := m.Amount.Validate(); err != nil {
		return errorsmod.Wrap(ErrInvalidAllocation, err.Error())
	}
	if m.Amount.IsZero() {
		return errorsmod.Wrap(ErrInvalidAllocation, "allocation amount cannot be zero")
	}
	return validateMinimum(ErrInvalidAllocation, m.MinShares)
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgDeallocateFromPool) ValidateBasic() error {
	if _, err := sdk.ValAddressFromBech32(m.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid validator address")
	}
	if m.PoolId == 0 {
		return errorsmod.Wrap(ErrInvalidDeallocation, "pool id cannot be zero")
	}
	if m.Shares.IsNil() || !m.Shares.IsPositive() {
		return errorsmod.Wrap(ErrInvalidDeallocation, "deallocation shares must be positive")
	}
	return validateMinimum(ErrInvalidDeallocation, m.MinAmount)
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgCollectPoolRewards) ValidateBasic() error {
	if _, err := sdk.ValAddressFromBech32(m.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid validator address")
	}
	if m.PoolId == 0 {
		return errorsmod.Wrap(ErrPoolNotFound, "pool id cannot be zero")
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgClaimVaultRewards) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(m.DelegatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid delegator address")
	}
	if _, err := sdk.ValAddressFromBech32(m.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid validator address")
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgDepositToVault) ValidateBasic() error {
	if err := validateDepositorAndValidator(m.DepositorAddress, m.ValidatorAddress); err != nil {
		return err
	}
	if err := m.Amount.Validate(); err != nil {
		return errorsmod.Wrap(ErrInvalidDeposit, err.Error())
	}
	if m.Amount.IsZero() {
		return errorsmod.Wrap(ErrInvalidDeposit, "deposit amount cannot be zero")
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgWithdrawFromVault) ValidateBasic() error {
	if err := validateDepositorAndValidator(m.DepositorAddress, m.ValidatorAddress); err != nil {
		return err
	}
	if m.BatchId == 0 {
		return errorsmod.Wrap(ErrInvalidWithdrawal, "batch id cannot be zero")
	}
	if !m.Shares.IsNil() && m.Shares.IsNegative() {
		return errorsmod.Wrap(ErrInvalidWithdrawal, "shares cannot be negative")
	}
	seen := make(map[uint64]bool, len(m.MinAmounts))
	for _, minimum := range m.MinAmounts {
		if minimum.PoolId == 0 || seen[minimum.PoolId] {
			return errorsmod.Wrapf(ErrInvalidWithdrawal, "minimum for pool %d is invalid or given twice", minimum.PoolId)
		}
		seen[minimum.PoolId] = true
		if minimum.MinAmount.IsNil() {
			return errorsmod.Wrapf(ErrInvalidWithdrawal, "minimum for pool %d has no amount", minimum.PoolId)
		}
		if err := validateMinimum(ErrInvalidWithdrawal, minimum.MinAmount); err != nil {
			return err
		}
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgClaimDepositRewards) ValidateBasic() error {
	if err := validateDepositorAndValidator(m.DepositorAddress, m.ValidatorAddress); err != nil {
		return err
	}
	if m.BatchId == 0 {
		return errorsmod.Wrap(ErrBatchNotFound, "batch id cannot be zero")
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgSetDelegationsClosed) ValidateBasic() error {
	if _, err := sdk.ValAddressFromBech32(m.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid validator address")
	}
	return nil
}

// validateMinimum checks an optional limit. Its size is bounded because the
// end blocker adds up the limits of queue entries it merges, where an overflow
// would hold up the whole queue.
func validateMinimum(invalid error, minimum math.Int) error {
	if minimum.IsNil() {
		return nil
	}
	if minimum.IsNegative() || minimum.BigInt().BitLen() > 128 {
		return errorsmod.Wrapf(invalid, "minimum %s must be between 0 and 2^128", minimum)
	}
	return nil
}

func validateDepositorAndValidator(depositor, validator string) error {
	if _, err := sdk.AccAddressFromBech32(depositor); err != nil {
		return errorsmod.Wrap(err, "invalid depositor address")
	}
	if _, err := sdk.ValAddressFromBech32(validator); err != nil {
		return errorsmod.Wrap(err, "invalid validator address")
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgRegisterPool) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(m.Authority); err != nil {
		return errorsmod.Wrap(err, "invalid authority address")
	}
	if _, err := sdk.AccAddressFromBech32(m.ContractAddress); err != nil {
		return errorsmod.Wrap(err, "invalid pool contract address")
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgSetPoolEnabled) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(m.Authority); err != nil {
		return errorsmod.Wrap(err, "invalid authority address")
	}
	if m.PoolId == 0 {
		return errorsmod.Wrap(ErrInvalidAllocation, "pool id cannot be zero")
	}
	return nil
}

// ValidateBasic does a sanity check on the provided data.
func (m *MsgUpdateParams) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(m.Authority); err != nil {
		return errorsmod.Wrap(err, "invalid authority address")
	}
	return m.Params.Validate()
}
