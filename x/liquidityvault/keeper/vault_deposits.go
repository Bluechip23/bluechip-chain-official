package keeper

import (
	"context"
	"strconv"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"bluechipChain/x/liquidityvault/types"
)

// Delegators' own money in vaults.
//
// Deposits join the vault's open batch at one share per token. The first
// allocation from a batch closes it and later deposits open a new one, so
// everyone in a batch owns the same fixed fraction of its cash and of each of
// its pool positions. Joining and leaving therefore never price a position,
// and moving a pool's price gains nothing against other depositors.

func fmtBatchID(batchID uint64) string { return strconv.FormatUint(batchID, 10) }

// DepositToVault moves a depositor's money into a validator's open batch. The
// vault must exist: a validator that never set one up has not offered to
// invest anything.
func (k Keeper) DepositToVault(ctx context.Context, depositor sdk.AccAddress, valAddr sdk.ValAddress, amount sdk.Coin) (uint64, error) {
	if _, err := k.stakingKeeper.GetValidator(ctx, valAddr); err != nil {
		return 0, errorsmod.Wrap(types.ErrValidatorNotFound, valAddr.String())
	}
	vault, found := k.GetVault(ctx, valAddr)
	if !found {
		return 0, errorsmod.Wrap(types.ErrVaultNotFound, valAddr.String())
	}
	bondDenom, err := k.stakingKeeper.BondDenom(ctx)
	if err != nil {
		return 0, err
	}
	if amount.Denom != bondDenom {
		return 0, errorsmod.Wrapf(types.ErrInvalidDeposit, "deposit must be in the bond denom %s, got %s", bondDenom, amount.Denom)
	}
	if minimum := k.GetParams(ctx).MinVaultDeposit; amount.Amount.LT(minimum) {
		return 0, errorsmod.Wrapf(types.ErrInvalidDeposit, "deposit %s is below the minimum of %s", amount, minimum)
	}
	if err := k.bankKeeper.SendCoinsFromAccountToModule(ctx, depositor, types.ModuleName, sdk.NewCoins(amount)); err != nil {
		return 0, err
	}

	if vault.OpenBatchId == 0 {
		vault.OpenBatchId = vault.NextBatchId
		vault.NextBatchId++
	}
	vault.DepositedCash = vault.DepositedCash.Add(amount.Amount)
	if err := k.SetVault(ctx, vault); err != nil {
		return 0, err
	}
	fund := types.Fund{Validator: valAddr, BatchID: vault.OpenBatchId}
	batch, found := k.GetBatch(ctx, fund)
	if !found {
		batch = types.NewVaultBatch(fund)
	}
	batch.Cash = batch.Cash.Add(amount.Amount)
	batch.Shares = batch.Shares.Add(amount.Amount)
	if err := k.SetBatch(ctx, batch); err != nil {
		return 0, err
	}
	deposit, found := k.GetDeposit(ctx, depositor, fund)
	if !found {
		deposit = newDeposit(depositor, fund)
	}
	deposit.Shares = deposit.Shares.Add(amount.Amount)
	if err := k.SetDeposit(ctx, deposit); err != nil {
		return 0, err
	}

	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeDelegatorDeposit,
			sdk.NewAttribute(types.AttributeKeyDepositor, deposit.DepositorAddress),
			sdk.NewAttribute(types.AttributeKeyValidator, deposit.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyBatchID, fmtBatchID(fund.BatchID)),
			sdk.NewAttribute(types.AttributeKeyAmount, amount.String()),
		),
	)
	return fund.BatchID, nil
}

func newDeposit(depositor sdk.AccAddress, fund types.Fund) types.VaultDeposit {
	return types.VaultDeposit{
		DepositorAddress: depositor.String(),
		ValidatorAddress: fund.Validator.String(),
		BatchId:          fund.BatchID,
		Shares:           math.ZeroInt(),
		RewardIndex:      math.LegacyZeroDec(),
		Accrued:          math.LegacyZeroDec(),
	}
}

// WithdrawFromVault takes shares' exact slice out of a batch. Fees accrued so
// far are paid at once and the slice of the cash is queued for the withdrawal
// grace period. The slices of the pool positions move into an exit batch,
// which only the depositor controls, and are queued for the deallocation grace
// period. No contract is called, so a broken pool cannot hold back the rest.
// It returns the cash queued and the exit batch, zero if there is none.
//
// Naming an exit batch queues again whatever in it has dropped out of the
// queue because its pool kept failing.
func (k Keeper) WithdrawFromVault(ctx context.Context, depositor sdk.AccAddress, fund types.Fund, shares math.Int, minimums []types.PoolMinimum) (math.Int, uint64, error) {
	deposit, found := k.GetDeposit(ctx, depositor, fund)
	if !found {
		return math.Int{}, 0, errorsmod.Wrap(types.ErrDepositNotFound, fund.String())
	}
	batch, found := k.GetBatch(ctx, fund)
	if !found {
		return math.Int{}, 0, errorsmod.Wrap(types.ErrBatchNotFound, fund.String())
	}
	if batch.ExitOwner != "" {
		return math.ZeroInt(), fund.BatchID, k.queueExit(ctx, fund, minimums)
	}

	params := k.GetParams(ctx)
	if !shares.IsPositive() || shares.GT(deposit.Shares) {
		return math.Int{}, 0, errorsmod.Wrapf(types.ErrInsufficientShares, "deposit has %s shares, requested %s", deposit.Shares, shares)
	}
	if shares.LT(params.MinVaultDeposit) && !shares.Equal(deposit.Shares) {
		return math.Int{}, 0, errorsmod.Wrapf(types.ErrInvalidWithdrawal, "withdraw at least %s shares or the whole deposit", params.MinVaultDeposit)
	}

	if _, err := k.ClaimDepositRewards(ctx, depositor, fund); err != nil {
		return math.Int{}, 0, err
	}
	deposit, _ = k.GetDeposit(ctx, depositor, fund)
	batch, _ = k.GetBatch(ctx, fund)
	vault, found := k.GetVault(ctx, fund.Validator)
	if !found {
		return math.Int{}, 0, errorsmod.Wrap(types.ErrVaultNotFound, fund.Validator.String())
	}
	slice := func(amount math.Int) math.Int { return amount.Mul(shares).Quo(batch.Shares) }

	exit := types.Fund{Validator: fund.Validator, BatchID: vault.NextBatchId}
	moved := false
	for _, position := range k.GetBatchPositions(ctx, fund) {
		part := slice(position.Shares)
		if part.IsZero() {
			continue
		}
		moved = true
		position.Shares = position.Shares.Sub(part)
		if err := k.setBatchPosition(ctx, position); err != nil {
			return math.Int{}, 0, err
		}
		position.BatchId, position.Shares = exit.BatchID, part
		if err := k.setBatchPosition(ctx, position); err != nil {
			return math.Int{}, 0, err
		}
	}
	if !moved && len(minimums) > 0 {
		return math.Int{}, 0, errorsmod.Wrap(types.ErrInvalidWithdrawal, "minimum amounts given, but the withdrawal includes no pool position")
	}

	cash := slice(batch.Cash)
	batch.Cash = batch.Cash.Sub(cash)
	batch.Shares = batch.Shares.Sub(shares)
	if err := k.SetBatch(ctx, batch); err != nil {
		return math.Int{}, 0, err
	}
	deposit.Shares = deposit.Shares.Sub(shares)
	if err := k.SetDeposit(ctx, deposit); err != nil {
		return math.Int{}, 0, err
	}
	vault.DepositedCash = vault.DepositedCash.Sub(cash)
	if batch.Shares.IsZero() && vault.OpenBatchId == fund.BatchID {
		vault.OpenBatchId = 0
	}
	if moved {
		vault.NextBatchId++
	}
	if err := k.SetVault(ctx, vault); err != nil {
		return math.Int{}, 0, err
	}

	sdkCtx := sdk.UnwrapSDKContext(ctx)
	if cash.IsPositive() {
		if err := k.SetPendingWithdrawal(ctx, types.PendingWithdrawal{
			ValidatorAddress: vault.ValidatorAddress,
			RecipientAddress: deposit.DepositorAddress,
			Amount:           cash,
			CompleteTime:     sdkCtx.BlockTime().Add(params.WithdrawalGracePeriod),
		}); err != nil {
			return math.Int{}, 0, err
		}
	}
	if moved {
		exitBatch := types.NewVaultBatch(exit)
		exitBatch.Shares = shares
		exitBatch.Invested = true
		exitBatch.ExitOwner = deposit.DepositorAddress
		if err := k.SetBatch(ctx, exitBatch); err != nil {
			return math.Int{}, 0, err
		}
		exitDeposit := newDeposit(depositor, exit)
		exitDeposit.Shares = shares
		if err := k.SetDeposit(ctx, exitDeposit); err != nil {
			return math.Int{}, 0, err
		}
		if err := k.queueExit(ctx, exit, minimums); err != nil {
			return math.Int{}, 0, err
		}
	} else {
		exit.BatchID = 0
	}

	sdkCtx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeDelegatorExit,
			sdk.NewAttribute(types.AttributeKeyDepositor, deposit.DepositorAddress),
			sdk.NewAttribute(types.AttributeKeyValidator, deposit.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyBatchID, fmtBatchID(fund.BatchID)),
			sdk.NewAttribute(types.AttributeKeyExitBatchID, fmtBatchID(exit.BatchID)),
			sdk.NewAttribute(types.AttributeKeyShares, shares.String()),
			sdk.NewAttribute(types.AttributeKeyAmount, cash.String()),
		),
	)
	return cash, exit.BatchID, nil
}

// queueExit queues every position of an exit batch that is not queued yet.
func (k Keeper) queueExit(ctx context.Context, exit types.Fund, minimums []types.PoolMinimum) error {
	limits := make(map[uint64]math.Int, len(minimums))
	for _, minimum := range minimums {
		limits[minimum.PoolId] = minimum.MinAmount
	}

	queued := 0
	for _, position := range k.GetBatchPositions(ctx, exit) {
		free := position.Shares.Sub(k.GetPendingShares(ctx, exit, position.PoolId))
		if !free.IsPositive() {
			continue
		}
		limit, found := limits[position.PoolId]
		if !found {
			limit = math.ZeroInt()
		}
		delete(limits, position.PoolId)
		if _, err := k.queueDeallocation(ctx, exit, position.PoolId, free, limit); err != nil {
			return err
		}
		queued++
	}
	if queued == 0 {
		return errorsmod.Wrapf(types.ErrInvalidWithdrawal, "everything in %s is already queued", exit)
	}
	if len(limits) > 0 {
		return errorsmod.Wrap(types.ErrInvalidWithdrawal, "minimum amount given for a pool the withdrawal does not leave")
	}
	return nil
}

// settleExit pays a departing depositor the proceeds of one pool position and
// removes the exit batch once it is empty.
func (k Keeper) settleExit(ctx context.Context, batch types.VaultBatch, received math.Int) error {
	fund, err := batch.Fund()
	if err != nil {
		return err
	}
	owner, err := sdk.AccAddressFromBech32(batch.ExitOwner)
	if err != nil {
		return err
	}
	if err := k.payFromModule(ctx, owner, received); err != nil {
		return err
	}
	if _, err := k.ClaimDepositRewards(ctx, owner, fund); err != nil {
		return err
	}
	if len(k.GetBatchPositions(ctx, fund)) > 0 {
		return nil
	}

	deposit, found := k.GetDeposit(ctx, owner, fund)
	if !found {
		return errorsmod.Wrap(types.ErrDepositNotFound, fund.String())
	}
	deposit.Shares = math.ZeroInt()
	if err := k.SetDeposit(ctx, deposit); err != nil {
		return err
	}
	batch, _ = k.GetBatch(ctx, fund)
	batch.Shares = math.ZeroInt()
	return k.SetBatch(ctx, batch)
}

// payFromModule sends bond-denom coins out of the module account.
func (k Keeper) payFromModule(ctx context.Context, recipient sdk.AccAddress, amount math.Int) error {
	if !amount.IsPositive() {
		return nil
	}
	bondDenom, err := k.stakingKeeper.BondDenom(ctx)
	if err != nil {
		return err
	}
	return k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.ModuleName, recipient, sdk.NewCoins(sdk.NewCoin(bondDenom, amount)))
}

// settleDepositorPool moves the fees a validator's batches have earned in a
// pool out of the pool's account: the operator's commission to the operator,
// the rest to the batches' index.
func (k Keeper) settleDepositorPool(ctx context.Context, valAddr sdk.ValAddress, poolID uint64) error {
	sum, found := k.GetDepositorPool(ctx, valAddr, poolID)
	if !found {
		return nil
	}
	pool, found := k.GetPool(ctx, poolID)
	if !found {
		return errorsmod.Wrapf(types.ErrPoolNotFound, "pool %d", poolID)
	}
	if !pool.RewardIndex.GT(sum.PoolRewardIndex) {
		return nil
	}

	earned := pool.RewardIndex.Sub(sum.PoolRewardIndex).MulInt(sum.Shares).TruncateInt()
	sum.PoolRewardIndex = pool.RewardIndex
	pool.OutstandingRewards = pool.OutstandingRewards.Sub(earned)
	if err := k.SetPool(ctx, pool); err != nil {
		return err
	}
	vault, found := k.GetVault(ctx, valAddr)
	if !found {
		return errorsmod.Wrap(types.ErrVaultNotFound, valAddr.String())
	}

	// As for delegators, a cut too small to move the index goes to the
	// operator rather than being lost.
	depositorCut := vault.DelegatorRewardShare.MulInt(earned).TruncateInt()
	increment := math.LegacyNewDecFromInt(depositorCut).QuoTruncate(math.LegacyNewDecFromInt(sum.Shares))
	if increment.IsPositive() {
		sum.RewardIndex = sum.RewardIndex.Add(increment)
		sum.OutstandingRewards = sum.OutstandingRewards.Add(math.LegacyNewDecFromInt(depositorCut))
	} else {
		depositorCut = math.ZeroInt()
	}
	if err := k.SetDepositorPool(ctx, sum); err != nil {
		return err
	}
	vault.OperatorRewards = vault.OperatorRewards.Add(earned.Sub(depositorCut))
	if err := k.SetVault(ctx, vault); err != nil {
		return err
	}
	if earned.IsZero() {
		return nil
	}

	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeRewardsDistributed,
			sdk.NewAttribute(types.AttributeKeyValidator, vault.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyPoolID, fmtPoolID(poolID)),
			sdk.NewAttribute(types.AttributeKeyAmount, earned.String()),
			sdk.NewAttribute(types.AttributeKeyDepositorCut, depositorCut.String()),
		),
	)
	return nil
}

// settleBatchPosition credits a batch with its part of a settled depositor
// pool's fees.
func (k Keeper) settleBatchPosition(ctx context.Context, fund types.Fund, poolID uint64) error {
	position, found := k.GetBatchPosition(ctx, fund, poolID)
	if !found {
		return nil
	}
	sum, found := k.GetDepositorPool(ctx, fund.Validator, poolID)
	if !found {
		return errorsmod.Wrapf(types.ErrInsufficientShares, "%s in pool %d is missing from the pool's sum", fund, poolID)
	}
	if !sum.RewardIndex.GT(position.RewardIndex) {
		return nil
	}
	batch, found := k.GetBatch(ctx, fund)
	if !found {
		return errorsmod.Wrap(types.ErrBatchNotFound, fund.String())
	}

	earned := sum.RewardIndex.Sub(position.RewardIndex).MulInt(position.Shares)
	position.RewardIndex = sum.RewardIndex
	if err := k.setBatchPosition(ctx, position); err != nil {
		return err
	}
	sum.OutstandingRewards = sum.OutstandingRewards.Sub(earned)
	if err := k.SetDepositorPool(ctx, sum); err != nil {
		return err
	}
	batch.RewardIndex = batch.RewardIndex.Add(earned.QuoTruncate(math.LegacyNewDecFromInt(batch.Shares)))
	batch.OutstandingRewards = batch.OutstandingRewards.Add(earned)
	return k.SetBatch(ctx, batch)
}

// settleDeposit brings a depositor's accrual in a batch up to date.
func (k Keeper) settleDeposit(ctx context.Context, depositor sdk.AccAddress, fund types.Fund) (types.VaultDeposit, error) {
	for _, position := range k.GetBatchPositions(ctx, fund) {
		if err := k.settleFundRewards(ctx, fund, position.PoolId); err != nil {
			return types.VaultDeposit{}, err
		}
	}
	deposit, found := k.GetDeposit(ctx, depositor, fund)
	if !found {
		return types.VaultDeposit{}, errorsmod.Wrap(types.ErrDepositNotFound, fund.String())
	}
	batch, found := k.GetBatch(ctx, fund)
	if !found {
		return types.VaultDeposit{}, errorsmod.Wrap(types.ErrBatchNotFound, fund.String())
	}
	if !batch.RewardIndex.GT(deposit.RewardIndex) {
		return deposit, nil
	}
	deposit.Accrued = deposit.Accrued.Add(batch.RewardIndex.Sub(deposit.RewardIndex).MulInt(deposit.Shares))
	deposit.RewardIndex = batch.RewardIndex
	return deposit, k.SetDeposit(ctx, deposit)
}

// ClaimDepositRewards pays out a depositor's accrued fees from one batch.
func (k Keeper) ClaimDepositRewards(ctx context.Context, depositor sdk.AccAddress, fund types.Fund) (sdk.Coin, error) {
	bondDenom, err := k.stakingKeeper.BondDenom(ctx)
	if err != nil {
		return sdk.Coin{}, err
	}
	deposit, err := k.settleDeposit(ctx, depositor, fund)
	if err != nil {
		return sdk.Coin{}, err
	}
	payout := sdk.NewCoin(bondDenom, deposit.Accrued.TruncateInt())
	if payout.IsZero() {
		return payout, nil
	}

	paid := math.LegacyNewDecFromInt(payout.Amount)
	batch, found := k.GetBatch(ctx, fund)
	if !found || batch.OutstandingRewards.LT(paid) {
		return sdk.Coin{}, errorsmod.Wrapf(types.ErrInsufficientVaultBalance, "claim of %s exceeds the batch's outstanding rewards", payout)
	}
	batch.OutstandingRewards = batch.OutstandingRewards.Sub(paid)
	if err := k.SetBatch(ctx, batch); err != nil {
		return sdk.Coin{}, err
	}
	deposit.Accrued = deposit.Accrued.Sub(paid)
	if err := k.SetDeposit(ctx, deposit); err != nil {
		return sdk.Coin{}, err
	}
	if err := k.payFromModule(ctx, depositor, payout.Amount); err != nil {
		return sdk.Coin{}, err
	}

	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeDepositRewardsClaimed,
			sdk.NewAttribute(types.AttributeKeyDepositor, deposit.DepositorAddress),
			sdk.NewAttribute(types.AttributeKeyValidator, deposit.ValidatorAddress),
			sdk.NewAttribute(types.AttributeKeyBatchID, fmtBatchID(fund.BatchID)),
			sdk.NewAttribute(types.AttributeKeyAmount, payout.String()),
		),
	)
	return payout, nil
}

// ClaimableDepositRewards returns what a claim would pay right now, by
// settling on a state branch that is thrown away.
func (k Keeper) ClaimableDepositRewards(ctx context.Context, depositor sdk.AccAddress, fund types.Fund) (math.Int, error) {
	cacheCtx, _ := sdk.UnwrapSDKContext(ctx).CacheContext()
	deposit, err := k.settleDeposit(cacheCtx, depositor, fund)
	if err != nil {
		return math.Int{}, err
	}
	return deposit.Accrued.TruncateInt(), nil
}
