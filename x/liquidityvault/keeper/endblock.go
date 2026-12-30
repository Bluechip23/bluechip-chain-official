package keeper

import (
	"context"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// EndBlocker releases matured withdrawals, settles matured deallocations and
// takes value posts. It returns nothing on purpose: FinalizeBlock neither
// recovers panics nor tolerates errors, so anything escaping from here would
// stop the chain over a problem in one vault or pool.
func (k Keeper) EndBlocker(ctx context.Context) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	for _, step := range []struct {
		name string
		run  func(sdk.Context) error
	}{
		{"withdrawals", k.ProcessMaturedWithdrawals},
		{"deallocations", k.ProcessMaturedDeallocations},
		{"value posts", k.ProcessDueValuePosts},
	} {
		if err := isolated(sdkCtx, step.run); err != nil {
			k.Logger().Error("end block step failed and was rolled back", "step", step.name, "error", err)
		}
	}
}

// isolated runs fn on a branch of the state, committing it only if fn
// succeeds and turning a panic into an error. For end-block use only: inside
// a transaction it would swallow out-of-gas panics.
func isolated(ctx sdk.Context, fn func(sdk.Context) error) (err error) {
	cacheCtx, write := ctx.CacheContext()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	if err := fn(cacheCtx); err != nil {
		return err
	}
	write()
	return nil
}
