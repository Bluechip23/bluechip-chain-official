package types

import (
	"fmt"
	"time"

	"cosmossdk.io/math"
)

// Default parameter values
var (
	// DefaultStakeCap disables the stake cap until governance sets one.
	DefaultStakeCap = math.ZeroInt()

	// DefaultWithdrawalGracePeriod matches the LPV outline's repayment epoch
	// length of 3 days.
	DefaultWithdrawalGracePeriod = 72 * time.Hour

	// DefaultDeallocationGracePeriod is the universal "Liquidity Providing
	// Change" waiting period before liquidity leaves a pool.
	DefaultDeallocationGracePeriod = 72 * time.Hour

	// DefaultValuePostInterval is the average time between vault value
	// posts: six posts per five-day complex-check window, per the LPV
	// design document.
	DefaultValuePostInterval = 20 * time.Hour

	// DefaultDelegationCloseRatio is the part of the stake cap a validator
	// needs before it may refuse regular delegations.
	DefaultDelegationCloseRatio = math.LegacyNewDecWithPrec(5, 1) // 0.5

	// DefaultMinVaultDeposit is one whole token at six decimals. Every exit
	// adds queue entries that the end blocker has to settle, so deposits must
	// not be free to split into dust.
	DefaultMinVaultDeposit = math.NewInt(1_000_000)
)

// MaxValuePostInterval keeps post-window arithmetic far from overflow.
const MaxValuePostInterval = 365 * 24 * time.Hour

// NewParams creates a new Params instance
func NewParams(stakeCap math.Int, withdrawalGracePeriod, deallocationGracePeriod, valuePostInterval time.Duration, delegationCloseRatio math.LegacyDec, minVaultDeposit math.Int) Params {
	return Params{
		StakeCap:                stakeCap,
		WithdrawalGracePeriod:   withdrawalGracePeriod,
		DeallocationGracePeriod: deallocationGracePeriod,
		ValuePostInterval:       valuePostInterval,
		DelegationCloseRatio:    delegationCloseRatio,
		MinVaultDeposit:         minVaultDeposit,
	}
}

// DefaultParams returns a default set of parameters
func DefaultParams() Params {
	return NewParams(DefaultStakeCap, DefaultWithdrawalGracePeriod, DefaultDeallocationGracePeriod, DefaultValuePostInterval,
		DefaultDelegationCloseRatio, DefaultMinVaultDeposit)
}

// Validate validates the set of params
func (p Params) Validate() error {
	if p.StakeCap.IsNil() {
		return fmt.Errorf("stake cap cannot be nil")
	}
	if p.StakeCap.IsNegative() {
		return fmt.Errorf("stake cap cannot be negative: %s", p.StakeCap)
	}
	if p.WithdrawalGracePeriod < 0 {
		return fmt.Errorf("withdrawal grace period cannot be negative: %s", p.WithdrawalGracePeriod)
	}
	if p.DeallocationGracePeriod < 0 {
		return fmt.Errorf("deallocation grace period cannot be negative: %s", p.DeallocationGracePeriod)
	}
	if p.ValuePostInterval <= 0 {
		return fmt.Errorf("value post interval must be positive: %s", p.ValuePostInterval)
	}
	if p.ValuePostInterval > MaxValuePostInterval {
		return fmt.Errorf("value post interval %s exceeds the maximum of %s", p.ValuePostInterval, MaxValuePostInterval)
	}
	if p.DelegationCloseRatio.IsNil() || !p.DelegationCloseRatio.IsPositive() || p.DelegationCloseRatio.GT(math.LegacyOneDec()) {
		return fmt.Errorf("delegation close ratio must be above 0 and at most 1: %s", p.DelegationCloseRatio)
	}
	if p.MinVaultDeposit.IsNil() || !p.MinVaultDeposit.IsPositive() {
		return fmt.Errorf("minimum vault deposit must be positive: %s", p.MinVaultDeposit)
	}
	return nil
}

// MayCloseDelegations reports whether a validator with this much stake may
// refuse regular delegations. Those secure the chain and vault money does not,
// so a validator has to attract a fair part of the stake cap first.
func (p Params) MayCloseDelegations(tokens math.Int) bool {
	return p.StakeCap.IsPositive() && math.LegacyNewDecFromInt(tokens).GTE(p.DelegationCloseRatio.MulInt(p.StakeCap))
}
