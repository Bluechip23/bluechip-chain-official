package types

import (
	"fmt"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// DefaultGenesis returns the default genesis state
func DefaultGenesis() *GenesisState {
	return &GenesisState{
		Params: DefaultParams(),
	}
}

// Validate performs basic genesis state validation returning an error upon any
// failure.
func (gs GenesisState) Validate() error {
	if err := gs.Params.Validate(); err != nil {
		return err
	}

	seen := make(map[string]bool, len(gs.Vaults))
	vaultIndexes := make(map[string]math.LegacyDec, len(gs.Vaults))
	for _, vault := range gs.Vaults {
		if err := vault.Validate(); err != nil {
			return err
		}
		if seen[vault.ValidatorAddress] {
			return fmt.Errorf("duplicate vault for validator %s", vault.ValidatorAddress)
		}
		seen[vault.ValidatorAddress] = true
		vaultIndexes[vault.ValidatorAddress] = vault.RewardIndex
	}

	for _, withdrawal := range gs.PendingWithdrawals {
		if err := withdrawal.Validate(); err != nil {
			return err
		}
	}

	poolIDs := make(map[uint64]bool, len(gs.Pools))
	poolIndexes := make(map[uint64]math.LegacyDec, len(gs.Pools))
	poolContracts := make(map[string]bool, len(gs.Pools))
	maxPoolID := uint64(0)
	for _, pool := range gs.Pools {
		if err := pool.Validate(); err != nil {
			return err
		}
		if poolIDs[pool.PoolId] {
			return fmt.Errorf("duplicate pool id %d", pool.PoolId)
		}
		if poolContracts[pool.ContractAddress] {
			return fmt.Errorf("duplicate pool contract %s", pool.ContractAddress)
		}
		poolIDs[pool.PoolId] = true
		poolIndexes[pool.PoolId] = pool.RewardIndex
		poolContracts[pool.ContractAddress] = true
		if pool.PoolId > maxPoolID {
			maxPoolID = pool.PoolId
		}
	}
	if len(gs.Pools) > 0 && gs.NextPoolId <= maxPoolID {
		return fmt.Errorf("next pool id %d must exceed the highest registered pool id %d", gs.NextPoolId, maxPoolID)
	}

	type positionKey struct {
		validator string
		poolID    uint64
	}
	positionShares := make(map[positionKey]math.Int, len(gs.Positions))
	for _, position := range gs.Positions {
		if err := position.Validate(); err != nil {
			return err
		}
		if !poolIDs[position.PoolId] {
			return fmt.Errorf("position references unregistered pool %d", position.PoolId)
		}
		if !seen[position.ValidatorAddress] {
			return fmt.Errorf("position for validator %s has no vault", position.ValidatorAddress)
		}
		if position.RewardIndex.GT(poolIndexes[position.PoolId]) {
			return fmt.Errorf("position reward index for validator %s exceeds pool %d's", position.ValidatorAddress, position.PoolId)
		}
		key := positionKey{position.ValidatorAddress, position.PoolId}
		if _, exists := positionShares[key]; exists {
			return fmt.Errorf("duplicate position for validator %s in pool %d", position.ValidatorAddress, position.PoolId)
		}
		positionShares[key] = position.Shares
	}

	historySeen := make(map[string]bool, len(gs.ValuePostHistories))
	for _, history := range gs.ValuePostHistories {
		if _, err := sdk.ValAddressFromBech32(history.ValidatorAddress); err != nil {
			return fmt.Errorf("invalid value post history validator: %w", err)
		}
		if !seen[history.ValidatorAddress] {
			return fmt.Errorf("value post history for %s has no vault", history.ValidatorAddress)
		}
		if historySeen[history.ValidatorAddress] {
			return fmt.Errorf("duplicate value post history for validator %s", history.ValidatorAddress)
		}
		historySeen[history.ValidatorAddress] = true
		if len(history.Posts) > ValuePostWindow {
			return fmt.Errorf("value post history for %s exceeds the window of %d", history.ValidatorAddress, ValuePostWindow)
		}
		for _, post := range history.Posts {
			if post.Value.IsNil() || post.Value.IsNegative() {
				return fmt.Errorf("value post for %s must be non-negative", history.ValidatorAddress)
			}
			if post.PostTime.IsZero() {
				return fmt.Errorf("value post for %s must have a post time", history.ValidatorAddress)
			}
		}
	}

	scheduleSeen := make(map[string]bool, len(gs.ScheduledValuePosts))
	for _, entry := range gs.ScheduledValuePosts {
		if _, err := sdk.ValAddressFromBech32(entry.ValidatorAddress); err != nil {
			return fmt.Errorf("invalid scheduled value post validator: %w", err)
		}
		if !seen[entry.ValidatorAddress] {
			return fmt.Errorf("scheduled value post for %s has no vault", entry.ValidatorAddress)
		}
		if scheduleSeen[entry.ValidatorAddress] {
			return fmt.Errorf("duplicate scheduled value post for validator %s", entry.ValidatorAddress)
		}
		scheduleSeen[entry.ValidatorAddress] = true
		if entry.WindowStart.IsZero() || entry.WindowEnd.Before(entry.WindowStart) {
			return fmt.Errorf("scheduled value post for %s must have a valid window", entry.ValidatorAddress)
		}
	}

	cachedSeen := make(map[uint64]bool, len(gs.CachedPoolValues))
	for _, cached := range gs.CachedPoolValues {
		if !poolIDs[cached.PoolId] {
			return fmt.Errorf("cached value references unregistered pool %d", cached.PoolId)
		}
		if cachedSeen[cached.PoolId] {
			return fmt.Errorf("duplicate cached value for pool %d", cached.PoolId)
		}
		cachedSeen[cached.PoolId] = true
		if cached.Value.IsNil() || cached.Value.IsNegative() || cached.Liquidity.IsNil() || cached.Liquidity.IsNegative() {
			return fmt.Errorf("cached value and liquidity for pool %d must be non-negative", cached.PoolId)
		}
	}

	rewardSeen := make(map[string]bool, len(gs.DelegatorRewards))
	accruedPerVault := make(map[string]math.LegacyDec)
	for _, reward := range gs.DelegatorRewards {
		if err := reward.Validate(); err != nil {
			return err
		}
		if !seen[reward.ValidatorAddress] {
			return fmt.Errorf("delegator reward for validator %s has no vault", reward.ValidatorAddress)
		}
		if reward.Index.GT(vaultIndexes[reward.ValidatorAddress]) {
			return fmt.Errorf("delegator reward index for %s exceeds the vault's reward index", reward.DelegatorAddress)
		}
		key := reward.DelegatorAddress + "/" + reward.ValidatorAddress
		if rewardSeen[key] {
			return fmt.Errorf("duplicate delegator reward for %s against %s", reward.DelegatorAddress, reward.ValidatorAddress)
		}
		rewardSeen[key] = true

		total, ok := accruedPerVault[reward.ValidatorAddress]
		if !ok {
			total = math.LegacyZeroDec()
		}
		accruedPerVault[reward.ValidatorAddress] = total.Add(reward.Accrued)
	}
	// Settled accruals must be backed by the vault's outstanding rewards, or
	// claims would draw funds the module-account invariant attributes to
	// vault balances and pending withdrawals.
	for _, vault := range gs.Vaults {
		if total, ok := accruedPerVault[vault.ValidatorAddress]; ok && total.GT(vault.OutstandingRewards) {
			return fmt.Errorf("delegator rewards accrued against %s exceed the vault's outstanding rewards", vault.ValidatorAddress)
		}
	}

	pendingShares := make(map[positionKey]math.Int)
	for _, deallocation := range gs.PendingDeallocations {
		if err := deallocation.Validate(); err != nil {
			return err
		}
		if !poolIDs[deallocation.PoolId] {
			return fmt.Errorf("pending deallocation references unregistered pool %d", deallocation.PoolId)
		}
		if deallocation.BatchId != 0 {
			continue // depositors may have left with the shares; settlement allows for it
		}
		key := positionKey{deallocation.ValidatorAddress, deallocation.PoolId}
		owned, hasPosition := positionShares[key]
		if !hasPosition {
			return fmt.Errorf("pending deallocation for validator %s has no position in pool %d", deallocation.ValidatorAddress, deallocation.PoolId)
		}
		pending, ok := pendingShares[key]
		if !ok {
			pending = math.ZeroInt()
		}
		pending = pending.Add(deallocation.Shares)
		if pending.GT(owned) {
			return fmt.Errorf("pending deallocations for validator %s in pool %d exceed the position's shares", deallocation.ValidatorAddress, deallocation.PoolId)
		}
		pendingShares[key] = pending
	}

	return gs.validateDeposits(poolIndexes)
}

// validateDeposits checks that the records of depositors' money refer to each
// other correctly and add up at every level. Anything else would let one
// depositor be paid with another's money.
func (gs GenesisState) validateDeposits(poolIndexes map[uint64]math.LegacyDec) error {
	type key struct {
		validator string
		id        uint64 // a batch or a pool
	}
	type positionKey struct {
		validator       string
		batchID, poolID uint64
	}

	vaults := make(map[string]Vault, len(gs.Vaults))
	for _, vault := range gs.Vaults {
		vaults[vault.ValidatorAddress] = vault
	}

	batches := make(map[key]VaultBatch, len(gs.Batches))
	cash := make(map[string]math.Int)
	for _, batch := range gs.Batches {
		if err := batch.Validate(); err != nil {
			return err
		}
		vault, ok := vaults[batch.ValidatorAddress]
		if !ok {
			return fmt.Errorf("batch %d for validator %s has no vault", batch.BatchId, batch.ValidatorAddress)
		}
		if batch.BatchId >= vault.NextBatchId {
			return fmt.Errorf("batch %d for validator %s must be below the vault's next batch id %d", batch.BatchId, batch.ValidatorAddress, vault.NextBatchId)
		}
		if batch.Invested == (batch.BatchId == vault.OpenBatchId) {
			return fmt.Errorf("batch %d for validator %s must be the open batch exactly while it is not invested", batch.BatchId, batch.ValidatorAddress)
		}
		id := key{batch.ValidatorAddress, batch.BatchId}
		if _, exists := batches[id]; exists {
			return fmt.Errorf("duplicate batch %d for validator %s", batch.BatchId, batch.ValidatorAddress)
		}
		batches[id] = batch
		cash[batch.ValidatorAddress] = addTo(cash[batch.ValidatorAddress], batch.Cash)
	}
	for _, vault := range gs.Vaults {
		if !addTo(cash[vault.ValidatorAddress], math.ZeroInt()).Equal(vault.DepositedCash) {
			return fmt.Errorf("deposited cash of validator %s does not match its batches", vault.ValidatorAddress)
		}
		if _, ok := batches[key{vault.ValidatorAddress, vault.OpenBatchId}]; vault.OpenBatchId != 0 && !ok {
			return fmt.Errorf("open batch %d of validator %s does not exist", vault.OpenBatchId, vault.ValidatorAddress)
		}
	}

	pools := make(map[key]DepositorPool, len(gs.DepositorPools))
	for _, sum := range gs.DepositorPools {
		if err := sum.Validate(); err != nil {
			return err
		}
		index, ok := poolIndexes[sum.PoolId]
		if !ok || sum.PoolRewardIndex.GT(index) {
			return fmt.Errorf("depositor pool %d of validator %s references an unregistered pool or exceeds its reward index", sum.PoolId, sum.ValidatorAddress)
		}
		id := key{sum.ValidatorAddress, sum.PoolId}
		if _, exists := pools[id]; exists {
			return fmt.Errorf("duplicate depositor pool %d for validator %s", sum.PoolId, sum.ValidatorAddress)
		}
		pools[id] = sum
	}
	positionSeen := make(map[positionKey]bool, len(gs.BatchPositions))
	positionSums := make(map[key]math.Int)
	for _, position := range gs.BatchPositions {
		if err := position.Validate(); err != nil {
			return err
		}
		if _, ok := batches[key{position.ValidatorAddress, position.BatchId}]; !ok {
			return fmt.Errorf("position in pool %d references missing batch %d", position.PoolId, position.BatchId)
		}
		id := key{position.ValidatorAddress, position.PoolId}
		sum, ok := pools[id]
		if !ok || position.RewardIndex.GT(sum.RewardIndex) {
			return fmt.Errorf("batch %d in pool %d has no depositor pool or exceeds its reward index", position.BatchId, position.PoolId)
		}
		unique := positionKey{position.ValidatorAddress, position.BatchId, position.PoolId}
		if positionSeen[unique] {
			return fmt.Errorf("duplicate position of batch %d in pool %d", position.BatchId, position.PoolId)
		}
		positionSeen[unique] = true
		positionSums[id] = addTo(positionSums[id], position.Shares)
	}
	for id, sum := range pools {
		if !addTo(positionSums[id], math.ZeroInt()).Equal(sum.Shares) {
			return fmt.Errorf("depositor pool %d of validator %s does not match its batches' positions", id.id, id.validator)
		}
	}

	depositSeen := make(map[string]bool, len(gs.Deposits))
	depositSums := make(map[key]math.Int)
	accrued := make(map[key]math.LegacyDec)
	for _, deposit := range gs.Deposits {
		if err := deposit.Validate(); err != nil {
			return err
		}
		id := key{deposit.ValidatorAddress, deposit.BatchId}
		batch, ok := batches[id]
		if !ok || deposit.RewardIndex.GT(batch.RewardIndex) {
			return fmt.Errorf("deposit of %s references missing batch %d or exceeds its reward index", deposit.DepositorAddress, deposit.BatchId)
		}
		if batch.ExitOwner != "" && batch.ExitOwner != deposit.DepositorAddress {
			return fmt.Errorf("exit batch %d belongs to %s, not %s", deposit.BatchId, batch.ExitOwner, deposit.DepositorAddress)
		}
		unique := fmt.Sprintf("%s/%s/%d", deposit.DepositorAddress, deposit.ValidatorAddress, deposit.BatchId)
		if depositSeen[unique] {
			return fmt.Errorf("duplicate deposit of %s in batch %d", deposit.DepositorAddress, deposit.BatchId)
		}
		depositSeen[unique] = true
		depositSums[id] = addTo(depositSums[id], deposit.Shares)
		total, ok := accrued[id]
		if !ok {
			total = math.LegacyZeroDec()
		}
		accrued[id] = total.Add(deposit.Accrued)
	}
	for id, batch := range batches {
		if !addTo(depositSums[id], math.ZeroInt()).Equal(batch.Shares) {
			return fmt.Errorf("batch %d of validator %s does not match its deposits", id.id, id.validator)
		}
		if accrued[id].GT(batch.OutstandingRewards) {
			return fmt.Errorf("deposits in batch %d of validator %s have accrued more than the batch owes", id.id, id.validator)
		}
	}
	return nil
}

// addTo adds to a sum that may not have been started.
func addTo(sum, amount math.Int) math.Int {
	if sum.IsNil() {
		return amount
	}
	return sum.Add(amount)
}
