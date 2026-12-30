package keeper

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/types"
)

// Reward accounting.
//
// Fees flow through two cumulative indexes, so no step ever loops over
// validators or delegators:
//
//	pool contract -> pool index (per internal share) -> vault
//	vault         -> vault index (per delegation share) -> delegator
//
// Each index is settled for a holder before that holder's shares change:
// positions in AllocateToPool and settleDeallocation, delegations in the
// staking hooks. The vault index is per delegation share rather than per
// token because shares only change through those hooks, whereas slashing and
// undelegation rounding move the token value of a share between hooks.
//
// Fees on depositors' money leave the pool index through their own pair of
// indexes instead (see vault_deposits.go):
//
//	pool index -> depositor pool index (per share) -> batch index -> deposit
//
// Every division truncates, so credits never exceed what was collected.

// GetDelegatorReward returns a delegator's reward record for a validator.
func (k Keeper) GetDelegatorReward(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) (types.DelegatorReward, bool) {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	bz := store.Get(types.DelegatorRewardKey(delAddr, valAddr))
	if bz == nil {
		return types.DelegatorReward{
			DelegatorAddress: delAddr.String(),
			ValidatorAddress: valAddr.String(),
			Index:            math.LegacyZeroDec(),
			Accrued:          math.LegacyZeroDec(),
		}, false
	}

	var reward types.DelegatorReward
	k.cdc.MustUnmarshal(bz, &reward)
	return reward, true
}

// SetDelegatorReward stores a delegator's reward record. Records are never
// deleted: a missing record defaults to index zero, which is only correct
// for delegations that predate the vault's first collection — deleting a
// record with a non-zero index would let the delegator re-accrue from zero.
func (k Keeper) SetDelegatorReward(ctx context.Context, reward types.DelegatorReward) error {
	delAddr, err := sdk.AccAddressFromBech32(reward.DelegatorAddress)
	if err != nil {
		return err
	}
	valAddr, err := sdk.ValAddressFromBech32(reward.ValidatorAddress)
	if err != nil {
		return err
	}

	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	bz, err := k.cdc.Marshal(&reward)
	if err != nil {
		return err
	}
	store.Set(types.DelegatorRewardKey(delAddr, valAddr), bz)
	return nil
}

// GetAllDelegatorRewards returns every delegator reward record.
func (k Keeper) GetAllDelegatorRewards(ctx context.Context) []types.DelegatorReward {
	store := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx))
	iterator := storetypes.KVStorePrefixIterator(store, types.DelegatorRewardKeyPrefix)
	defer iterator.Close()

	var rewards []types.DelegatorReward
	for ; iterator.Valid(); iterator.Next() {
		var reward types.DelegatorReward
		k.cdc.MustUnmarshal(iterator.Value(), &reward)
		rewards = append(rewards, reward)
	}
	return rewards
}

// delegationShares returns a delegation's shares, zero if there is none.
func (k Keeper) delegationShares(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) math.LegacyDec {
	delegation, err := k.stakingKeeper.GetDelegation(ctx, delAddr, valAddr)
	if err != nil {
		return math.LegacyZeroDec()
	}
	return delegation.Shares
}

// collectPoolFees pulls the module position's accrued fees out of a pool
// contract and credits them to the pool's index. It returns the amount
// collected.
func (k Keeper) collectPoolFees(ctx sdk.Context, poolID uint64) (math.Int, error) {
	pool, found := k.GetPool(ctx, poolID)
	if !found {
		return math.Int{}, errorsmod.Wrapf(types.ErrPoolNotFound, "pool %d", poolID)
	}
	totalShares := k.GetPoolTotalShares(ctx, poolID)
	if !totalShares.IsPositive() {
		return math.ZeroInt(), nil
	}

	collected, err := k.executePool(ctx, pool, types.CollectRewardsMsg{}, nil)
	if err != nil {
		return math.Int{}, errorsmod.Wrapf(types.ErrPoolValueUnavailable, "pool %d rejected the reward collection: %v", poolID, err)
	}
	if collected.IsNegative() {
		return math.Int{}, errorsmod.Wrapf(types.ErrPoolValueUnavailable, "pool %d reward collection reduced the module balance", poolID)
	}
	if collected.IsZero() {
		return collected, nil
	}

	pool.RewardIndex = pool.RewardIndex.Add(math.LegacyNewDecFromInt(collected).QuoInt(totalShares))
	pool.OutstandingRewards = pool.OutstandingRewards.Add(collected)
	if err := k.SetPool(ctx, pool); err != nil {
		return math.Int{}, err
	}

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeRewardsCollected,
			sdk.NewAttribute(types.AttributeKeyPoolID, fmtPoolID(poolID)),
			sdk.NewAttribute(types.AttributeKeyAmount, collected.String()),
		),
	)
	return collected, nil
}

// settlePositionRewards credits a position's share of already collected fees
// to its vault. A missing position settles nothing.
func (k Keeper) settlePositionRewards(ctx context.Context, valAddr sdk.ValAddress, poolID uint64) error {
	position, found := k.GetPosition(ctx, valAddr, poolID)
	if !found {
		return nil
	}
	pool, found := k.GetPool(ctx, poolID)
	if !found {
		return errorsmod.Wrapf(types.ErrPoolNotFound, "pool %d", poolID)
	}
	if !pool.RewardIndex.GT(position.RewardIndex) {
		return nil
	}

	earned := pool.RewardIndex.Sub(position.RewardIndex).MulInt(position.Shares).TruncateInt()
	position.RewardIndex = pool.RewardIndex
	if err := k.setPosition(ctx, position); err != nil {
		return err
	}
	if earned.IsZero() {
		return nil
	}
	pool.OutstandingRewards = pool.OutstandingRewards.Sub(earned)
	if err := k.SetPool(ctx, pool); err != nil {
		return err
	}
	return k.creditVaultReward(ctx, valAddr, earned)
}

// settleValidatorRewards settles all of the operator's own positions.
func (k Keeper) settleValidatorRewards(ctx context.Context, valAddr sdk.ValAddress) error {
	for _, position := range k.GetValidatorPositions(ctx, valAddr) {
		if err := k.settlePositionRewards(ctx, valAddr, position.PoolId); err != nil {
			return err
		}
	}
	return nil
}

// settleDepositorPools settles the sums of a validator's batch positions.
func (k Keeper) settleDepositorPools(ctx context.Context, valAddr sdk.ValAddress) error {
	for _, sum := range k.GetValidatorDepositorPools(ctx, valAddr) {
		if err := k.settleDepositorPool(ctx, valAddr, sum.PoolId); err != nil {
			return err
		}
	}
	return nil
}

// creditVaultReward splits a vault's reward by its delegator reward share:
// the delegators' part raises the vault's index, the rest is owed to the
// operator. The operator is owed everything when the delegators' part could
// not be distributed: nobody has delegated, or it is too small to move the
// index. No coins move here, because the staking hooks call it and a failed
// payout must never block an undelegation.
func (k Keeper) creditVaultReward(ctx context.Context, valAddr sdk.ValAddress, amount math.Int) error {
	vault, found := k.GetVault(ctx, valAddr)
	if !found {
		return errorsmod.Wrap(types.ErrVaultNotFound, valAddr.String())
	}

	delegatorCut := math.ZeroInt()
	if validator, err := k.stakingKeeper.GetValidator(ctx, valAddr); err == nil && validator.DelegatorShares.IsPositive() {
		cut := vault.DelegatorRewardShare.MulInt(amount).TruncateInt()
		if increment := math.LegacyNewDecFromInt(cut).QuoTruncate(validator.DelegatorShares); increment.IsPositive() {
			delegatorCut = cut
			vault.RewardIndex = vault.RewardIndex.Add(increment)
			vault.OutstandingRewards = vault.OutstandingRewards.Add(math.LegacyNewDecFromInt(cut))
		}
	}
	vault.OperatorRewards = vault.OperatorRewards.Add(amount.Sub(delegatorCut))
	if err := k.SetVault(ctx, vault); err != nil {
		return err
	}

	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeRewardsDistributed,
			sdk.NewAttribute(types.AttributeKeyValidator, vault.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyAmount, amount.String()),
			sdk.NewAttribute(types.AttributeKeyDelegatorCut, delegatorCut.String()),
		),
	)
	return nil
}

// payOperatorRewards pays the vault's credited operator rewards to the
// operator account.
func (k Keeper) payOperatorRewards(ctx context.Context, valAddr sdk.ValAddress) error {
	vault, found := k.GetVault(ctx, valAddr)
	if !found || !vault.OperatorRewards.IsPositive() {
		return nil
	}
	owed := vault.OperatorRewards
	vault.OperatorRewards = math.ZeroInt()
	if err := k.SetVault(ctx, vault); err != nil {
		return err
	}
	return k.payFromModule(ctx, sdk.AccAddress(valAddr), owed)
}

// CollectPoolRewards collects a pool's fees for all its validators, settles
// the caller's own positions and pays the caller's operator rewards. The
// other validators are credited when they next settle. Returns the total
// collected.
func (k Keeper) CollectPoolRewards(ctx context.Context, valAddr sdk.ValAddress, poolID uint64) (math.Int, error) {
	_, hasOwn := k.GetPosition(ctx, valAddr, poolID)
	_, hasDeposits := k.GetDepositorPool(ctx, valAddr, poolID)
	if !hasOwn && !hasDeposits {
		return math.Int{}, errorsmod.Wrapf(types.ErrInsufficientShares, "validator %s has no position in pool %d", valAddr, poolID)
	}
	collected, err := k.collectPoolFees(sdk.UnwrapSDKContext(ctx), poolID)
	if err != nil {
		return math.Int{}, err
	}
	if err := k.settleValidatorRewards(ctx, valAddr); err != nil {
		return math.Int{}, err
	}
	if err := k.settleDepositorPools(ctx, valAddr); err != nil {
		return math.Int{}, err
	}
	return collected, k.payOperatorRewards(ctx, valAddr)
}

// settleDelegatorReward brings a delegator's accrual up to date at their
// current shares. The staking hooks call it before every change to a
// delegation, claims before paying.
func (k Keeper) settleDelegatorReward(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) (types.DelegatorReward, error) {
	// Fees the vault has earned but not yet credited belong to the
	// delegations as they stand now.
	if err := k.settleValidatorRewards(ctx, valAddr); err != nil {
		return types.DelegatorReward{}, err
	}

	reward, _ := k.GetDelegatorReward(ctx, delAddr, valAddr)
	vault, found := k.GetVault(ctx, valAddr)
	if !found || !vault.RewardIndex.GT(reward.Index) {
		return reward, nil
	}

	shares := k.delegationShares(ctx, delAddr, valAddr)
	reward.Accrued = reward.Accrued.Add(vault.RewardIndex.Sub(reward.Index).MulTruncate(shares))
	reward.Index = vault.RewardIndex
	return reward, k.SetDelegatorReward(ctx, reward)
}

// ClaimVaultRewards settles and pays out a delegator's accrued vault
// rewards for one validator, returning the paid coin. The fractional
// remainder stays recorded for future claims.
func (k Keeper) ClaimVaultRewards(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) (sdk.Coin, error) {
	bondDenom, err := k.stakingKeeper.BondDenom(ctx)
	if err != nil {
		return sdk.Coin{}, err
	}
	reward, err := k.settleDelegatorReward(ctx, delAddr, valAddr)
	if err != nil {
		return sdk.Coin{}, err
	}
	payout := sdk.NewCoin(bondDenom, reward.Accrued.TruncateInt())
	if payout.IsZero() {
		return payout, nil
	}

	// All vaults share one account, so paying more than this vault owes
	// would spend other validators' deposits.
	paid := math.LegacyNewDecFromInt(payout.Amount)
	vault, found := k.GetVault(ctx, valAddr)
	if !found || vault.OutstandingRewards.LT(paid) {
		return sdk.Coin{}, errorsmod.Wrapf(types.ErrInsufficientVaultBalance, "claim of %s exceeds the vault's outstanding rewards", payout)
	}
	vault.OutstandingRewards = vault.OutstandingRewards.Sub(paid)
	if err := k.SetVault(ctx, vault); err != nil {
		return sdk.Coin{}, err
	}
	reward.Accrued = reward.Accrued.Sub(paid)
	if err := k.SetDelegatorReward(ctx, reward); err != nil {
		return sdk.Coin{}, err
	}
	if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.ModuleName, delAddr, sdk.NewCoins(payout)); err != nil {
		return sdk.Coin{}, err
	}

	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeRewardsClaimed,
			sdk.NewAttribute(types.AttributeKeyValidator, valAddr.String()),
			sdk.NewAttribute(types.AttributeKeyDelegator, delAddr.String()),
			sdk.NewAttribute(types.AttributeKeyAmount, payout.Amount.String()),
		),
	)
	return payout, nil
}

// ClaimableReward returns what a claim would pay right now, by settling on a
// state branch that is thrown away.
func (k Keeper) ClaimableReward(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) (math.Int, error) {
	cacheCtx, _ := sdk.UnwrapSDKContext(ctx).CacheContext()
	reward, err := k.settleDelegatorReward(cacheCtx, delAddr, valAddr)
	if err != nil {
		return math.Int{}, err
	}
	return reward.Accrued.TruncateInt(), nil
}
