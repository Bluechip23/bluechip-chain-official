package types

import (
	"fmt"

	"cosmossdk.io/math"
)

// Vault Adapter Interface v2.
//
// The JSON messages the liquidityvault module exchanges with registered pool
// contracts. A pool contract must implement this interface to be registrable;
// the mechanics of turning single-sided bond-denom liquidity into a pool
// position (swapping half, CW20 handling, LP NFTs) live entirely on the
// contract side. The module account is always the caller, holds one
// aggregate position per pool at the contract, and tracks per-validator
// ownership through internal shares, where one share is one liquidity unit.
//
// Contract requirements:
//   - provide_liquidity: funds (bond denom only) are attached to the
//     execute; the contract adds them to the caller's position and may refund
//     what it could not place. The position's liquidity must grow by the pool
//     liquidity the deposit actually added (the LP units minted), never by a
//     price-derived amount.
//   - withdraw_liquidity{liquidity}: removes exactly that many units of the
//     caller's position and returns the proceeds to the caller as bond-denom
//     native funds in the same execution.
//   - collect_rewards: sends the fees accrued by the caller's position to the
//     caller as bond-denom native funds in the same execution, and succeeds
//     when there are none.
//   - position{address}: returns that address's position as its liquidity
//     units and their current total value in the bond denom.
//
// Liquidity units must change only through these calls: trading, fees and
// donations may move value, never liquidity.

// ProvideLiquidityMsg is the execute message adding the attached bond-denom
// funds to the caller's pool position.
type ProvideLiquidityMsg struct {
	ProvideLiquidity struct{} `json:"provide_liquidity"`
}

// WithdrawLiquidityMsg is the execute message removing liquidity from the
// caller's pool position.
type WithdrawLiquidityMsg struct {
	WithdrawLiquidity WithdrawLiquidityPayload `json:"withdraw_liquidity"`
}

// WithdrawLiquidityPayload carries the liquidity units to remove, as a
// Uint128 decimal string.
type WithdrawLiquidityPayload struct {
	Liquidity string `json:"liquidity"`
}

// CollectRewardsMsg is the execute message collecting the accrued liquidity
// fees for the caller's pool position.
type CollectRewardsMsg struct {
	CollectRewards struct{} `json:"collect_rewards"`
}

// PositionQuery is the smart query for an address's pool position.
type PositionQuery struct {
	Position PositionPayload `json:"position"`
}

// PositionPayload names the position owner.
type PositionPayload struct {
	Address string `json:"address"`
}

// PositionResponse is the contract's answer to PositionQuery. Both fields are
// required Uint128 decimal strings.
type PositionResponse struct {
	Liquidity string `json:"liquidity"`
	Value     string `json:"value"`
}

// ParseUint128 parses a contract-supplied amount. The bound is what keeps
// later arithmetic on it clear of math.Int's 256-bit overflow panic.
func ParseUint128(s string) (math.Int, error) {
	v, ok := math.NewIntFromString(s)
	if !ok || v.IsNegative() || v.BigInt().BitLen() > 128 {
		return math.Int{}, fmt.Errorf("not a Uint128: %.80q", s)
	}
	return v, nil
}
