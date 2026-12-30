package keeper

import (
	"fmt"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/types"
)

// RegisterInvariants registers all module invariants.
func RegisterInvariants(ir sdk.InvariantRegistry, k Keeper) {
	ir.RegisterRoute(types.ModuleName, "module-account", ModuleAccountInvariant(k))
	ir.RegisterRoute(types.ModuleName, "pool-shares", PoolSharesInvariant(k))
	ir.RegisterRoute(types.ModuleName, "deposits", DepositsInvariant(k))
}

// ModuleAccountInvariant checks that the liquidityvault module account holds
// at least everything it owes in the bond denom: vault cash, pending
// withdrawals, rewards credited to delegators, depositors and operators, and
// collected fees not yet credited to a vault. (Stray sends could push
// the balance above the tracked sum; they are inert, so only a deficit
// breaks the invariant.)
func ModuleAccountInvariant(k Keeper) sdk.Invariant {
	return func(ctx sdk.Context) (string, bool) {
		tracked, rewards := math.ZeroInt(), math.LegacyZeroDec()
		k.IterateVaults(ctx, func(vault types.Vault) bool {
			tracked = tracked.Add(vault.Balance).Add(vault.OperatorRewards)
			if !vault.DepositedCash.IsNil() {
				tracked = tracked.Add(vault.DepositedCash)
			}
			rewards = rewards.Add(vault.OutstandingRewards)
			return false
		})
		for _, sum := range k.GetAllDepositorPools(ctx) {
			rewards = rewards.Add(sum.OutstandingRewards)
		}
		for _, batch := range k.GetAllBatches(ctx) {
			rewards = rewards.Add(batch.OutstandingRewards)
		}
		tracked = tracked.Add(rewards.Ceil().TruncateInt())
		k.IteratePools(ctx, func(pool types.RegisteredPool) bool {
			tracked = tracked.Add(pool.OutstandingRewards)
			return false
		})
		k.IteratePendingWithdrawals(ctx, func(withdrawal types.PendingWithdrawal) bool {
			tracked = tracked.Add(withdrawal.Amount)
			return false
		})

		bondDenom, err := k.stakingKeeper.BondDenom(ctx)
		if err != nil {
			return sdk.FormatInvariant(types.ModuleName, "module-account",
				fmt.Sprintf("failed to read bond denom: %s", err)), true
		}

		held := k.bankKeeper.GetBalance(ctx, moduleAccountAddress, bondDenom).Amount
		broken := held.LT(tracked)

		return sdk.FormatInvariant(
			types.ModuleName, "module-account",
			fmt.Sprintf("liquidityvault module account holds %s %s, needs at least %s to back what it owes", held, bondDenom, tracked),
		), broken
	}
}

// PoolSharesInvariant checks the share bookkeeping: each pool's total shares
// equals the sum of the operators' and batches' positions in it, and each
// (fund, pool) pending-share reservation equals the sum of that pair's queue
// entries. It never exceeds an operator's position; a batch's can shrink
// below it when depositors leave, which settlement allows for.
func PoolSharesInvariant(k Keeper) sdk.Invariant {
	return func(ctx sdk.Context) (string, bool) {
		positionTotals := make(map[uint64]math.Int)
		type pairKey struct {
			validator string
			batchID   uint64
			poolID    uint64
		}
		positionShares := make(map[pairKey]math.Int)
		k.IteratePositions(ctx, func(position types.PoolPosition) bool {
			total, ok := positionTotals[position.PoolId]
			if !ok {
				total = math.ZeroInt()
			}
			positionTotals[position.PoolId] = total.Add(position.Shares)
			positionShares[pairKey{position.ValidatorAddress, 0, position.PoolId}] = position.Shares
			return false
		})
		for _, position := range k.GetAllBatchPositions(ctx) {
			total, ok := positionTotals[position.PoolId]
			if !ok {
				total = math.ZeroInt()
			}
			positionTotals[position.PoolId] = total.Add(position.Shares)
		}

		for _, pool := range k.GetAllPools(ctx) {
			stored := k.GetPoolTotalShares(ctx, pool.PoolId)
			fromPositions, ok := positionTotals[pool.PoolId]
			if !ok {
				fromPositions = math.ZeroInt()
			}
			if !stored.Equal(fromPositions) {
				return sdk.FormatInvariant(types.ModuleName, "pool-shares",
					fmt.Sprintf("pool %d total shares %s != sum of positions %s", pool.PoolId, stored, fromPositions)), true
			}
		}

		queueSums := make(map[pairKey]math.Int)
		k.IteratePendingDeallocations(ctx, func(deallocation types.PendingDeallocation) bool {
			key := pairKey{deallocation.ValidatorAddress, deallocation.BatchId, deallocation.PoolId}
			sum, ok := queueSums[key]
			if !ok {
				sum = math.ZeroInt()
			}
			queueSums[key] = sum.Add(deallocation.Shares)
			return false
		})
		for key, sum := range queueSums {
			valAddr, err := sdk.ValAddressFromBech32(key.validator)
			if err != nil {
				return sdk.FormatInvariant(types.ModuleName, "pool-shares",
					fmt.Sprintf("queue entry has invalid validator %s", key.validator)), true
			}
			reserved := k.GetPendingShares(ctx, types.Fund{Validator: valAddr, BatchID: key.batchID}, key.poolID)
			if !reserved.Equal(sum) {
				return sdk.FormatInvariant(types.ModuleName, "pool-shares",
					fmt.Sprintf("pending-share reservation %s != queue sum %s for %s pool %d", reserved, sum, key.validator, key.poolID)), true
			}
			if key.batchID != 0 {
				continue
			}
			owned, ok := positionShares[key]
			if !ok || sum.GT(owned) {
				return sdk.FormatInvariant(types.ModuleName, "pool-shares",
					fmt.Sprintf("queued shares %s exceed position shares for %s pool %d", sum, key.validator, key.poolID)), true
			}
		}

		// The reverse direction: every reservation record must be backed by
		// queue entries, or it would permanently block the validator's
		// deallocations.
		var dangling string
		k.IteratePendingShareReservations(ctx, func(fund types.Fund, poolID uint64, pending math.Int) bool {
			if _, ok := queueSums[pairKey{fund.Validator.String(), fund.BatchID, poolID}]; !ok {
				dangling = fmt.Sprintf("reservation of %s shares for %s pool %d has no queue entries", pending, fund, poolID)
				return true
			}
			return false
		})
		if dangling != "" {
			return sdk.FormatInvariant(types.ModuleName, "pool-shares", dangling), true
		}

		return sdk.FormatInvariant(types.ModuleName, "pool-shares", "pool share bookkeeping is consistent"), false
	}
}

// DepositsInvariant checks depositors' money level by level: deposits add up
// to their batch's shares, batches' cash to their vault's deposited cash, and
// batch positions to their depositor pool. An uninvested batch holds exactly
// what was deposited.
func DepositsInvariant(k Keeper) sdk.Invariant {
	return func(ctx sdk.Context) (string, bool) {
		broken := func(format string, args ...any) (string, bool) {
			return sdk.FormatInvariant(types.ModuleName, "deposits", fmt.Sprintf(format, args...)), true
		}
		type sumKey struct {
			validator string
			id        uint64
		}
		sums := func() (map[sumKey]math.Int, func(sumKey, math.Int)) {
			totals := make(map[sumKey]math.Int)
			return totals, func(key sumKey, amount math.Int) {
				if total, ok := totals[key]; ok {
					amount = amount.Add(total)
				}
				totals[key] = amount
			}
		}

		deposited, addDeposit := sums()
		for _, deposit := range k.GetAllDeposits(ctx) {
			addDeposit(sumKey{deposit.ValidatorAddress, deposit.BatchId}, deposit.Shares)
		}
		cash, addCash := sums()
		for _, batch := range k.GetAllBatches(ctx) {
			key := sumKey{batch.ValidatorAddress, batch.BatchId}
			if total, ok := deposited[key]; !ok || !total.Equal(batch.Shares) {
				return broken("batch %d of %s has %s shares, its deposits add up to %s", batch.BatchId, batch.ValidatorAddress, batch.Shares, total)
			}
			delete(deposited, key)
			if err := batch.Validate(); err != nil {
				return broken("batch %d of %s: %s", batch.BatchId, batch.ValidatorAddress, err)
			}
			addCash(sumKey{validator: batch.ValidatorAddress}, batch.Cash)
		}
		if len(deposited) > 0 {
			return broken("%d batches with deposits are missing", len(deposited))
		}
		for _, vault := range k.GetAllVaults(ctx) {
			total, ok := cash[sumKey{validator: vault.ValidatorAddress}]
			if !ok {
				total = math.ZeroInt()
			}
			if !vault.DepositedCash.IsNil() && !total.Equal(vault.DepositedCash) {
				return broken("vault of %s tracks %s of deposited cash, its batches hold %s", vault.ValidatorAddress, vault.DepositedCash, total)
			}
		}

		positions, addPosition := sums()
		for _, position := range k.GetAllBatchPositions(ctx) {
			addPosition(sumKey{position.ValidatorAddress, position.PoolId}, position.Shares)
		}
		for _, sum := range k.GetAllDepositorPools(ctx) {
			key := sumKey{sum.ValidatorAddress, sum.PoolId}
			if total, ok := positions[key]; !ok || !total.Equal(sum.Shares) {
				return broken("depositor pool %d of %s has %s shares, its batches hold %s", sum.PoolId, sum.ValidatorAddress, sum.Shares, total)
			}
			delete(positions, key)
		}
		if len(positions) > 0 {
			return broken("%d depositor pools are missing", len(positions))
		}
		return sdk.FormatInvariant(types.ModuleName, "deposits", "deposits add up"), false
	}
}
