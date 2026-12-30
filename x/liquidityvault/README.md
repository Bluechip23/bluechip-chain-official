# x/liquidityvault

Stage 1 of the **Liquidity Providing Validators (LPV)** upgrade described in
the design document at the repository root (`Liquidity Providing Validators
(1).pdf`, "How Do We Get There? → Introduce liquidity vaults").

It introduces the three stage-1 concepts:

- **Liquidity Vault** — a per-validator pool of capital, held by the module
  account, that the validator commits to providing liquidity to pools in the
  BlueChip network.
- **Composite score** — the validator's tokens staked directly to the chain
  plus its active vault balance. Stage 1 exposes the score as a query; the
  simple/complex validator-set checks that consume it arrive in a later
  stage.
- **Stake cap** — a governance-set hard limit on how much can be bonded
  directly to any one validator. Capital above the cap is expected to flow
  into the Liquidity Vault instead.

Per the design document, the **only parameter a validator can change in
stage 1 is the fraction of vault rewards passed through to its delegators**
(`MsgSetRewardShare`). Withdrawal timing is protocol-wide, not per validator.

## Messages

| Message | Signer | Effect |
|---|---|---|
| `MsgDeposit` | validator operator | Moves bond-denom tokens from the validator's own account into its vault. Delegated funds cannot be deposited; see the scope notes below. |
| `MsgInitiateWithdrawal` | validator operator | Removes the amount from the active balance immediately (it stops counting toward the composite score) and releases it after the universal grace period. |
| `MsgSetRewardShare` | validator operator | Sets the delegator reward share, a fraction in [0, 1]. Defaults to 0.5. Applies to fees earned from then on. |
| `MsgAllocateToPool` | validator operator | Moves active vault balance into a registered pool; the position counts toward the composite score at current value. `min_shares` fails the transaction if the pool adds less liquidity than expected. |
| `MsgDeallocateFromPool` | validator operator | Queues removal of pool liquidity; after the universal deallocation grace period the proceeds go to the validator's own account, leaving the vault (per the design document, withdrawn pool tokens must be re-staked or re-deposited manually). `min_amount` holds settlement back while the pool would pay less. |
| `MsgCollectPoolRewards` | validator operator (with a position in the pool) | Collects the pool's accrued fees for all its validators and pays the caller's own operator rewards. |
| `MsgClaimVaultRewards` | delegator | Pays out the delegator's accrued vault rewards from one validator. |
| `MsgRegisterPool` | governance | Registers a pool contract implementing the Vault Adapter Interface. |
| `MsgSetPoolEnabled` | governance | Enables/disables new allocations to a pool (deallocations always work). |
| `MsgUpdateParams` | governance | Sets the stake cap and the grace periods. |

## Parameters

| Param | Default | Meaning |
|---|---|---|
| `stake_cap` | `0` (disabled) | Maximum bond-denom tokens a validator may have bonded directly to the chain. Governance enables it by setting a positive value. |
| `withdrawal_grace_period` | `72h` | Universal delay between a vault withdrawal request and the release of funds. |
| `deallocation_grace_period` | `72h` | Universal delay ("Liquidity Providing Change") between a pool deallocation request and the liquidity leaving the pool. |
| `value_post_interval` | `20h` | Average time between a vault's value posts (six per five-day window). |

## Pool integration: the Vault Adapter Interface

The creator pools are CosmWasm contracts; the vault module deliberately does
not speak their native schema (two-sided deposits, CW20 mechanics, position
NFTs). Instead a registered pool contract must implement a minimal JSON
interface — see `types/wasm.go` for the schema:

- `provide_liquidity` (execute, bond-denom funds attached): add the funds to
  the caller's position, handling any swap/zap internally.
- `withdraw_liquidity {liquidity}` (execute): remove exactly that many
  liquidity units from the caller's position and return the proceeds to the
  caller as bond-denom native funds in the same execution.
- `collect_rewards` (execute): send the accrued liquidity fees for the
  caller's position to the caller as bond-denom native funds in the same
  execution.
- `position {address}` (query): the address's position as `liquidity` units
  and their `value` in the bond denom.

The module account is the caller for every pool and holds one aggregate
position per pool. Validators own internal shares of it, where **one share is
one liquidity unit** the contract added for them. Shares are never derived
from the position's value: a deposit moves the pool's price, which revalues
what others already hold, and a value-based mint would hand that gain to the
depositor. If a contract ever holds fewer units than there are shares, exits
take the same haircut each and new allocations are refused.

The adapter contract itself does not exist yet. It belongs in the
`bluechip-contracts` repository, and no pool can be registered without it.

All vaults share one account, so the module measures what a contract call paid
by the change in that account's balance, and refuses vault messages sent from
inside the call.

## Value posts and the median composite score

Per the design document, a vault's contribution to the composite score is
the **median of six value posts** taken at pseudo-random times, damping both
market swings and post-timing gaming:

- After each post a window of [interval/2, interval*3/2] opens for the next
  (`value_post_interval`, default 20h: six posts per five-day complex-check
  window). Every block in the window draws on its own hash whether to take the
  post, and the last one takes it for certain. State only ever shows the
  window, so nobody knows the moment in advance. (A block's own proposer can
  still see the draw while building that block.)
- The last six posts are retained; `CompositeScore.composite_score` is
  `staked_tokens + median(posts)`. Before a vault's first post, the live
  vault value is used.
- If a pool contract cannot be queried during a post, the pool's last
  successfully observed value is used (zero if none was ever observed) — a
  broken pool degrades a score gracefully instead of halting the chain or
  zeroing the vault.

## Reward flow

Fees pass through two cumulative indexes, so nothing loops over validators or
delegators:

1. Collecting adds `fees / total shares` to the pool's index. It happens on
   `MsgCollectPoolRewards` and before anything that changes who is entitled:
   an allocation, an exit, or a lower reward share.
2. A position settles its part into its vault, where `delegator_reward_share`
   splits it. The operator's part is paid on `MsgCollectPoolRewards` and on
   exits. The delegators' part adds `cut / delegation shares` to the vault's
   index.
3. A delegator settles before every change to their delegation, and is paid by
   `MsgClaimVaultRewards`. Fractions stay recorded.

The vault index is per delegation *share*, not per token. Shares change only
through staking hooks, while slashing and undelegation rounding move a share's
token value in between, which once let claims exceed what was collected. All
divisions truncate, and a claim above what its vault owes is refused.

A delegator who joins before a collection still shares in the fees that were
waiting in the contract, so operators should collect regularly.

## Shadow validator-set ranking

The `SetRanking` query implements the design document's complex check —
validators ordered by staked tokens with the composite score as tiebreaker —
in **shadow mode**: it is observability only and has no effect on the actual
validator set. Wiring it into consensus-power selection is deliberately left
for a later, explicitly-approved stage; with the stake cap active, staking's
own top-N-by-bonded-tokens selection already enforces the simple check's
semantics continuously.

## Stake cap enforcement

The cap is enforced through **staking hooks**, not an ante decorator, so every
delegation path is covered — including messages nested inside `authz`
`MsgExec`. The `Before*` delegation hooks snapshot the validator's tokens and
`AfterDelegationModified` rejects the operation if it *increased* the tokens
beyond the cap:

- Undelegations are never blocked, even for a validator already above a newly
  lowered cap.
- An operation that leaves tokens unchanged is never blocked.
- Paths that skip the `Before*` hooks (genesis import) are not enforced, so a
  cap lowered below existing stakes can never brick state import.

## End blocker

Pays matured withdrawals, settles matured deallocations and takes value posts.
`FinalizeBlock` neither recovers panics nor tolerates errors, so nothing is
allowed to escape: each item runs on its own branch of the state, with contract
calls under a gas limit. A withdrawal that cannot be paid retries hourly until
it can. A deallocation retries hourly and after 24 attempts is dropped, leaving
the shares in the position.

## Module account

`InitGenesis` claims the module's address. The address can be computed from the
module's name, so anyone can send coins to it before the upgrade; that creates
an ordinary account there, on which every deposit would panic.

## Invariant

`module-account`: the module account holds at least what it owes: vault
balances, pending withdrawals, and rewards credited or awaiting credit.

`pool-shares`: pool totals match positions, and queued exits match their
reservations.

The module account is not on the bank's blocked list, because contracts return
funds to it with a bank send. Coins sent to it by mistake are lost.

## Deliberate stage-1 scope limits

Deliberately out of scope for stage 1, per the design document's timeline:

- Validator-set selection changes (the simple/complex checks) do not touch
  consensus in stage 1; a shadow ranking query ships instead.
- The Reserve Liquidity Fund (RLF), the bubble, and pbluechips are later
  stages and are not touched by any of this code.
- Vaults hold only the validator's own funds. The document also describes
  validators redistributing excess *delegated* stake, and tying staking rewards
  to the composite score; neither is implemented.
