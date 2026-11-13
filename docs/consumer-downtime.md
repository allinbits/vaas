# Consumer Downtime: Detection, Verifiable Evidence, and Challenges

This document describes how validator downtime on a consumer chain is detected, reported to
the provider, priced, and punished -- and how a falsely accused validator can cancel the
punishment with a cryptographic counter-proof that also condemns the consumer that produced
the false report.

It complements [consumer-liveness.md](consumer-liveness.md), which covers the liveness of the
consumer *chain* as a whole. This document is about the liveness of individual *validators*
on a live consumer, and about what keeps the consumer honest when it reports on them.

## Design rationale

Downtime punishment on a consumer chain has a trust problem the provider cannot wish away:
the missed-block data originates on the consumer, computed by consumer code the provider
does not run. Two facts shape the design:

1. **Downtime cannot be proven, only disproven.** Proving a validator signed nothing across
   a window would require shipping every block's commit to the provider -- unworkable. But a
   single claimed-missed height can be *disproven* by exhibiting the validator's signature
   for that height, sealed into the consumer chain itself.
2. **Only chain-sealed signatures are unforgeable.** A bare vote signature proves nothing
   about when it was created (a validator can retro-sign anything). A signature inside the
   `LastCommit` whose hash is committed by a light-client-verified header at the next height
   cannot be forged or retro-inserted without breaking the light client's guarantees.

So the provider accepts downtime evidence *optimistically* -- structured so that every
claimed-missed height is individually falsifiable -- and delays the stake slash behind a
challenge window. Anyone who can exhibit one chain-sealed signature for one claimed-missed
height cancels every pending slash from that consumer and pauses it: a source that lies once
cannot be trusted about anything else. The party with both the incentive and the data to
challenge is the falsely accused validator itself: if it was actually online, its own
consumer node's block store contains the proof; if it was actually down, no such proof
exists.

## 1. Detection: tumbling windows on the consumer

The consumer's VAAS module tracks missed blocks itself, reading each block's `LastCommit`
vote flags in `BeginBlock`. Detection does not use `x/slashing`'s sliding window: consumers
cannot jail (the validator set is provider-owned), and a sliding window without jail
re-triggers on every block once below threshold. The reference consumer wires no
`x/slashing` at all (its message types are not registered, so a transaction carrying one
fails to decode), so there are no signing infos, no `liveness` or `slash` events and no
slashing parameters on the consumer: operators read downtime from the VAAS events.

Windows are **tumbling**: heights `[k*W, (k+1)*W)` where `W = SignedBlocksWindow`. Each
validator gets one bit per height (`1` = missed, absent from the commit). When the window
closes, any validator that missed more than

```
maxMissed = W - ceil(MinSignedPerWindow * W)
```

blocks gets exactly one evidence packet queued, then all bitmaps reset. A validator that
joins mid-window is tracked from its first observed height, and its packet's window is
trimmed to that start -- the full-window `maxMissed` still applies, which only makes the
threshold more lenient for partial windows.

The evidence packet carries the bitmap itself (`bit i` = height `window_start + i`), the
window's last height as `window_end_height`, and echoes the `SignedBlocksWindow` /
`MinSignedPerWindow` values the bitmap was computed under. The bitmap is what makes the
evidence challengeable: each set bit is an individually falsifiable claim. The accused
validator's consumer consensus address travels as raw bytes, not as a bech32 string: the
two chains normally run under different address prefixes, and a string would carry the
consumer's prefix into a provider that decodes under its own.

## 2. Downtime parameters are provider-owned

`SignedBlocksWindow` and `MinSignedPerWindow` define the downtime SLA the provider slashes
on, so the provider owns them:

- At launch they are written into the consumer genesis the provider generates.
- Afterwards, every VSC packet (diff and snapshot) carries the provider's current values.
  The consumer stages an update on receipt -- ordered by the same monotonic VSC id that
  orders validator updates -- and activates it only at the next window boundary, so a window
  in flight is never reinterpreted. Snapshot resync heals missed updates for free.
- The consumer's `MsgUpdateParams` preserves the stored values; they are not locally
  changeable.

Governance changes them with `MsgUpdateParams` (section 8). Because a change can
race in-flight evidence, packets echo the params they were computed under, and the provider
accepts evidence computed under either its current values or the immediately previous ones.
The superseded pair is recorded with the block time of the change and stays acceptable for
`DowntimeEvidenceMaxAge + DowntimeChallengeWindow` afterwards (10 days at the defaults),
exactly as long as evidence computed under it could still be inside its own challenge window
(`AcceptableDowntimeParams`). A packet is always judged by the threshold its echoed values
imply, never by the live one, so widening the window mid-flight neither retroactively excuses
nor retroactively creates an infraction. Staged values are validated before activation: a
malformed update (zero window, out-of-range fraction) is logged and dropped rather than
applied.

## 3. Provider validation of incoming evidence

`HandleConsumerDowntime` validates an evidence packet in this order, rejecting with an error
acknowledgement at the first failure:

1. **Echoed params acceptable** -- match current or immediately-previous downtime params.
2. **Threshold** -- the bitmap's missed count exceeds `maxMissed` computed from the echoed
   params.
3. **Identity** -- the consumer consensus address maps to a known provider validator that is
   in this consumer's validator set; the window end respects the consumer's minimum evidence
   height.
4. **Time anchoring** -- the window-end height must be *bracketed* by two consensus states
   the provider's IBC client for this consumer still stores, each doing a different job. The
   smallest stored height at or above the window end proves the consumer chain actually
   reached it. The largest stored height at or below it supplies the timestamp: consumer
   block times rise with height, so that state's timestamp is a verified lower bound on the
   true window-end time, and the anchor can therefore never place the window end later than
   it really was. Against that anchor: the window must end after the launch grace period
   (`SpawnTime + DowntimeGracePeriod`), must be no older than `DowntimeEvidenceMaxAge`
   at receipt -- old windows are rejected because their challenge data availability decays.
   The window *start* is anchored the same way, and that anchor must leave the whole
   `DowntimeChallengeWindow` inside the consumer client's trusting period: a challenge of a
   claimed height verifies the header at that height plus one against a stored consensus
   state below it, so the state anchoring the window start, up to a whole window of
   consumer blocks older than the window-end anchor, is the oldest one any height of the
   window needs, and the accused can still challenge every height of the window at the end
   of it.
   Anchoring to the upper state instead would overstate the window-end time by however far
   the client skipped past it, understating the evidence's age by the same amount and
   admitting evidence whose challenge data is already gone; anchoring to the lower state
   biases the error the safe way, so a computed age is never smaller than the real one.
   Evidence whose window end is not bracketed -- typically because the states around it
   expired and were pruned, or because relaying was idle across the window -- is rejected
   with `cannot anchor downtime evidence window`; section 9 covers how to read that.
5. **No re-acceptance** -- the window must not intersect any window already accepted for
   this validator on this consumer (`AcceptedDowntimeWindows`, one record per accepted
   window, written at acceptance), and must start above the pair's pruned acceptance floor
   (`DowntimeWindowFloors`, below). A consumer cannot re-submit an already accepted window
   -- whether its slash is still pending, has executed, or was cancelled -- and cannot
   submit a window intersecting one. Acceptance is order-independent: windows are compared
   by height intersection against every retained record, not against a single boundary, so
   delivery order cannot void earlier windows (IBC v2 delivery is out-of-order and relaying
   is permissionless -- an accused validator relaying its newest window first gains
   nothing). Accepted windows for a (consumer, validator) pair are therefore pairwise
   disjoint but arrive in any order. Records older than the retention horizon
   (`DowntimeChallengeWindow + DowntimeEvidenceMaxAge`) are pruned each block (a record
   whose pending slash is still maturing is kept until that slash executes or is
   cancelled), and pruning advances the pair's floor to the pruned window end: anything at
   or below the floor is rejected outright. The floor is sound unconditionally: any window
   intersecting a pruned record starts at or below that record's window end, which is at or
   below the floor, so the floor check rejects it regardless of timestamps or configuration
   -- ancient windows hit the floor, live windows hit the records, and no window is ever
   accepted twice.

There is no one-pending-at-a-time limit: every disjoint window is accepted on arrival, so a
validator can have several slashes pending at once -- one per offence window -- each keyed by
(consumer, validator, window end) and each maturing on its own clock. A sustained offender is
priced for every window it misses rather than getting later windows discounted because an
earlier one is still waiting out its challenge window.

Note what is deliberately *not* checked: the truth of the bitmap. That is the challenge
mechanism's job (section 6).

On acceptance the provider does three things: it marks the validator for **fee exclusion**
for the epoch the window falls in, if that epoch has not yet been distributed (section 5),
it prices and stores a **pending slash** (section 4), and it emits
**`vaas_pending_downtime_slash`** carrying the claimed window, the bitmap, the priced
`slash_tokens`, and `matures_at`, so the accused validator can see exactly which heights it
must disprove and by when.

A rejected packet emits nothing on the provider -- the rejection travels back as an IBC
error acknowledgement, and the *consumer* surfaces it as
`vaas_consumer_evidence_rejected` (naming the validator and the window end; the ack bytes
are not carried) and drops the packet rather than retrying it. See
[events-reference.md](events-reference.md).

## 4. Pricing and execution: P*M/C behind a challenge window

The slash is priced at receipt, from foregone fees rather than a flat stake fraction:

```
slash_tokens = (P * M) / C
```

- `P` -- the per-validator fee share for this consumer, priced at the epoch the window ended
  in. Each epoch distribution records the share it paid (zero for an epoch where nothing was
  paid out); evidence for a past epoch resolves against that record, evidence for the
  current epoch prices live. Downtime during an epoch the consumer did not pay for prices to
  zero -- no fees were foregone, so the slash is vacuous, and because that epoch has already
  been recorded there is no fee exclusion either (section 5). Fee exclusion applies only
  when the window falls in the current, not-yet-distributed epoch.
- `C` -- the photon conversion rate (photons per bond token), read at receipt from the
  embedding application's `x/photon` via an injected `PhotonKeeper`; this repository's
  standalone provider app wires a fixed rate of 1.
- `M` -- `missed_count / span`, the fraction of the window actually missed.

Because `P` and `C` are resolved at receipt, the exact at-stake amount is fixed and visible
(in the acceptance event and the pending-slash query) from the moment the evidence is
accepted -- an accused validator knows precisely what a challenge is worth. When several
windows are pending for the same validator, each is priced independently at its own
arrival: `P` resolves against the epoch its own window ended in, so back-to-back offence
windows each carry their own fee-derived amount.

Each pending slash matures `DowntimeChallengeWindow` after its own acceptance. A
`BeginBlock` sweep executes matured entries -- several can execute for the same validator,
in the same sweep or across sweeps, one per matured window. A matured entry whose consumer
has a removal proposal in its voting period is deferred instead of executed, past that vote's
end, so the community's verdict on the chain decides first; a passed removal cancels the
consumer's pending slashes outright, and a deferred entry stays challengeable, its withheld
fee record kept claimable, until it resolves (see
[consumer-refusal.md](consumer-refusal.md)). For each entry the token amount
converts to a stake fraction, **capped** by `InfractionParameters.Downtime.SlashFraction` --
never the price itself: under honest pricing `P*M/C` sits far below the cap, which only bites
when fee overrides or conversion-rate anomalies would otherwise turn a fee-sized number into a
stake-threatening one. The default cap (`0.0001`, matching the Cosmos Hub's
`slash_fraction_downtime`) keeps the worst case for a single mispriced window
at liveness-fault scale, far below the double-sign fraction -- but each pending slash is capped independently, so repeated windows
compound with no aggregate bound. A downtime slash **never jails**. Entries whose validator has
meanwhile unbonded, been tombstoned, or has no slashable stake are dropped with an event rather
than executed; a zero-token slash is likewise dropped as vacuous.

## 5. Fee exclusion and the pool as escrow

Fee exclusion targets the epoch the infraction window falls in. When that is the current,
not-yet-distributed epoch, the validator is excluded from that distribution: the excluded
share is simply never drawn from the consumer's fee pool -- the other validators' shares do
not grow (no incentive to DOS a competitor), and the consumer does not pay for validation
work it did not receive. When the window falls in an epoch that has already paid out there is
nothing left to withhold -- docking a later epoch would take fees the validator was genuinely
owed -- so only the pending slash applies, priced against that past epoch's recorded share
(section 4).

Because the withheld money never leaves the pool, the pool itself acts as the escrow for a
possible successful challenge (see [consumer-fee-pool.md](consumer-fee-pool.md) for the
pool's share-accounting model and withdrawal locks). Each exclusion writes a
`WithheldFeeRecord` (consumer, validator, amount, expiry = the challenge window);
a later exclusion for the same pair sums
into the unexpired record and refreshes its expiry, so the record accumulates across epochs
while windows keep pending. The record ends one of three ways:

- If no successful challenge arrives before expiry, the record is deleted; the funds stay
  with the consumer.
- When the sweep executes a slash for the pair and no window remains pending for it
  afterward, the record is deleted immediately: the executed accusations were never
  disproven, so there is nothing left the escrow could be owed against. While any window is
  still pending, the record survives an execution -- the remaining accusations might yet be
  disproven and retro-paid.
- On a successful challenge, every unexpired record for that consumer is paid from the pool
  to its validator before anything else happens (see section 6) -- restoring what the false
  accusation withheld. Payment is best-effort against the pool balance for the edge where
  the consumer was stopped through an unrelated path in between.

Records are only written when the pool's *unreserved* balance -- balance minus the amounts
already escrowed against unexpired records -- covered a full epoch fee; an underfunded epoch
marks debt and writes no records, so a record is always backed by money the pool genuinely
retained beyond what it already owes. Note the pool must *hold* a full epoch fee for the
distribution to run at all, even though only the eligible validators' shares are drawn from
it. The `MsgWithdrawConsumerFeePool` depositor lock covers the
`PAUSED` phase as well as `LAUNCHED`, so escrowed funds cannot be raced out by depositors
between a challenge and its payout.

## 6. The challenge

`MsgChallengeConsumerDowntime` is permissionless. It names the accused validator, one
claimed-missed height `H`, and carries three artifacts: the consumer's signed header for
`H+1`, the canonical commit for `H` (which is block `H+1`'s `LastCommit`), and the accused
validator's consumer consensus public key. Verification:

1. Among the validator's pending slashes on this consumer -- possibly several, one per
   window -- the one whose window contains `H` exists (accepted windows are disjoint, so
   there is at most one), and its bitmap actually claims `H` was missed.
2. The header is for height `H+1` and the consumer's registered chain id, and verifies
   against the provider's IBC client for this consumer -- the same light-client verification
   the misbehaviour machinery uses.
3. The supplied commit is for height `H` and its hash equals the verified header's
   `LastCommitHash`. This is the soundness core: the commit's every signature is now sealed
   by the consumer chain itself; nothing in it can be substituted or retro-signed without
   breaking the light client.
4. The public key is self-authenticating (its address equals the accused validator's
   consumer address -- no reliance on key-assignment state, so later key rotations cannot
   break a challenge), and the commit contains that validator's signature (flag `Commit` or
   `Nil`; both prove consensus participation at `H`) which verifies against the key over the
   canonical vote bytes.

A signature that satisfies all of this proves the validator participated at a height the
consumer claimed it missed -- the report is false. Since the report's only basis was trust
in the consumer, one false bit indicts everything from that source. On success, in order:

1. All unexpired withheld fee shares for this consumer are paid back to their validators
   (before the phase flip, while the depositor withdraw-lock still holds).
2. Every pending downtime slash from this consumer is cancelled, and its current epoch
   downtime marks are cleared.
3. The consumer is paused (section 7).

A challenge against a consumer a refusal coalition has already paused, whose accusations
that pause froze rather than cancelled (see [consumer-refusal.md](consumer-refusal.md)),
does the first two and leaves the pause as it is.

A failed challenge changes nothing; transaction gas is the anti-spam. There is no challenger
reward: the challenged validator's own recovery is the incentive.

Assembling a challenge needs only a consumer full node: `/commit?height=H` returns the
canonical commit for `H`, `/commit?height=H+1` the header, `/validators` the key. The CLI
does the assembly:

```
providerd tx vaasprovider challenge-consumer-downtime <consumer-id> <validator-cons-addr> <height> \
    --consumer-rpc http://consumer-node:26657
```

## 7. The PAUSED phase

A successful challenge moves the consumer from `LAUNCHED` to `PAUSED` -- proven-corrupt
reporting is grounds for suspension, but a bug deserves a recovery path that does not force
re-registration. A confirmed light-client attack pauses the consumer the same way: a fork
proves the chain's consensus is compromised without proving who is at fault, so the provider
contains the chain and punishes nobody, and the consumer's IBC client is frozen so that no
packet proven against the fork lands any more; `MsgSubmitConsumerMisbehaviour` does both in one
transaction (see `HandleConsumerMisbehaviour`), and a client frozen through ibc-go's
`MsgUpdateClient` is caught by the provider's BeginBlock, which pauses the consumer, or, when
the consumer is already paused for a challenge or a refusal, moves that pause under the
light-client reason (discarding the accusations as a light-client pause does, and recording
the fork as known from that block for the resume's wait to count from, while the pause keeps
the time it began), so governance does not resume it into the fork. The same BeginBlock
follows a light-client pause through a client recovery: a client recovered during the pause
and frozen again by a later fork has the fork recorded as known from the block it is next
seen frozen at, the pause again keeping the time it began. A refusal coalition
reaching `RefusalPauseThreshold` pauses the consumer the same way (see
[consumer-refusal.md](consumer-refusal.md)). A challenge or light-client pause first repays
the fees withheld from accused validators: their accusations are cancelled with it and could
not be challenged any more. A refusal pause proves nothing about the accusations and freezes
them instead: pending slashes and withheld records keep their state with their clocks
stopped, a resume restarts the clocks where the pause stopped them, and a challenge proven
meanwhile discards them as above. The `vaas_consumer_paused` event names the reason. While
paused:

- No VSC packets are queued or sent; no fees are distributed; downtime evidence from the
  consumer is rejected, and the consumer drops it: downtime inside a pause is deliberately
  not punished, since the provider is not serving the consumer and the validators a
  refusal pause protects are not to be accused for it. Double-voting evidence is still
  accepted (see [equivocation-evidence.md](equivocation-evidence.md)).
- The liveness sweep skips it (the pause is not ack-silence), and the consumer side needs no
  new mechanism: its VSC clock goes stale and the existing safe mode restricts it
  automatically.
- An **auto-stop** is scheduled at `now + MaxPauseDuration`: a pause governance never
  resolves becomes `STOPPED` (then `DELETED`) like any other dead consumer. No consumer can
  be paused forever. One pause outlives the parameter: a light-client pause is not stopped
  while its fork wait (below) runs, since the resume is refused until then and the stop
  would have made the pause terminal; its auto-stop moves to the end of the wait, capped at
  one provider unbonding period after the fork became known (a declared client's wait fits
  within it).
- The consumer keeps all of its state, key assignments included -- they are what the resume
  snapshot is rebuilt from. So a paused consumer stays visible to anything asking whether a
  consumer still holds state: notably the consensus-key collision guard that runs when a
  validator is created, which would otherwise let a new validator take a consensus key
  already serving as someone's assigned key here and deliver a validator set carrying one
  address twice at resume.
- **Key assignment stays open.** A pause can last up to `MaxPauseDuration` and resolves on
  someone else's governance decision, so a validator needing to replace a compromised
  consumer key must not have to wait for it. Replacing a key here schedules the old consumer
  address for pruning rather than deleting it, since a paused consumer is exactly the one
  with downtime state in flight and both the challenge lookup and the re-submission defence
  resolve an accused address through that mapping.
- **`MsgUpdateConsumer` is refused**, unlike key assignment. An update can rewrite the
  infraction and initialization parameters the challenge was judged under, and the resume
  path replays state built from them. Resume or remove first, then update.

Two governance exits:

- **`MsgResumeConsumer`** returns it to `LAUNCHED`: cancels the auto-stop, reseeds the
  liveness clock (the consumer was rightfully silent while paused), and immediately queues
  *and sends* a full-snapshot VSC so the consumer's validator set resyncs without waiting
  for an epoch boundary. The send is enforced: if the snapshot cannot be handed to IBC the
  whole resume fails and rolls back, because reporting success while the snapshot silently
  stayed queued would let the next epoch send a diff against a set the consumer never
  received. The resume also pre-flights the IBC client: with defaults, `MaxPauseDuration`
  (45 days) exceeds the client trusting period, so a long pause with idle relayers can
  expire the client. An expired or frozen client fails the resume with instructions to
  bundle ibc-go's `MsgRecoverClient` (client substitution, already governance-gated) in the
  same proposal. Client expiry during a pause is therefore a recoverable inconvenience, not
  a death sentence -- which is why `MaxPauseDuration` is not bounded by the trusting period.
  A resume after a light-client pause also waits out the fork's evidence: a recovery keeps
  the client's pre-fork consensus states, and the conflicting headers verify against them on
  either submission path until those states age out of the trusting period, so a consumer
  resumed earlier would be paused again by the same headers. The resume is refused until one
  trusting period (plus the client's clock-drift allowance) has passed since the fork became
  known: the pause itself, the block a challenge or refusal pause was moved under the
  light-client reason at, or the block the client was next seen frozen at after a recovery
  during the pause. With a 21-day consumer unbonding period that is about 14 days, which
  AtomOne's voting period alone already covers. A `MaxPauseDuration` within the wait does
  not make the pause terminal: the auto-stop waits for the resume to become possible (see
  above). A fork at a later height is new evidence and pauses it again.
- **`MsgRemoveConsumer`** accepts a paused consumer and routes it into the ordinary
  `STOPPED -> DELETED` teardown.

Stopping or deleting a consumer cancels its in-flight downtime state (pending slashes and
epoch marks), as does a pause for a disproven or discredited source: once no epoch or
challenge window remains to resolve them against, they are cancelled outright. A refusal
pause freezes them instead. The accepted-window records and the pruned floor survive a
pause or stop -- a disproven or cancelled window must not become re-submittable, while
later disjoint windows remain submittable after a resume as usual. Full deletion erases
them along with the escrow records.

## 8. Parameters and bounds

| Parameter | Where | Bound | Default |
|---|---|---|---|
| `SignedBlocksWindow` | provider `InfractionParameters` (mirrored to consumers) | `> 0` | 600 blocks |
| `MinSignedPerWindow` | provider `InfractionParameters` (mirrored to consumers) | `(0, 1)` | `0.5` |
| `Downtime.SlashFraction` | provider `InfractionParameters` | `[0, 1]` | `0.0001` (a cap, not the slash) |
| `DowntimeGracePeriod` | provider `InfractionParameters` | `>= 0` | 7 days |
| `DowntimeChallengeWindow` | provider `InfractionParameters` | `> 0` | 7 days |
| `DowntimeEvidenceMaxAge` | provider `InfractionParameters` | `(0, DowntimeChallengeWindow]` | 3 days |
| `MaxPauseDuration` | provider module param | `> 0` | 45 days |

Every `InfractionParameters` row is governance-updatable on a running chain with
`MsgUpdateParams`, a diff of the module `Params` they are part of: only the fields the proposal
sets change, so a slash-policy change need not restate the fee or epoch settings and vice
versa, and the merged set is revalidated before it is stored. The values in force are readable
from the provider `params` query.

What an update reaches differs by parameter, which matters when governance is responding to an
incident with slashes already queued. A pending slash carries the maturity timestamp it was
stamped with at acceptance, so changing `DowntimeChallengeWindow` neither accelerates nor
delays anything already pending -- it only sizes the window for evidence accepted afterwards
(the same holds for withheld-fee-record expiries). `Downtime.SlashFraction`, by contrast, is
the cap applied when a matured entry executes, so lowering it does limit slashes already
queued, and raising it can let them execute closer to their priced amount -- never above it,
since the token amount was fixed at receipt.

`DowntimeEvidenceMaxAge <= DowntimeChallengeWindow` is enforced at validation time: were
evidence allowed to be older than the challenge window, a consumer could re-submit a window
whose previous slash had already matured while the window was still fresh enough to accept.
The sum of the two -- the *challengeable interval*, how far back a challenge may have to reach
-- must also stay below the consumer client trusting period, so the oldest challengeable header
remains light-client verifiable through the end of its challenge window. That constraint spans
both halves of the configuration, and `MsgUpdateParams` validates the merged parameters, so a
diff touching either half is checked against the stored other half. Neither half can be moved
out from under the other one proposal at a time.

That check bounds the interval by the trusting period derived from the *default* consumer
unbonding period, i.e. it constrains the parameters in the abstract, and deliberately not by
the clients that exist: a consumer adopted with a shorter trusting period would otherwise veto
a provider-wide change. The client that actually verifies a challenge bounds evidence at
acceptance instead: an accusation is rejected when the age of its window-start anchor plus
`DowntimeChallengeWindow` reaches that client's trusting period (section 3), so every
accusation the provider accepts stays challengeable, at every height of its window, for its
whole challenge window, whatever the parameters say.

## 9. Operator guidance

- **Retain blocks.** A challenger must produce the commit for a claimed-missed height. The
  oldest one a live accusation can name is `DowntimeEvidenceMaxAge + DowntimeChallengeWindow`
  in the past, plus the window's own `SignedBlocksWindow` blocks: evidence is accepted only
  while its window end is within `DowntimeEvidenceMaxAge` of now, measured against an anchor
  that never understates that age (section 3); the slash then waits out
  `DowntimeChallengeWindow`; and the window's first height sits `SignedBlocksWindow` blocks
  below its end. At defaults that is 10 days plus one window (600 blocks, about an hour).
  Validators should configure consumer-node retention (`min-retain-blocks`, pruning) to keep
  at least that span.
- **Watch the acceptance events.** An accepted evidence packet emits
  `vaas_pending_downtime_slash` with the claimed window, bitmap, priced `slash_tokens`, and
  `matures_at`; execution emits `vaas_execute_consumer_chain_slash`, a discarded entry
  `vaas_downtime_slash_dropped` (with a `reason`), and a won challenge
  `vaas_downtime_challenge_succeeded` plus one `vaas_withheld_fee_paid` per repaid record.
  On the consumer side, `vaas_consumer_evidence_request` marks each packet sent and
  `vaas_consumer_evidence_rejected` a packet the provider refused. See
  [events-reference.md](events-reference.md). The pending-slash and withheld-fee-record
  queries (`pending-downtime-slashes`, `withheld-fee-records`) show everything currently at
  stake; see [queries-reference.md](queries-reference.md). A validator that was online
  should challenge well inside the window.
- **Keep clients fresh during pauses.** Relayers have no packet traffic on a paused
  consumer; updating the clients anyway avoids the `MsgRecoverClient` step at resume time.
- **Read `cannot anchor downtime evidence window` as client coverage, not validator
  behavior.** The provider rejected an accusation because it could not bracket the window end
  between two stored consensus states for that consumer's client -- normally because no state
  sits at or below the window end, the states around it having expired and been pruned, or
  relaying having been idle across the window. Nothing is at stake for the accused validator:
  the packet was refused with an error acknowledgement, so no slash was ever queued. The
  remedy is on the relaying side: a client that takes at least one update per evidence window
  brackets every window. A sparse client also drags the anchor down toward its last stored
  state, spending part of the `DowntimeEvidenceMaxAge` budget and possibly rejecting otherwise
  fresh evidence as too old; the effect is bounded by the client's update interval, which is
  one epoch while packets are flowing -- negligible against the 3-day default.

## 10. Trust boundaries

**Defended against**

- A consumer (buggy or malicious code, or captured block production) forging missed-block
  reports: every claimed height is falsifiable, the slash waits out the challenge window,
  and one disproven bit cancels all pending punishment and pauses the consumer.
- A validator retro-signing votes to fake liveness: a bare signature cannot enter the
  chain-sealed `LastCommit` after the fact.
- Re-submission of an already accepted window (even after its slash executed), overlapping
  windows, and evidence about windows too old to challenge.
- VSC-shaped packets from a chain that is not the provider: inbound VAAS packets must carry
  the provider application's source port, and the consumer accepts them only over the
  pinned provider client, whose tracked chain id `MsgSetProviderClient` checked, when it was
  pinned, against the provider chain id seeded at genesis from the provider-authored client
  state. See [consumer-liveness.md](consumer-liveness.md) for the delivery model.
- An attacker chain reusing the provider's exact chain-id string. No forged light-client
  history is needed for this -- IBC attaches no meaning to chain-id uniqueness, so a chain
  that simply reports the provider's chain id passes the chain-id check while carrying a
  different validator set. What stops it is that the provider client is never inferred from
  traffic at all: a new consumer starts with no provider client pinned and rejects every VSC
  packet until the owner seeded into the consumer params (or governance) pins the
  relayer-created client explicitly with `MsgSetProviderClient`, exactly once. Were the pin
  ever movable by an incoming packet, such a packet would redirect every downtime evidence
  packet to a chain that discards them, and a large `valset_update_id` in the same packet
  would strand the real provider below the dedup watermark for good. Recovering an expired
  or frozen pin is a governance `MsgRecoverClient`, which substitutes fresh client state
  under the same client id and leaves the pin intact -- the client id is identity here (the
  photon fee denom derives from it, and the provider keys downtime state by its own client
  ids), which is why no path replaces a pin with a different client.

**Out of scope**

- Collusion of 2/3+ of the consumer's voting power to seal a forged `LastCommit`. That is a
  light client attack by the provider's own validator set, detected and punished by the
  existing misbehaviour machinery.
- Sustained sub-threshold missing (a validator that signs just over `MinSignedPerWindow` of
  every window keeps full fees). The SLA is per-window by construction; burst misses aligned
  across a window boundary can total up to `2 * maxMissed` without triggering -- accepted,
  since a sliding window has the same sustained-miss blindness and cannot be used without
  jail semantics.
