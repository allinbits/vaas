# Parameters Reference

A consolidated reference for every configurable parameter in VAAS, across both
modules. For each parameter this gives its type, its validated bound, its
default, and where it is set.

Three parameter sets exist:

1. **Provider module `Params`** -- global provider settings, one set for the
   whole chain.
2. **Provider `Params.infraction_parameters`** -- global slashing/jailing
   settings, one set applied to every consumer; part of `Params`, with its
   own section below because of its size.
3. **Consumer module `ConsumerParams`** -- the per-consumer-chain settings that
   the provider ships to each consumer at launch.

A fourth, closely related set -- the per-consumer
`ConsumerInitializationParameters` the provider holds for each consumer -- is
listed at the end because it seeds the consumer params above.

The deep-dive tables for the downtime subset ([consumer-downtime.md](consumer-downtime.md)
section 8) and the liveness subset ([consumer-liveness.md](consumer-liveness.md)
section 5) are the authoritative narrative for those parameters; this document
cross-links them rather than repeating the reasoning.

To read the live values off a running chain rather than the defaults here, see
[queries-reference.md](queries-reference.md) -- `params` on either module, plus
`consumer-fees-per-block` for the per-consumer effective fee and
`consumer-liveness` for the derived grace period.

---

## 1. Provider module `Params`

One global set. Seeded from the provider genesis (`app_state.provider.params`)
and changed only by governance through the provider `MsgUpdateParams`
(authority-gated: the signer must be the governance authority). Source:
[x/vaas/provider/types/params.go](../x/vaas/provider/types/params.go) (the
defaults and `Params.Validate`) and the `UpdateParams` handler in
[x/vaas/provider/keeper/msg_server.go](../x/vaas/provider/keeper/msg_server.go).

| Parameter | Type | Bound | Default | Notes |
|---|---|---|---|---|
| `trusting_period_fraction` | string decimal | `(0, 1)` | `"0.66"` | provider IBC client trusting period = consumer unbonding * this fraction |
| `liveness_grace_fraction` | string decimal | `(0, 1)` | `"0.66"` | consumer removal grace = provider unbonding * this fraction; see [consumer-liveness.md](consumer-liveness.md) section 5 |
| `vaas_timeout_period` | duration | `(0, 24h]` | `1h` | IBC timeout on VSC packets; 24h is the ibc-go v2 `MaxTimeoutDelta` hard cap |
| `blocks_per_epoch` | int64 | `> 0` | `600` | VSC cadence and the fee-collection period (about 1h at 6s blocks) |
| `fees_per_block_amount` | Int | set, `> 0`, and `* blocks_per_epoch` fits an int64 | `1000` | amount only; the denom is not a parameter (see below) |
| `min_deposit_blocks` | uint64 | none (not checked in `Params.Validate`) | `14400` | fee-pool minimum-deposit floor multiplier; `0` disables the floor |
| `max_pause_duration` | duration | `> 0` | `1080h` (45 days) | how long a consumer may stay `PAUSED` before auto-stop; must exceed the provider's governance latency (on AtomOne a 21-day voting period plus the time to notice the pause and reach the deposit), since every pause is resumed by governance only, a refusal-triggered one after the coalition withdraws; see [consumer-downtime.md](consumer-downtime.md) section 7 |
| `refusal_pause_threshold` | string decimal | `(0, 1)` | `"0.333333333333333333"` | share of bonded power whose recorded refusal pauses a consumer; keep it at or above the share that halts the chain physically (one third); see [consumer-refusal.md](consumer-refusal.md) section 1 |
| `equivocation_execution_delay` | duration | `> 0` | `168h` (7 days) | jailed-but-pending window before a verified equivocation's slash and tombstone execute; see [consumer-refusal.md](consumer-refusal.md) section 3 |
| `removal_vote_deferral_margin` | duration | `> 0` | `1h` | how far past a removal vote's end a punishment deferred behind it waits for the tally; see [consumer-refusal.md](consumer-refusal.md) section 2 |

The bounds come from `Params.Validate`: `trusting_period_fraction` and
`liveness_grace_fraction` go through `ValidateStringFractionNonZero`, which
rejects `0`, negatives, and any value `>= 1`
([x/vaas/types/shared_params.go](../x/vaas/types/shared_params.go));
`vaas_timeout_period` through `ValidateVAASTimeoutPeriod` against
`channeltypesv2.MaxTimeoutDelta` (24h); `blocks_per_epoch` must be a positive
int64; `fees_per_block_amount` must be set and positive, and the epoch fee
`fees_per_block_amount * blocks_per_epoch` must fit an int64
(`ValidateFeesPerEpoch`, which `MsgSetConsumerFeesPerBlock` holds a
per-consumer override to as well);
`refusal_pause_threshold` goes through `ValidateStringFractionNonZero` as well,
and `max_pause_duration`, `equivocation_execution_delay` and
`removal_vote_deferral_margin` through `ValidateDuration` (strictly positive).
`min_deposit_blocks` is
**not** validated in `Params.Validate` -- its only effect is as the fee-pool
floor multiplier, where `0` is a valid "disable the floor" value.

**The fee denom is not a parameter.** It is wired into the keeper at application
construction (`Keeper.feeDenom`) and cannot change without a binary upgrade; the
standalone provider app in this repository wires `uphoton`. Only the amount
(`fees_per_block_amount`) is governable. Source: `DefaultFeesPerBlockDenom` in
[x/vaas/provider/types/params.go](../x/vaas/provider/types/params.go) and
`GetFeesPerBlock` in
[x/vaas/provider/keeper/params.go](../x/vaas/provider/keeper/params.go). A
per-consumer raise-only override to this amount can be set with
`MsgSetConsumerFeesPerBlock`; see [consumer-fee-pool.md](consumer-fee-pool.md).

---

## 2. Provider `Params.infraction_parameters`

One global set applied to every consumer -- not per-consumer. It is the
`infraction_parameters` field of the provider `Params`, read everywhere
through `GetInfractionParams(ctx)` with no consumer id
([x/vaas/provider/keeper/params.go](../x/vaas/provider/keeper/params.go)).
Source of defaults and validation:
[x/vaas/provider/types/params.go](../x/vaas/provider/types/params.go)
(`DefaultInfractionParameters`, `InfractionParameters.Validate`,
`SlashJailParameters.Validate`).

| Parameter | Type | Bound | Default |
|---|---|---|---|
| `double_sign.slash_fraction` | LegacyDec | `(0, 1]` | `0.05` |
| `double_sign.jail_duration` | duration | `>= 0` | max int64 ns (effectively permanent; moot -- see below) |
| `double_sign.tombstone` | bool | -- | `true` |
| `downtime.slash_fraction` | LegacyDec | `[0, 1]` | `0.0001` (a per-window cap, not the slash itself) |
| `downtime.jail_duration` | duration | `>= 0` | `0` (a downtime slash never jails) |
| `downtime.tombstone` | bool | -- | `false` |
| `downtime_grace_period` | duration | `>= 0` | `7 days` |
| `signed_blocks_window` | int64 | `> 0` | `600` |
| `min_signed_per_window` | LegacyDec | `(0, 1)` | `0.5` |
| `downtime_challenge_window` | duration | `> 0` | `7 days` |
| `downtime_evidence_max_age` | duration | `(0, downtime_challenge_window]` | `3 days` |

The last five rows are the downtime-detection subset; their meaning, the
per-window slash pricing, and the challenge window are documented in full in
[consumer-downtime.md](consumer-downtime.md) section 8. `signed_blocks_window`
and `min_signed_per_window` are provider-owned: the provider mirrors them into
each consumer's genesis and every VSC packet (`CurrentDowntimeParams`,
[params.go](../x/vaas/provider/keeper/params.go)).

`double_sign.jail_duration` defaulting to the maximum int64 is moot: `tombstone`
is `true`, so a double-signer is permanently removed regardless of the jail
timer. A downtime slash uses `jail_duration = 0` and `tombstone = false`
because it never jails.

`double_sign.slash_fraction` must be positive: zero would remove the economic
deterrent while the parameters still read as configured, so
`InfractionParameters.Validate` rejects it and a governance diff setting it to
`0` fails. `downtime.slash_fraction` may be zero, which caps every downtime
slash at nothing.

Two cross-parameter constraints are enforced whenever `Params` is validated,
at genesis and on every governance update of the merged set:

- `downtime_evidence_max_age <= downtime_challenge_window`
  (`InfractionParameters.Validate`).
- `downtime_evidence_max_age + downtime_challenge_window < trusting_period_fraction
  * default_consumer_unbonding` (`ValidateInfractionParamsAgainst`, called from
  `Params.Validate`), so the oldest challengeable header stays light-client
  verifiable through the end of its challenge window. Because `MsgUpdateParams`
  validates the merged set, a diff touching either side is checked against the
  stored other side. The bound is the trusting period the *default* consumer
  unbonding period implies, deliberately not the trusting period of any client
  already adopted for a consumer, which could otherwise veto a provider-wide
  change; the client that verifies a challenge bounds evidence at acceptance
  instead (see [consumer-downtime.md](consumer-downtime.md) section 3).

**Where set:** `params.infraction_parameters` in the provider genesis (the
genesis `Params` is validated as a whole at InitChain, see `InitGenesis` in
[x/vaas/provider/keeper/genesis.go](../x/vaas/provider/keeper/genesis.go)), and
on a running chain by governance through `MsgUpdateParams`, a diff: every field
is optional, only the fields set change, and the merged set is revalidated
(`UpdateParams` in [msg_server.go](../x/vaas/provider/keeper/msg_server.go);
[proto/vaas/provider/v1/tx.proto](../proto/vaas/provider/v1/tx.proto)).
`MsgCreateConsumer` neither carries nor stores per-consumer infraction
parameters -- every consumer is validated under the single global set
(`msgServer.CreateConsumer` in
[msg_server.go](../x/vaas/provider/keeper/msg_server.go)). A change to
`signed_blocks_window` or `min_signed_per_window` reaches consumers with the
next VSC packet and takes effect at their next window boundary; evidence
echoing the superseded pair stays acceptable for `downtime_evidence_max_age +
downtime_challenge_window` after the change (see
[consumer-downtime.md](consumer-downtime.md) section 2). The values in force
are in the provider `params` query, inside `Params`.

---

## 3. Consumer module `ConsumerParams`

The per-consumer-chain settings, held on the consumer. Source:
[x/vaas/types/params.go](../x/vaas/types/params.go) (`DefaultConsumerParams`,
`ConsumerParams.Validate`).

| Parameter | Type | Bound | Default |
|---|---|---|---|
| `vaas_timeout_period` | duration | `> 0` | `1h` |
| `historical_entries` | int64 | `> 0` | `10000` (staking default) |
| `unbonding_period` | duration | `> 0` | provider default unbonding minus 1 day (about 20 days) |
| `safe_mode_threshold` | duration | `> 0` | `3h` |
| `owner_address` | string | empty, or a bech32 address under any prefix | empty; the provider seeds the consumer's registered owner, rendered under the provider's prefix. It is the account that may pin the provider client with `MsgSetProviderClient` (the governance authority always may; see [security-model.md](security-model.md)) |
| `signed_blocks_window` | int64 | `> 0` | `600` (provider-owned) |
| `min_signed_per_window` | LegacyDec | `(0, 1)` | `0.5` (provider-owned) |
| `photon_fees_enabled` | bool | none | `false` |
| `owner_address` | bech32 address, any prefix | decodable, or empty | the consumer's owner on the provider, seeded at launch |

**Where set:** these values arrive in the consumer genesis that the provider
builds at launch (`MakeConsumerGenesis`), seeded from the per-consumer
`ConsumerInitializationParameters` in section 4. `signed_blocks_window` and
`min_signed_per_window` are provider-owned and kept in sync by every VSC packet;
the consumer's own `MsgUpdateParams` preserves the stored values and cannot
change them locally (`UpdateParams` in
[x/vaas/consumer/keeper/msg_server.go](../x/vaas/consumer/keeper/msg_server.go);
[consumer-downtime.md](consumer-downtime.md) section 2). The
liveness-facing subset (`vaas_timeout_period`, `unbonding_period`,
`safe_mode_threshold`) is documented with its cross-chain bounds in
[consumer-liveness.md](consumer-liveness.md) section 5.

`owner_address` is the account that may pin the provider client
(`MsgSetProviderClient`) and, on the reference consumer, act as the chain's
authority through `MsgOwnerExec`. The provider seeds it once, from the
consumer's registered owner, into the genesis it builds at launch, rendered
under the provider's bech32 prefix (authorization compares the decoded
address bytes); a later change of owner on the provider does not reach the
consumer. On the consumer it changes only through `MsgUpdateParams` signed by
the chain's authority: on the reference consumer, an owner exec by the
current owner, which is refused if it would leave the owner empty,
undecodable or the consumer module account itself. `MsgUpdateParams` carries
the full set, not a diff, so read the current params back first
(`consumerd query vaasconsumer params -o json`).

`photon_fees_enabled` is consumer-local: the provider-authored genesis always
writes it off, and a chain opts in through a hand-authored genesis or a later
`MsgUpdateParams` from the chain's authority (on the reference consumer, the
owner through `MsgOwnerExec`). On, the
consumer's ante chain accepts user fees only in the one-hop `uphoton` voucher
received over the pinned provider client
([photon_fee_ante.go](../x/vaas/consumer/ante/photon_fee_ante.go)); the node
fee floor that goes with it is covered in
[consumer-launch-runbook.md](consumer-launch-runbook.md) section 6.

---

## 4. Per-consumer `ConsumerInitializationParameters` (provider-side)

Held per consumer on the provider and supplied through `MsgCreateConsumer` /
`MsgUpdateConsumer`. They seed the consumer genesis (and therefore section 3's
consumer params). Source: `DefaultConsumerInitializationParameters`
([x/vaas/provider/types/params.go](../x/vaas/provider/types/params.go)),
`ValidateInitializationParameters`
([x/vaas/provider/types/msg.go](../x/vaas/provider/types/msg.go)), and the
additional cross-chain bounds enforced in `validateConsumerInitParams`
([msg_server.go](../x/vaas/provider/keeper/msg_server.go)).

| Parameter | Type | Bound | Default |
|---|---|---|---|
| `initial_height` | Height | non-zero | `1-1` |
| `genesis_hash` | bytes | length `<= MaxHashLength` | empty |
| `binary_hash` | bytes | length `<= MaxHashLength` | empty |
| `spawn_time` | timestamp | zero means "not scheduled" | zero |
| `unbonding_period` | duration | `> 0` and `<= provider unbonding` | provider default minus 1 day |
| `vaas_timeout_period` | duration | `(0, 24h]` | `1h` |
| `historical_entries` | int64 | `> 0` | `10000` |
| `safe_mode_threshold` | duration | `> 0` and `< provider liveness grace` | `3h` |

The cross-chain bounds are provider-enforced at create/update time so the
relationships hold without operator discipline: a consumer cannot be configured
to outlive the provider's slashable window (`unbonding_period <= provider
unbonding`); its unbonding period must exceed the downtime challenge horizon
(`downtime_evidence_max_age + downtime_challenge_window`, 10 days at the
defaults), since the client the owner later declares must keep challenge
headers verifiable through that horizon and a light client's trusting period
sits below its chain's unbonding period; and its own safe mode always engages
before the provider's liveness sweep would remove it (`safe_mode_threshold <
provider liveness grace`). See [consumer-liveness.md](consumer-liveness.md)
section 5.

`vaas_timeout_period` here is the timeout the consumer applies to the evidence
packets it sends the provider; the provider's own `Params.vaas_timeout_period`
(section 1) is the timeout on the VSC packets it sends the consumer.
