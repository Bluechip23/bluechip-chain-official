package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"bluechipChain/x/liquidityvault/types"
)

// EnsureModuleAccount makes sure the module's address holds a module account.
//
// The address is derivable from the module name, so on a live chain anyone
// can send coins to it (or open a vesting account on it) before the upgrade
// that introduces the module. That leaves an ordinary account there, and
// x/auth then panics on every deposit, forever. No key exists for the
// address, so replacing whatever account is there is safe; its number is kept
// because x/auth indexes accounts by number.
func (k Keeper) EnsureModuleAccount(ctx context.Context) {
	existing := k.accountKeeper.GetAccount(ctx, moduleAccountAddress)
	if existing == nil {
		k.accountKeeper.GetModuleAccount(ctx, types.ModuleName) // creates it
		return
	}
	if _, ok := existing.(sdk.ModuleAccountI); ok {
		return
	}
	base := authtypes.NewBaseAccount(moduleAccountAddress, nil, existing.GetAccountNumber(), existing.GetSequence())
	k.accountKeeper.SetAccount(ctx, authtypes.NewModuleAccount(base, types.ModuleName))
}
