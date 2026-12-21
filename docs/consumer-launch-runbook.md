# Consumer Launch Runbook

The end-to-end operator flow for bringing a consumer chain from registration to
a healthy, fee-paying `LAUNCHED` state. It is the operational companion to
[consumer-lifecycle.md](consumer-lifecycle.md) (which describes the phases and
their on-chain effects) and [consumer-fee-pool.md](consumer-fee-pool.md) (the
fee-pool mechanics).

**The single most important step is funding the fee pool (step 5). An unfunded
launched consumer is debt-gated: it stops accepting value-bearing user
transactions.** Do not skip it.

Roles in this flow:

- **Consumer owner** -- the account that submits `MsgCreateConsumer`; drives
  registration, funds the fee pool, declares the clients and, on the reference
  consumer, holds the chain's authority afterwards (`owner-exec`, see
  [embedding.md](embedding.md)): it is the owner that updates the consumer's
  parameters or schedules an upgrade. It never recovers a client (below).
  A handover is two transactions: `MsgUpdateConsumer` on the provider, and an
  `owner-exec` carrying the consumer's `MsgUpdateParams` with the new
  `owner_address` on the consumer, since the provider seeds the owner once.
  That `MsgUpdateParams` carries the full parameter set, not a diff (a field
  left out is reset, `photon_fees_enabled` to off), so read the current set
  back with `consumerd query vaasconsumer params -o json` and change only the
  owner. An exec that leaves the consumer with no usable owner (empty, or the
  consumer module account itself) is refused. On the reference consumer that
  key is the chain's only authority: no governance exists to replace it, and
  nothing on the provider pushes a new owner to the consumer, so a lost owner
  key leaves the chain with no authority at all (no client recovery, no
  upgrade, no parameter change; the remedy is a coordinated restart from a
  genesis with a hand-edited `owner_address`). Hold it in a multisig, or hand
  the consumer over to one before launch.
- **Relayer** -- creates the IBC v2 clients; the provider never creates them.
- **Provider governance** -- only needed for pause/resume/removal, not for a
  normal launch.

---

## 1. Register the consumer

The owner submits `MsgCreateConsumer` on the provider (any account may; the
submitter becomes the owner). Its `initialization_parameters` seed the consumer
genesis the provider will build.

```
providerd tx vaasprovider create-consumer <path/to/create_consumer.json> --from <owner>
```

```json
{
  "chain_id": "consumer-1",
  "metadata": { "name": "consumer", "description": "my consumer", "metadata": "{}" },
  "initialization_parameters": {
    "initial_height": { "revision_number": 1, "revision_height": 1 },
    "genesis_hash": "",
    "binary_hash": "",
    "spawn_time": "2026-01-01T00:00:00Z",
    "unbonding_period": 1728000000000000,
    "vaas_timeout_period": 3600000000000,
    "historical_entries": 10000,
    "safe_mode_threshold": 10800000000000
  }
}
```

Only `chain_id` and `metadata` are required; `initialization_parameters` is
optional and defaults as a whole block when omitted. Supply it and every field
in it is validated, so fill it in completely. Field notes (validated by
`ValidateInitializationParameters` in
[x/vaas/provider/types/msg.go](../x/vaas/provider/types/msg.go) and
`validateConsumerInitParams` in
[x/vaas/provider/keeper/msg_server.go](../x/vaas/provider/keeper/msg_server.go);
see [params-reference.md](params-reference.md) section 4 for the full bounds):

- Use `vaas_timeout_period`, in nanoseconds, `<= 24h` (`3600000000000` = 1h).
  The field is **not** `ccv_timeout_period`; a legacy name is silently dropped
  to zero and then rejected.
- `safe_mode_threshold` (nanoseconds) is required to be positive and strictly
  below the provider's liveness grace. `10800000000000` = 3h.
- `unbonding_period` (nanoseconds) must not exceed the provider's unbonding
  period, and must exceed the downtime challenge horizon
  (`downtime_evidence_max_age + downtime_challenge_window`, 10 days at the
  defaults), or no client of the consumer could keep challenge headers
  verifiable.

On success the provider assigns a `consumer_id` (an auto-incremented integer,
`"0"` for the first) and records the owner. If `spawn_time` is set, the consumer
moves straight to `INITIALIZED` and is queued for launch. The owner can still
adjust parameters (including `spawn_time`) with `MsgUpdateConsumer` until launch.

**To abandon the registration** -- a mistyped `chain_id`, or a launch called off --
the owner removes it rather than leaving it parked:

```
providerd tx vaasprovider remove-consumer <consumer-id> --from <owner>
```

Before launch (`REGISTERED` or `INITIALIZED`) this erases the consumer's provider
state immediately, pays any fee-pool balance back to its depositors, and releases
the `chain_id` for immediate re-registration. Governance can also submit it, which
is the way out if the owner key is lost. See
[consumer-lifecycle.md](consumer-lifecycle.md).

## 2. Launch at spawn time (provider side, automatic)

At the first provider `BeginBlock` where `block_time >= spawn_time`, the provider
runs `LaunchConsumer`: it snapshots the current bonded validator set, builds the
`ConsumerGenesisState` (seeding the provider chain id and the owner address the
consumer will validate its client declaration against), stores it, and sets the
phase to `LAUNCHED`. If launch fails, the consumer is reset to `REGISTERED` for
a retry.
See [consumer-lifecycle.md](consumer-lifecycle.md) phase 3.

## 3. Bootstrap and start the consumer node (operator side)

```
providerd query vaasprovider consumer-genesis <consumer-id> -o json > consumer_genesis.json
```

Inject the result into the consumer chain's `genesis.json` under
`app_state.vaasconsumer`, then start the consumer node. On its first block the
consumer's `InitGenesis` installs the initial validator set from the genesis.
It creates no IBC client: the clients come from the relayer and are declared by
the owner in the next step.

## 4. Create the IBC v2 path and declare the clients

A relayer creates an IBC v2 client on each chain pointing at the other and
registers the counterparties (`add-path`, `--ibc-version 2`). Neither chain
creates these clients itself, and creation alone grants them no authority: the
consumer's owner then declares them, one transaction per side.

```
providerd tx vaasprovider update-consumer declare.json --from <owner>
    # declare.json: {"consumer_id": 0, "client_id": "07-tendermint-..."}
    # consumer_id is a JSON number: the command parses the file with
    # encoding/json into MsgUpdateConsumer, which rejects "0"

consumerd tx vaasconsumer set-provider-client <consumer-side-client-id> --from <owner>
```

Each declaration is validated before it binds (an active tendermint client of
the right chain id with a registered counterparty; on the provider side also a
trusting period above the downtime challenge horizon) and is permanent once
accepted ([security-model.md](security-model.md)). A pinned client that later
expires or is frozen is recovered in place, under the same id, and on the
reference consumer not by the owner: ibc-go's `MsgRecoverClient` substitutes
another client's state without checking which chain it tracks, so an owner
recovery could hand the consumer's validator set to a chain the owner runs, and
`owner-exec` refuses it. A dead provider client takes a coordinated hard fork
of the consumer by its validators. With VSC packets every epoch the client
lapses mainly during a long pause, when nothing refreshes it: keep it updated
through the pause ([consumer-downtime.md](consumer-downtime.md) section 9).
The relayer that created the pinned client holds its creator key, with which
ibc-go lets it restrict the client to a list of allowed relayers
(`MsgUpdateClientConfig`); the owner clears or resets that list with an owner
exec carrying `MsgUpdateClientConfig` signed by the consumer module account,
in restricted mode too, since a lock that stops relaying is what makes the
validator set stale. Restricted mode admits no upgrade or parameter change: a fix that needs
new code is an off-chain coordinated halt or hard fork. VSC delivery starts at the first epoch boundary after the
provider-side declaration. In localnet and e2e the relayer is the `ts-relayer`
and the declarations are scripted; see
[consumer-lifecycle.md](consumer-lifecycle.md) phase 3 and the localnet
[app/README.md](../app/README.md).

## 5. Fund the fee pool (do not skip)

Each consumer has a dedicated provider-side fee pool, whose address is returned
as the `fee_pool_address` field of
`query vaasprovider consumer-chain <consumer-id>` -- read it from the chain
rather than deriving it (see [consumer-fee-pool.md](consumer-fee-pool.md)).

Once per epoch, for each `LAUNCHED` consumer, `DistributeConsumerFees`
([x/vaas/provider/keeper/fees.go](../x/vaas/provider/keeper/fees.go)) requires
the pool's *unreserved* balance -- the balance net of amounts escrowed against
open downtime challenge windows -- to cover a full epoch fee
(`fees_per_block_amount * blocks_per_epoch`, in the module fee denom,
`uphoton`) before it pays anyone. It then draws only the eligible validators'
shares, so shares of validators excluded for downtime stay in the pool.

**If the unreserved balance cannot cover the full epoch fee, the provider flags
the consumer as in-debt** (`UpdateConsumerDebtStatus` in
[debt.go](../x/vaas/provider/keeper/debt.go)) and skips distribution entirely --
no partial payment. The in-debt flag rides the next VSC packet to the consumer
as `ValidatorSetChangePacketData.ConsumerInDebt`, whose transaction admission
gate (`MsgFilterDecorator` in
[x/vaas/consumer/ante/msg_filter_ante.go](../x/vaas/consumer/ante/msg_filter_ante.go))
then restricts incoming transactions to IBC relayer and client-recovery
messages (not the raw ICS-20 v2 send, not ibc-go's software upgrade or
parameter updates) and `/cosmos.gov.*` (a proposal only when every message it
carries would pass on its own), rejecting every application transaction --
the same restriction used
for a stale set (see [consumer-liveness.md](consumer-liveness.md) section 4). So
an unfunded consumer launches and then, at its first epoch fee collection,
becomes debt-gated until funding is restored.

Fund it before that first post-launch collection:

```
providerd tx vaasprovider fund-consumer-fee-pool <consumer-id> <amount>uphoton --from <owner>
```

or, in localnet, the `provider-fund-consumer-fee-pool` target in the
[Makefile](../Makefile):

```
make provider-fund-consumer-fee-pool CONSUMER_ID=0 FEE_POOL_AMOUNT=100000000uphoton
```

Funding rules ([consumer-fee-pool.md](consumer-fee-pool.md)):

- **Must** go through `MsgFundConsumerFeePool`. Direct bank sends to the fee-pool
  address are rejected by a send restriction (they bounce or fail), so the
  share accounting stays consistent.
- The denom must be the module fee denom (`uphoton`).
- A minimum deposit applies: `effective_fees_per_block.Amount * min_deposit_blocks`
  (default `min_deposit_blocks` = 14400, about one day of fees). Deposits below
  the floor are rejected with `ErrDepositBelowMinimum`;
  `min_deposit_blocks = 0` disables the check.

Size the deposit to cover enough epochs for your operational comfort; anyone can
top it up, and the owner (or governance for community-pool subsidies) can settle
or withdraw under the locks described in
[consumer-fee-pool.md](consumer-fee-pool.md).

## 6. Steady state

Once the clients are declared and the pool is funded:

- Every epoch the provider queues and sends a VSC packet per launched consumer;
  the consumer applies the changes on its next `EndBlock`. Diffs by default, an
  absolute snapshot when the consumer has fallen behind
  ([consumer-liveness.md](consumer-liveness.md) section 2).
- Every epoch the provider collects the consumer's fee and distributes it to
  bonded validators; a solvent pool clears the in-debt flag.

**Node fee floor on a photon-fees consumer.** A consumer that enforces
photon-only fees (`photon_fees_enabled`,
[params-reference.md](params-reference.md) section 3) accepts fees only in the
one-hop `uphoton` voucher received over the pinned provider client, so a
validator's `minimum-gas-prices` must be zero or set in that voucher denom: a
native-denom floor turns every user transaction away at the node's mempool.
The node starts before the clients exist, so launch it with a zero price
(`minimum-gas-prices = "0uatone"`, as the e2e suite does) and, once
`query vaasconsumer provider-info` reports the pinned client, derive the denom
and restart with the floor:

```
consumerd query ibc-transfer denom-hash transfer/<pinned-client-id>/uphoton
    # -> <HASH>; set minimum-gas-prices = "0.01ibc/<HASH>" and restart
```

`denom-hash` answers once the chain has received the denom; the denom is
`ibc/` followed by the upper-case hex SHA-256 of
`transfer/<pinned-client-id>/uphoton` either way.

The floor is mempool policy only. The reference app's fee checker
(`NewFeeExemptTxFeeChecker` in
[x/vaas/consumer/ante/fee_checker.go](../x/vaas/consumer/ante/fee_checker.go))
waives it, and the photon policy prices nothing, for two kinds of transaction:
bootstrap traffic (IBC core minus the raw ICS-20 v2 send, governance, the pin)
while no routable provider client is pinned, and, from the pin on, the
relayer's work on the pinned client: deliveries, acknowledgements and timeouts
with the updates of that client that carry them, and updates of that client on
their own that move it to a newer height. The relayer therefore needs no
voucher and keeps paying the consumer in whatever its gas price names, VSC
packets and the vouchers themselves always arrive, and the pinned client stays
fresh between packets. Every other transaction pays after the pin, an update
that does not move the pinned client forward, an update of another client, a
client creation or a counterparty registration included.
`testNodeFeeFloor` in the e2e suite runs this exact sequence.

Watch the consumer's liveness (last ack, removal ETA, degraded flag) as
described in [consumer-liveness.md](consumer-liveness.md) section 6, and keep a
relayer updating the IBC clients so they never expire.
[queries-reference.md](queries-reference.md) lists everything you can query, and
[events-reference.md](events-reference.md) the events worth indexing -- for a
launch, `vaas_create_consumer`, `vaas_consumer_fee_pool_fund`, and the
consumer-side `vaas_packet` and `vaas_client_established`.

---

## Local sandbox

For a full local provider + consumer + `ts-relayer` stack, see the localnet
targets in the [Makefile](../Makefile) and [app/README.md](../app/README.md).
When adapting the localnet `create-consumer` payload, apply the same field
corrections as step 1 (`vaas_timeout_period <= 24h`, include
`safe_mode_threshold`).
