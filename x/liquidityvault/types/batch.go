package types

import (
	"encoding/binary"
	"fmt"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
)

// Fund names whose money in a validator's vault an operation acts on: the
// operator's own when BatchID is zero, otherwise a batch of deposits.
type Fund struct {
	Validator sdk.ValAddress
	BatchID   uint64
}

// OperatorFund is the operator's own money in its vault.
func OperatorFund(valAddr sdk.ValAddress) Fund { return Fund{Validator: valAddr} }

// IsOperator reports whether the fund is the operator's own money.
func (f Fund) IsOperator() bool { return f.BatchID == 0 }

func (f Fund) String() string {
	if f.IsOperator() {
		return fmt.Sprintf("operator funds of %s", f.Validator)
	}
	return fmt.Sprintf("batch %d of %s", f.BatchID, f.Validator)
}

// key is the length-prefixed validator address followed by the batch id.
func (f Fund) key() []byte {
	return binary.BigEndian.AppendUint64(address.MustLengthPrefix(f.Validator.Bytes()), f.BatchID)
}

// Fund returns the fund a queued deallocation belongs to.
func (d PendingDeallocation) Fund() (Fund, error) {
	valAddr, err := sdk.ValAddressFromBech32(d.ValidatorAddress)
	return Fund{Validator: valAddr, BatchID: d.BatchId}, err
}

// Fund returns the batch as a fund.
func (b VaultBatch) Fund() (Fund, error) {
	valAddr, err := sdk.ValAddressFromBech32(b.ValidatorAddress)
	return Fund{Validator: valAddr, BatchID: b.BatchId}, err
}

// NewVaultBatch creates an empty batch that is open for deposits.
func NewVaultBatch(fund Fund) VaultBatch {
	return VaultBatch{
		ValidatorAddress:   fund.Validator.String(),
		BatchId:            fund.BatchID,
		Cash:               math.ZeroInt(),
		Shares:             math.ZeroInt(),
		RewardIndex:        math.LegacyZeroDec(),
		OutstandingRewards: math.LegacyZeroDec(),
	}
}

// Validate performs basic batch field validation.
func (b VaultBatch) Validate() error {
	if _, err := sdk.ValAddressFromBech32(b.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid batch validator address")
	}
	if b.BatchId == 0 {
		return fmt.Errorf("batch id cannot be zero")
	}
	if b.Cash.IsNil() || b.Cash.IsNegative() {
		return fmt.Errorf("batch cash must be non-negative: %s", b.Cash)
	}
	if b.Shares.IsNil() || !b.Shares.IsPositive() {
		return fmt.Errorf("batch shares must be positive: %s", b.Shares)
	}
	if !b.Invested && !b.Cash.Equal(b.Shares) {
		return fmt.Errorf("batch %d has not been invested, so its cash %s must equal its shares %s", b.BatchId, b.Cash, b.Shares)
	}
	if b.ExitOwner != "" {
		if _, err := sdk.AccAddressFromBech32(b.ExitOwner); err != nil {
			return errorsmod.Wrap(err, "invalid batch exit owner")
		}
		if !b.Invested || !b.Cash.IsZero() {
			return fmt.Errorf("exit batch %d must be invested and hold no cash", b.BatchId)
		}
	}
	return validateDecs("batch", b.RewardIndex, b.OutstandingRewards)
}

// Validate performs basic batch position field validation.
func (p BatchPosition) Validate() error {
	if _, err := sdk.ValAddressFromBech32(p.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid batch position validator address")
	}
	if p.BatchId == 0 || p.PoolId == 0 {
		return fmt.Errorf("batch position needs a batch id and a pool id")
	}
	if p.Shares.IsNil() || !p.Shares.IsPositive() {
		return fmt.Errorf("batch position shares must be positive: %s", p.Shares)
	}
	return validateDecs("batch position", p.RewardIndex)
}

// Validate performs basic depositor pool field validation.
func (p DepositorPool) Validate() error {
	if _, err := sdk.ValAddressFromBech32(p.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid depositor pool validator address")
	}
	if p.PoolId == 0 {
		return fmt.Errorf("depositor pool needs a pool id")
	}
	if p.Shares.IsNil() || !p.Shares.IsPositive() {
		return fmt.Errorf("depositor pool shares must be positive: %s", p.Shares)
	}
	return validateDecs("depositor pool", p.PoolRewardIndex, p.RewardIndex, p.OutstandingRewards)
}

// Validate performs basic deposit field validation.
func (d VaultDeposit) Validate() error {
	if _, err := sdk.AccAddressFromBech32(d.DepositorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid depositor address")
	}
	if _, err := sdk.ValAddressFromBech32(d.ValidatorAddress); err != nil {
		return errorsmod.Wrap(err, "invalid deposit validator address")
	}
	if d.BatchId == 0 {
		return fmt.Errorf("deposit needs a batch id")
	}
	if d.Shares.IsNil() || !d.Shares.IsPositive() {
		return fmt.Errorf("deposit shares must be positive: %s", d.Shares)
	}
	return validateDecs("deposit", d.RewardIndex, d.Accrued)
}

func validateDecs(record string, values ...math.LegacyDec) error {
	for _, value := range values {
		if value.IsNil() || value.IsNegative() {
			return fmt.Errorf("%s reward amounts must be non-negative: %s", record, value)
		}
	}
	return nil
}
