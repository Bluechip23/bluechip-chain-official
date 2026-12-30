package keeper

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/types"
)

// This file lets pool operations treat the operator's own money and batches
// of deposits alike: each is a fund with cash and pool shares.

// maxPoolsPerBatch bounds the work of leaving a batch, which moves one
// position per pool. Without it a validator could spread a batch so widely
// that no withdrawal fits in a block.
const maxPoolsPerBatch = 10

// investableCash returns the cash a validator may invest from a fund.
func (k Keeper) investableCash(ctx context.Context, fund types.Fund) (math.Int, error) {
	vault, found := k.GetVault(ctx, fund.Validator)
	if !found {
		return math.Int{}, errorsmod.Wrap(types.ErrVaultNotFound, fund.Validator.String())
	}
	if fund.IsOperator() {
		return vault.Balance, nil
	}
	batch, err := k.managedBatch(ctx, fund)
	return batch.Cash, err
}

// managedBatch returns a batch the validator has a say over, which excludes
// batches that belong to a departing depositor.
func (k Keeper) managedBatch(ctx context.Context, fund types.Fund) (types.VaultBatch, error) {
	batch, found := k.GetBatch(ctx, fund)
	if !found {
		return types.VaultBatch{}, errorsmod.Wrap(types.ErrBatchNotFound, fund.String())
	}
	if batch.ExitOwner != "" {
		return types.VaultBatch{}, errorsmod.Wrapf(types.ErrBatchNotFound, "%s is being paid out to a departing depositor", fund)
	}
	return batch, nil
}

// changeFundCash adds delta, which may be negative, to a fund's cash.
func (k Keeper) changeFundCash(ctx context.Context, fund types.Fund, delta math.Int) error {
	vault, found := k.GetVault(ctx, fund.Validator)
	if !found {
		return errorsmod.Wrap(types.ErrVaultNotFound, fund.Validator.String())
	}
	if fund.IsOperator() {
		vault.Balance = vault.Balance.Add(delta)
	} else {
		batch, err := k.managedBatch(ctx, fund)
		if err != nil {
			return err
		}
		batch.Cash = batch.Cash.Add(delta)
		vault.DepositedCash = vault.DepositedCash.Add(delta)
		if batch.Cash.IsNegative() || vault.DepositedCash.IsNegative() {
			return errorsmod.Wrap(types.ErrInsufficientVaultBalance, fund.String())
		}
		if err := k.SetBatch(ctx, batch); err != nil {
			return err
		}
	}
	if vault.Balance.IsNegative() {
		return errorsmod.Wrap(types.ErrInsufficientVaultBalance, fund.String())
	}
	return k.SetVault(ctx, vault)
}

// fundShares returns the shares a fund holds in a pool.
func (k Keeper) fundShares(ctx context.Context, fund types.Fund, poolID uint64) math.Int {
	if fund.IsOperator() {
		if position, found := k.GetPosition(ctx, fund.Validator, poolID); found {
			return position.Shares
		}
	} else if position, found := k.GetBatchPosition(ctx, fund, poolID); found {
		return position.Shares
	}
	return math.ZeroInt()
}

// settleFundRewards credits a fund's part of already collected fees, which has
// to happen before its shares in the pool change.
func (k Keeper) settleFundRewards(ctx context.Context, fund types.Fund, poolID uint64) error {
	if fund.IsOperator() {
		return k.settlePositionRewards(ctx, fund.Validator, poolID)
	}
	if err := k.settleDepositorPool(ctx, fund.Validator, poolID); err != nil {
		return err
	}
	return k.settleBatchPosition(ctx, fund, poolID)
}

// changeFundShares adds delta, which may be negative, to a fund's shares in a
// pool and to every sum that includes them. The fund must be settled.
func (k Keeper) changeFundShares(ctx context.Context, fund types.Fund, poolID uint64, delta math.Int) error {
	pool, found := k.GetPool(ctx, poolID)
	if !found {
		return errorsmod.Wrapf(types.ErrPoolNotFound, "pool %d", poolID)
	}
	shares := k.fundShares(ctx, fund, poolID).Add(delta)
	total := k.GetPoolTotalShares(ctx, poolID).Add(delta)
	if shares.IsNegative() || total.IsNegative() {
		return errorsmod.Wrapf(types.ErrInsufficientShares, "%s in pool %d", fund, poolID)
	}

	if fund.IsOperator() {
		if err := k.setPosition(ctx, types.PoolPosition{
			ValidatorAddress: fund.Validator.String(),
			PoolId:           poolID,
			Shares:           shares,
			RewardIndex:      pool.RewardIndex,
		}); err != nil {
			return err
		}
	} else {
		sum, found := k.GetDepositorPool(ctx, fund.Validator, poolID)
		if !found {
			sum = types.DepositorPool{
				ValidatorAddress:   fund.Validator.String(),
				PoolId:             poolID,
				Shares:             math.ZeroInt(),
				PoolRewardIndex:    pool.RewardIndex,
				RewardIndex:        math.LegacyZeroDec(),
				OutstandingRewards: math.LegacyZeroDec(),
			}
		}
		sum.Shares = sum.Shares.Add(delta)
		if err := k.SetDepositorPool(ctx, sum); err != nil {
			return err
		}
		if err := k.setBatchPosition(ctx, types.BatchPosition{
			ValidatorAddress: fund.Validator.String(),
			BatchId:          fund.BatchID,
			PoolId:           poolID,
			Shares:           shares,
			RewardIndex:      sum.RewardIndex,
		}); err != nil {
			return err
		}
	}
	return k.setPoolTotalShares(ctx, poolID, total)
}

// poolShares is the number of shares held in one pool.
type poolShares struct {
	PoolID uint64
	Shares math.Int
}

// validatorPoolShares returns everything a validator's vault holds in pools,
// the operator's and the depositors' shares added up, one entry per pool.
func (k Keeper) validatorPoolShares(ctx context.Context, valAddr sdk.ValAddress) []poolShares {
	var held []poolShares
	index := make(map[uint64]int)
	add := func(poolID uint64, shares math.Int) {
		if i, ok := index[poolID]; ok {
			held[i].Shares = held[i].Shares.Add(shares)
			return
		}
		index[poolID] = len(held)
		held = append(held, poolShares{poolID, shares})
	}
	for _, position := range k.GetValidatorPositions(ctx, valAddr) {
		add(position.PoolId, position.Shares)
	}
	for _, sum := range k.GetValidatorDepositorPools(ctx, valAddr) {
		add(sum.PoolId, sum.Shares)
	}
	return held
}
