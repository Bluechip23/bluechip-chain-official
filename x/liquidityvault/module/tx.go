package liquidityvault

import (
	"fmt"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/client/tx"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/spf13/cobra"

	"bluechipChain/x/liquidityvault/types"
)

// GetTxCmd returns the hand-written transaction commands; autocli adds the
// generated ones beside them.
func (AppModuleBasic) GetTxCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:                        types.ModuleName,
		Short:                      fmt.Sprintf("Transactions commands for the %s module", types.ModuleName),
		DisableFlagParsing:         true,
		SuggestionsMinimumDistance: 2,
		RunE:                       client.ValidateCmd,
	}
	cmd.AddCommand(newSetRewardShareCmd())
	return cmd
}

// newSetRewardShareCmd exists because autocli passes a decimal argument
// through unscaled: "0.7" fails to parse and "1" would mean 1e-18.
func newSetRewardShareCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "set-reward-share [delegator-reward-share]",
		Short:   "Set the fraction of vault rewards passed through to delegators, from 0 to 1",
		Example: "set-reward-share 0.7 --from my-validator",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clientCtx, err := client.GetClientTxContext(cmd)
			if err != nil {
				return err
			}
			share, err := math.LegacyNewDecFromStr(args[0])
			if err != nil {
				return err
			}
			msg := &types.MsgSetRewardShare{
				ValidatorAddress:     sdk.ValAddress(clientCtx.GetFromAddress()).String(),
				DelegatorRewardShare: share,
			}
			if err := msg.ValidateBasic(); err != nil {
				return err
			}
			return tx.GenerateOrBroadcastTxCLI(clientCtx, cmd.Flags(), msg)
		},
	}
	flags.AddTxFlagsToCmd(cmd)
	return cmd
}
