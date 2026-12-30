package keeper

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"bluechipChain/x/liquidityvault/types"
)

// Hooks serves three duties on the staking module's hook interface:
//
// Stake cap — enforcing here (rather than in an ante decorator) covers
// every delegation path, including messages nested inside authz MsgExec.
// The Before* hooks snapshot the validator's tokens; AfterDelegationModified
// compares against the snapshot and rejects the operation when it INCREASED
// the validator's tokens beyond the cap. Operations that decrease tokens
// (undelegations) are never blocked, even if the validator already sits above
// a newly lowered cap. If no snapshot exists (paths that skip the Before
// hooks, such as genesis import), the cap is not enforced.
//
// Closed delegations — the same check refuses any increase to a validator that
// has closed itself to regular delegations and has enough stake to do so. Its
// self-delegation stays possible.
//
// Reward settlement — every delegation change first settles the delegator's
// vault rewards at the shares they held until now (see rewards.go).
type Hooks struct {
	k Keeper
}

var _ stakingtypes.StakingHooks = Hooks{}

// StakingHooks returns the module's staking hooks.
func (k Keeper) StakingHooks() Hooks {
	return Hooks{k: k}
}

// BeforeDelegationCreated snapshots the validator's tokens before a new
// delegation is added, and pins the delegator's reward window to the
// current index (a new delegation must not collect rewards from before it
// existed).
func (h Hooks) BeforeDelegationCreated(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) error {
	if _, err := h.k.settleDelegatorReward(ctx, delAddr, valAddr); err != nil {
		return err
	}
	return h.k.snapshotValidatorTokens(ctx, valAddr)
}

// BeforeDelegationSharesModified snapshots the validator's tokens before an
// existing delegation changes, and settles the delegator's vault rewards at
// the pre-change stake.
func (h Hooks) BeforeDelegationSharesModified(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) error {
	if _, err := h.k.settleDelegatorReward(ctx, delAddr, valAddr); err != nil {
		return err
	}
	return h.k.snapshotValidatorTokens(ctx, valAddr)
}

// AfterDelegationModified enforces the stake cap and closed delegations
// against the snapshot taken by the Before* hooks.
func (h Hooks) AfterDelegationModified(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) error {
	return h.k.enforceDelegationLimits(ctx, delAddr, valAddr)
}

func (h Hooks) AfterValidatorCreated(context.Context, sdk.ValAddress) error   { return nil }
func (h Hooks) BeforeValidatorModified(context.Context, sdk.ValAddress) error { return nil }
func (h Hooks) AfterValidatorRemoved(context.Context, sdk.ConsAddress, sdk.ValAddress) error {
	return nil
}
func (h Hooks) AfterValidatorBonded(context.Context, sdk.ConsAddress, sdk.ValAddress) error {
	return nil
}
func (h Hooks) AfterValidatorBeginUnbonding(context.Context, sdk.ConsAddress, sdk.ValAddress) error {
	return nil
}

// BeforeDelegationRemoved settles the delegator's vault rewards at the
// still-existing stake before the delegation is deleted; the accrued amount
// stays claimable afterwards.
func (h Hooks) BeforeDelegationRemoved(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) error {
	_, err := h.k.settleDelegatorReward(ctx, delAddr, valAddr)
	return err
}

func (h Hooks) BeforeValidatorSlashed(context.Context, sdk.ValAddress, math.LegacyDec) error {
	return nil
}
func (h Hooks) AfterUnbondingInitiated(context.Context, uint64) error { return nil }

// snapshotValidatorTokens records the validator's current tokens so the
// following AfterDelegationModified can tell whether the operation increased
// them. A validator that does not exist yet (MsgCreateValidator) snapshots as
// zero.
func (k Keeper) snapshotValidatorTokens(ctx context.Context, valAddr sdk.ValAddress) error {
	tokens := math.ZeroInt()
	if validator, err := k.stakingKeeper.GetValidator(ctx, valAddr); err == nil {
		tokens = validator.GetTokens()
	}

	bz, err := tokens.Marshal()
	if err != nil {
		return err
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	store.Set(types.TokensSnapshotKey(valAddr), bz)
	return nil
}

// enforceDelegationLimits fails the surrounding delegation operation when it
// raised the validator's tokens above the stake cap, or at all while the
// validator is closed to regular delegations. The snapshot is consumed either
// way; without one nothing is enforced (see Hooks).
func (k Keeper) enforceDelegationLimits(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) error {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	key := types.TokensSnapshotKey(valAddr)
	bz := store.Get(key)
	if bz == nil {
		return nil
	}
	store.Delete(key)

	params := k.GetParams(ctx)
	stakeCap := params.StakeCap
	if stakeCap.IsNil() || !stakeCap.IsPositive() {
		return nil
	}

	validator, err := k.stakingKeeper.GetValidator(ctx, valAddr)
	if err != nil {
		return nil
	}
	tokens := validator.GetTokens()

	var previousTokens math.Int
	if err := previousTokens.Unmarshal(bz); err != nil {
		return err
	}

	if !tokens.GT(previousTokens) {
		return nil
	}
	if vault, found := k.GetVault(ctx, valAddr); found && vault.DelegationsClosed &&
		!delAddr.Equals(sdk.AccAddress(valAddr)) && params.MayCloseDelegations(previousTokens) {
		return errorsmod.Wrapf(types.ErrDelegationsClosed, "validator %s only accepts deposits into its liquidity vault", valAddr)
	}
	if tokens.GT(stakeCap) {
		return errorsmod.Wrapf(types.ErrStakeCapExceeded,
			"validator %s tokens %s would exceed stake cap %s; capital above the cap can be deposited into the validator's liquidity vault instead",
			valAddr, tokens, stakeCap)
	}

	return nil
}
