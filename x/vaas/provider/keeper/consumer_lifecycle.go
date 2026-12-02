package keeper

import (
	"context"
	"errors"
	"fmt"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	commitmenttypes "github.com/cosmos/ibc-go/v10/modules/core/23-commitment/types"
	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"
	ibctmtypes "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"

	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/allinbits/vaas/x/vaas/provider/types"
	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

// PrepareConsumerForLaunch prepares to move the launch of a consumer chain from the previous spawn time to spawn time.
// Previous spawn time can correspond to its zero value if the validator was not previously set for launch.
func (k Keeper) PrepareConsumerForLaunch(ctx sdk.Context, consumerId uint64, previousSpawnTime, spawnTime time.Time) error {
	if !previousSpawnTime.IsZero() {
		// if this is not the first initialization and hence `previousSpawnTime` does not contain the zero value of `Time`
		// remove the consumer id from the previous spawn time
		err := k.RemoveConsumerToBeLaunched(ctx, consumerId, previousSpawnTime)
		if err != nil {
			return err
		}
	}
	return k.AppendConsumerToBeLaunched(ctx, consumerId, spawnTime)
}

// InitializeConsumer tries to move a consumer with `consumerId` to the initialized phase.
// If successful, it returns the spawn time and true.
func (k Keeper) InitializeConsumer(ctx sdk.Context, consumerId uint64) (time.Time, bool) {
	// a chain needs to be in the registered or initialized phase
	phase := k.GetConsumerPhase(ctx, consumerId)
	if phase != types.CONSUMER_PHASE_REGISTERED && phase != types.CONSUMER_PHASE_INITIALIZED {
		return time.Time{}, false
	}

	initializationParameters, err := k.GetConsumerInitializationParameters(ctx, consumerId)
	if err != nil {
		return time.Time{}, false
	}

	// the spawn time needs to be positive
	if initializationParameters.SpawnTime.IsZero() {
		return time.Time{}, false
	}

	k.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_INITIALIZED)

	return initializationParameters.SpawnTime, true
}

// BeginBlockLaunchConsumers launches initialized consumers chains for which the spawn time has passed
func (k Keeper) BeginBlockLaunchConsumers(ctx sdk.Context) error {
	bondedValidators := []stakingtypes.Validator{}

	consumerIds, err := k.ConsumeIdsFromTimeQueue(
		ctx,
		k.SpawnTimeToConsumerIds,
		k.GetConsumersToBeLaunched,
		k.DeleteAllConsumersToBeLaunched,
		k.AppendConsumerToBeLaunched,
		200,
	)
	if err != nil {
		return errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState, "getting consumers ready to laumch: %s", err.Error())
	}
	if len(consumerIds) > 0 {
		// get the bonded validators from the staking module
		bondedValidators, err = k.GetLastBondedValidators(ctx)
		if err != nil {
			return fmt.Errorf("getting last bonded validators: %w", err)
		}
	}

	for _, consumerId := range consumerIds {
		cachedCtx, writeFn := ctx.CacheContext()
		err = k.LaunchConsumer(cachedCtx, bondedValidators, consumerId)
		if err != nil {
			ctx.Logger().Error("could not launch chain",
				"consumerId", consumerId,
				"error", err)

			// reset spawn time to zero so that owner can try again later
			initializationRecord, err := k.GetConsumerInitializationParameters(ctx, consumerId)
			if err != nil {
				return errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState,
					"getting initialization parameters, consumerId(%d): %s", consumerId, err.Error())
			}
			initializationRecord.SpawnTime = time.Time{}
			err = k.SetConsumerInitializationParameters(ctx, consumerId, initializationRecord)
			if err != nil {
				return fmt.Errorf("setting consumer initialization parameters, consumerId(%d): %w", consumerId, err)
			}
			// also set the phase to registered
			k.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_REGISTERED)

			continue
		}

		writeFn()
	}
	return nil
}

// ConsumeIdsFromTimeQueue returns from a time queue the consumer ids for which the associated time passed.
// The number of ids return is limited to 'limit'. The ids returned are removed from the time queue.
func (k Keeper) ConsumeIdsFromTimeQueue(
	ctx sdk.Context,
	timeQueue collections.Map[[]byte, types.ConsumerIds],
	getIds func(context.Context, time.Time) (types.ConsumerIds, error),
	deleteAllIds func(context.Context, time.Time),
	appendId func(context.Context, uint64, time.Time) error,
	limit int,
) ([]uint64, error) {
	result := []uint64{}
	nextTime := []uint64{}
	timestampsToDelete := []time.Time{}

	iter, err := timeQueue.Iterate(ctx, nil)
	if err != nil {
		return result, fmt.Errorf("iterating time queue: %w", err)
	}
	defer iter.Close()

	for ; iter.Valid(); iter.Next() {
		if len(result) >= limit {
			break
		}

		kv, err := iter.KeyValue()
		if err != nil {
			return result, fmt.Errorf("getting key-value from iterator: %w", err)
		}

		ts, err := bytesToTime(kv.Key)
		if err != nil {
			return result, fmt.Errorf("parsing time from key: %w", err)
		}
		if ts.After(ctx.BlockTime()) {
			break
		}

		consumerIds, err := getIds(ctx, ts)
		if err != nil {
			return result,
				fmt.Errorf("getting consumers ids, ts(%s): %w", ts.String(), err)
		}

		timestampsToDelete = append(timestampsToDelete, ts)

		availableSlots := limit - len(result)
		if availableSlots >= len(consumerIds.Ids) {
			// consumer all the ids
			result = append(result, consumerIds.Ids...)
		} else {
			// consume only availableSlots
			result = append(result, consumerIds.Ids[:availableSlots]...)
			// and leave the others for next time
			nextTime = consumerIds.Ids[availableSlots:]
			break
		}
	}

	// remove consumers to prevent handling them twice
	for i, ts := range timestampsToDelete {
		deleteAllIds(ctx, ts)
		if i == len(timestampsToDelete)-1 {
			// for the last ts consumed, store back the ids for later
			for _, consumerId := range nextTime {
				err := appendId(ctx, consumerId, ts)
				if err != nil {
					return result,
						fmt.Errorf("failed to append consumer id, consumerId(%d), ts(%s): %w",
							consumerId, ts.String(), err)
				}
			}
		}
	}

	return result, nil
}

// LaunchConsumer launches the chain with the provided consumer id by creating the consumer genesis file.
// No IBC client is created here: a relayer creates one and the owner declares it (SetConsumerClient).
func (k Keeper) LaunchConsumer(
	ctx sdk.Context,
	bondedValidators []stakingtypes.Validator,
	consumerId uint64,
) error {
	initializationRecord, err := k.GetConsumerInitializationParameters(ctx, consumerId)
	if err != nil {
		return fmt.Errorf("getting initialization parameters, consumerId(%d): %w", consumerId, err)
	}

	// compute consumer initial validator set (all validators validate all consumers)
	initialValUpdates, err := k.ComputeConsumerNextValSet(ctx, bondedValidators, consumerId, []types.ConsensusValidator{}, false)
	if err != nil {
		return fmt.Errorf("computing consumer next validator set, consumerId(%d): %w", consumerId, err)
	}

	if len(initialValUpdates) == 0 {
		return fmt.Errorf("cannot launch consumer with no consumer validator, consumerId(%d)", consumerId)
	}

	// create consumer genesis
	genesisState, err := k.MakeConsumerGenesis(ctx, consumerId, initialValUpdates)
	if err != nil {
		return fmt.Errorf("creating consumer genesis state, consumerId(%d): %w", consumerId, err)
	}
	err = k.SetConsumerGenesis(ctx, consumerId, genesisState)
	if err != nil {
		return fmt.Errorf("setting consumer genesis state, consumerId(%d): %w", consumerId, err)
	}

	k.SetEquivocationEvidenceMinHeight(ctx, consumerId, initializationRecord.InitialHeight.RevisionHeight)

	k.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_LAUNCHED)
	if err := k.SetConsumerLastAckTime(ctx, consumerId, ctx.BlockTime()); err != nil {
		return err
	}

	k.Logger(ctx).Info("consumer successfully launched",
		"consumerId", consumerId,
		"valset size", len(initialValUpdates),
	)

	return nil
}

// MakeConsumerGenesis returns the created consumer genesis state for consumer chain `consumerId`,
// as well as the validator hash of the initial validator set of the consumer chain
func (k Keeper) MakeConsumerGenesis(
	ctx sdk.Context,
	consumerId uint64,
	initialValidatorUpdates []abci.ValidatorUpdate,
) (gen vaastypes.ConsumerGenesisState, err error) {
	initializationRecord, err := k.GetConsumerInitializationParameters(ctx, consumerId)
	if err != nil {
		return gen, errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState,
			"getting initialization parameters, consumerId(%d): %s", consumerId, err.Error())
	}
	// Create consumer genesis params
	consumerGenesisParams := vaastypes.NewConsumerParams(
		initializationRecord.VaasTimeoutPeriod,
		initializationRecord.HistoricalEntries,
		initializationRecord.UnbondingPeriod,
		initializationRecord.SafeModeThreshold,
	)
	// Downtime detection params are provider-owned: seed genesis with the
	// current values so the consumer starts in sync; later changes are
	// distributed via VSC packets.
	downtimeParams := k.CurrentDowntimeParams(ctx)
	consumerGenesisParams.SignedBlocksWindow = downtimeParams.SignedBlocksWindow
	consumerGenesisParams.MinSignedPerWindow = downtimeParams.MinSignedPerWindow

	// Seed the consumer-side pin authority: the registered owner is the account
	// allowed to submit MsgSetProviderClient on the consumer at bootstrap (the
	// consumer's governance authority always may). Rendered under the
	// provider's bech32 prefix; the consumer compares decoded address bytes.
	if owner, err := k.GetConsumerOwnerAddress(ctx, consumerId); err == nil {
		consumerGenesisParams.OwnerAddress = owner
	}

	providerUnbondingPeriod, err := k.stakingKeeper.UnbondingTime(ctx)
	if err != nil {
		return gen, errorsmod.Wrapf(types.ErrNoUnbondingTime, "unbonding time not found: %s", err)
	}
	height := clienttypes.GetSelfHeight(ctx)

	clientState := k.GetTemplateClient(ctx)
	clientState.ChainId = ctx.ChainID()
	clientState.LatestHeight = height
	trustPeriod, err := vaastypes.CalculateTrustPeriod(providerUnbondingPeriod, k.GetTrustingPeriodFraction(ctx))
	if err != nil {
		return gen, errorsmod.Wrapf(sdkerrors.ErrInvalidHeight, "error %s calculating trusting_period for: %s", err, height)
	}
	clientState.TrustingPeriod = trustPeriod
	clientState.UnbondingPeriod = providerUnbondingPeriod

	consState, err := k.getSelfConsensusState(ctx, height)
	if err != nil {
		return gen, errorsmod.Wrapf(clienttypes.ErrConsensusStateNotFound, "error %s getting self consensus state for: %s", err, height)
	}

	gen = *vaastypes.NewInitialConsumerGenesisState(
		clientState,
		consState,
		initialValidatorUpdates,
		consumerGenesisParams,
	)

	return gen, nil
}

// This is copied from the client keeper in ibc v8, since this function was removed in ibc v9
func (k Keeper) getSelfConsensusState(ctx sdk.Context, height clienttypes.Height) (*ibctmtypes.ConsensusState, error) {
	// check that height revision matches chainID revision
	revision := clienttypes.ParseChainID(ctx.ChainID())
	if revision != height.GetRevisionNumber() {
		return nil, errorsmod.Wrapf(clienttypes.ErrInvalidHeight, "chainID revision number does not match height revision number: expected %d, got %d", revision, height.GetRevisionNumber())
	}
	histInfo, err := k.stakingKeeper.GetHistoricalInfo(ctx, int64(height.RevisionHeight))
	if err != nil {
		return nil, errorsmod.Wrapf(err, "height %d", height.RevisionHeight)
	}

	consensusState := &ibctmtypes.ConsensusState{
		Timestamp:          histInfo.Header.Time,
		Root:               commitmenttypes.NewMerkleRoot(histInfo.Header.GetAppHash()),
		NextValidatorsHash: histInfo.Header.NextValidatorsHash,
	}
	return consensusState, nil
}

// StopAndPrepareForConsumerRemoval sets the phase of the chain to stopped and prepares to get the state of the
// chain removed after unbonding period elapses
func (k Keeper) StopAndPrepareForConsumerRemoval(ctx sdk.Context, consumerId uint64) error {
	// The phase of the chain is immediately set to stopped, albeit its state is removed later (see below).
	// Setting the phase here helps in not considering this chain when we look at launched chains (e.g., in `QueueVSCPackets)
	k.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_STOPPED)

	// A stopped chain generates no further evidence or epoch fee distributions
	// to weigh pending downtime state against, so cancel it outright rather
	// than leave it to expire on its own.
	if err := k.CancelConsumerDowntimeState(ctx, consumerId); err != nil {
		return fmt.Errorf("cancelling downtime state for consumer %d: %w", consumerId, err)
	}
	// A stopped consumer can no longer be challenged (see
	// HandleChallengeConsumerDowntime), so the fee shares withheld from its
	// accused validators can never be claimed: drop the records, which would
	// otherwise keep reserving, until they expired, an escrow nothing can pay
	// out against depositor withdrawals while the owner's sweep ignores it
	// (see WithdrawShares and SweepConsumerFeePoolDenom). The funds never left
	// the pool and stay with its share-holders.
	if err := k.WithheldFeeRecords.Clear(ctx, collections.NewPrefixedPairRange[uint64, []byte](consumerId)); err != nil {
		return fmt.Errorf("clearing withheld fee records for consumer %d: %w", consumerId, err)
	}

	// Clear any pending pause auto-stop schedule: this chain is stopping now,
	// via this call, so there is nothing left to auto-stop later. A no-op
	// when the chain was never paused, which is the common case (e.g. the
	// liveness sweep stopping a launched consumer). CancelConsumerPauseExpiration
	// removes both the per-consumer entry and its id from the
	// pause-expiration time bucket, so no stale bucket entry survives removal.
	if err := k.CancelConsumerPauseExpiration(ctx, consumerId); err != nil {
		return fmt.Errorf("cancelling pause-expiration schedule for consumer %d: %w", consumerId, err)
	}
	// A stopped consumer is paused for no reason any more; a no-op unless it
	// was paused.
	k.DeleteConsumerPauseReason(ctx, consumerId)
	k.DeleteConsumerPausedAt(ctx, consumerId)
	k.DeleteConsumerForkKnownAt(ctx, consumerId)
	k.DeleteConsumerClientRecoveredSinceFork(ctx, consumerId)

	// state of this chain is removed once UnbondingPeriod elapses
	unbondingPeriod, err := k.stakingKeeper.UnbondingTime(ctx)
	if err != nil {
		return err
	}
	removalTime := ctx.BlockTime().Add(unbondingPeriod)

	if err := k.SetConsumerRemovalTime(ctx, consumerId, removalTime); err != nil {
		return fmt.Errorf("cannot set removal time (%s): %s", removalTime.String(), err.Error())
	}
	if err := k.AppendConsumerToBeRemoved(ctx, consumerId, removalTime); err != nil {
		return errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState, "cannot set consumer to be removed: %s", err.Error())
	}

	return nil
}

// PauseConsumerChain transitions a launched consumer chain into
// CONSUMER_PHASE_PAUSED when the provider must stop serving it, for the
// given reason: a successful downtime challenge (see
// HandleChallengeConsumerDowntime), a confirmed light-client attack (see
// containLightClientAttack) or a refusal coalition reaching the
// RefusalPauseThreshold (see EvaluateConsumerRefusals).
//
// A won challenge proved the consumer's accusations wrong, and a forked
// chain's accusations are no more trustworthy than its headers, so those two
// pauses discard them (DiscardConsumerAccusations): the fees withheld from
// the accused validators are repaid first, before the phase flips, since the
// accused could no longer challenge once their accusations are gone, then
// every pending downtime slash and this epoch's downtime marks for the
// consumer are cancelled. The refusal pause proves nothing about the
// accusations and freezes them instead: they stay as they are, their
// maturities and expiries are measured against the moment the pause began
// for as long as it lasts (see consumerClock), and a resume moves them
// forward by the length of the pause (thawConsumerAccusations). Discarding
// them here would hand a coalition
// with pending accusations an exemption: refuse, pause, withdraw, resume. A
// challenge proven during the pause discards them like one proven before
// it, and a lapsed pause stops the consumer, which cancels them like every
// stop.
//
// The reason is kept for the duration of the pause (a resume reads it) and
// named on the consumer_paused event. A paused consumer is excluded from VSC
// packet queuing (QueueVSCPackets iterates GetAllLaunchedConsumerIds), fee
// distribution, and evidence handling -- all of which require phase LAUNCHED.
//
// The pause is not indefinite: an auto-stop is scheduled at
// now + MaxPauseDuration via the pause-expiration queue consumed by
// BeginBlockAutoStopPausedConsumers, which calls StopAndPrepareForConsumerRemoval
// -- not DeleteConsumerChain -- since DeleteConsumerChain requires phase
// STOPPED and would reject a still-PAUSED consumer. This guarantees an
// unresolved pause deterministically becomes STOPPED-then-DELETED rather than
// stranding the consumer in PAUSED forever.
func (k Keeper) PauseConsumerChain(ctx sdk.Context, consumerId uint64, reason types.PauseReason) error {
	if reason == types.PAUSE_REASON_UNSPECIFIED {
		return fmt.Errorf("cannot pause consumer %d without a reason", consumerId)
	}
	phase := k.GetConsumerPhase(ctx, consumerId)
	if phase != types.CONSUMER_PHASE_LAUNCHED {
		return errorsmod.Wrapf(types.ErrInvalidPhase,
			"cannot pause consumer %d: expected phase launched, got %s", consumerId, phase)
	}

	if reason != types.PAUSE_REASON_REFUSAL_THRESHOLD {
		if err := k.DiscardConsumerAccusations(ctx, consumerId); err != nil {
			return err
		}
	}

	k.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_PAUSED)
	if err := k.SetConsumerPauseReason(ctx, consumerId, reason); err != nil {
		return fmt.Errorf("recording pause reason for consumer %d: %w", consumerId, err)
	}
	if err := k.SetConsumerPausedAt(ctx, consumerId, ctx.BlockTime()); err != nil {
		return fmt.Errorf("recording pause time for consumer %d: %w", consumerId, err)
	}
	if reason == types.PAUSE_REASON_LIGHT_CLIENT_ATTACK {
		if err := k.SetConsumerForkKnownAt(ctx, consumerId, ctx.BlockTime()); err != nil {
			return fmt.Errorf("recording fork time for consumer %d: %w", consumerId, err)
		}
	}

	autoStopTime := ctx.BlockTime().Add(k.GetMaxPauseDuration(ctx))
	if err := k.SetConsumerPauseExpirationTime(ctx, consumerId, autoStopTime); err != nil {
		return fmt.Errorf("setting pause expiration time for consumer %d: %w", consumerId, err)
	}
	if err := k.AppendConsumerToBeAutoStopped(ctx, consumerId, autoStopTime); err != nil {
		return errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState,
			"cannot schedule auto-stop for consumer %d: %s", consumerId, err.Error())
	}

	// The pause freezes the consumer's pending equivocation punishments (see
	// SweepPendingEquivocationPunishments); keep their validators jailed for
	// as long as the pause can last.
	k.refreshPendingEquivocationJailsForConsumer(ctx, consumerId)

	ctx.EventManager().EmitEvent(sdk.NewEvent(
		vaastypes.EventTypeConsumerPaused,
		sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
		sdk.NewAttribute(types.AttributeConsumerId, fmt.Sprintf("%d", consumerId)),
		sdk.NewAttribute(types.AttributePauseReason, reason.String()),
	))

	return nil
}

// DiscardConsumerAccusations voids the consumer's downtime accusations once
// they can no longer be trusted: the fees withheld from the accused
// validators are repaid (PayWithheldFees), then every pending downtime slash
// and this epoch's downtime marks for the consumer are cancelled
// (CancelConsumerDowntimeState). Called by the pauses that disprove or
// discredit the accusations, and by a challenge proven while the consumer
// sits in a refusal pause, which froze them instead.
func (k Keeper) DiscardConsumerAccusations(ctx sdk.Context, consumerId uint64) error {
	if err := k.PayWithheldFees(ctx, consumerId); err != nil {
		return fmt.Errorf("repaying withheld fees for consumer %d: %w", consumerId, err)
	}
	if err := k.CancelConsumerDowntimeState(ctx, consumerId); err != nil {
		return fmt.Errorf("cancelling downtime state for consumer %d: %w", consumerId, err)
	}
	return nil
}

// thawConsumerAccusations moves the consumer's accusations forward by the
// length of the pause that froze them, which began at pausedAt: every pending
// downtime slash matures, every withheld fee record expires, and every
// pending equivocation punishment executes, as long after the resume as it
// would have after the pause. Two kinds of equivocation entry are not moved.
// Those of a validator tombstoned meanwhile (by provider-native evidence,
// say) are dropped and their holds released, since nothing more can be taken
// from it and moving them would only keep its delegators' unbonding
// operations on hold for the pause's length more. Those that had matured
// before the pause began stay where they are, for the next sweep to decide
// as it would have (executing them, or dropping them as ones that kept
// failing) instead of retrying them for the pause's length on top. Only a
// refusal pause freezes the downtime accusations (see PauseConsumerChain);
// every pause freezes the pending equivocation punishments (see
// SweepPendingEquivocationPunishments). The jails behind the punishments are
// refreshed by the caller once the consumer is launched again, since the
// horizon of a paused consumer's entries is the pause's expiration.
func (k Keeper) thawConsumerAccusations(ctx sdk.Context, consumerId uint64, pausedAt time.Time) error {
	pausedFor := ctx.BlockTime().Sub(pausedAt)

	var slashKeys []collections.Triple[uint64, []byte, int64]
	var slashes []types.PendingDowntimeSlash
	if err := k.PendingDowntimeSlashes.Walk(ctx, collections.NewPrefixedTripleRange[uint64, []byte, int64](consumerId), func(key collections.Triple[uint64, []byte, int64], entry types.PendingDowntimeSlash) (bool, error) {
		slashKeys = append(slashKeys, key)
		slashes = append(slashes, entry)
		return false, nil
	}); err != nil {
		return fmt.Errorf("reading the pending downtime slashes of consumer %d: %w", consumerId, err)
	}
	for i, key := range slashKeys {
		slashes[i].MaturesAt = slashes[i].MaturesAt.Add(pausedFor)
		if err := k.PendingDowntimeSlashes.Set(ctx, key, slashes[i]); err != nil {
			return fmt.Errorf("moving a pending downtime slash of consumer %d past its pause: %w", consumerId, err)
		}
	}

	var recordKeys []collections.Pair[uint64, []byte]
	var records []types.WithheldFeeRecord
	if err := k.WithheldFeeRecords.Walk(ctx, collections.NewPrefixedPairRange[uint64, []byte](consumerId), func(key collections.Pair[uint64, []byte], record types.WithheldFeeRecord) (bool, error) {
		recordKeys = append(recordKeys, key)
		records = append(records, record)
		return false, nil
	}); err != nil {
		return fmt.Errorf("reading the withheld fee records of consumer %d: %w", consumerId, err)
	}
	for i, key := range recordKeys {
		records[i].ExpiresAt = records[i].ExpiresAt.Add(pausedFor)
		if err := k.WithheldFeeRecords.Set(ctx, key, records[i]); err != nil {
			return fmt.Errorf("moving a withheld fee record of consumer %d past its pause: %w", consumerId, err)
		}
	}

	return k.thawPendingEquivocationPunishments(ctx, consumerId, pausedAt)
}

// thawPendingEquivocationPunishments moves the consumer's frozen pending
// equivocation punishments forward by the length of the pause that began at
// pausedAt, with the two exceptions thawConsumerAccusations describes. A
// resume calls it; so does a pause that lapses into a stop, so an entry runs
// from the stop with the delay it had left when the pause froze it (one full
// delay for an entry queued during the pause) instead of being due at once.
func (k Keeper) thawPendingEquivocationPunishments(ctx sdk.Context, consumerId uint64, pausedAt time.Time) error {
	pausedFor := ctx.BlockTime().Sub(pausedAt)

	var punishmentKeys []collections.Triple[uint64, []byte, int64]
	var punishments []types.PendingEquivocationPunishment
	if err := k.PendingEquivocationPunishments.Walk(ctx, collections.NewPrefixedTripleRange[uint64, []byte, int64](consumerId), func(key collections.Triple[uint64, []byte, int64], entry types.PendingEquivocationPunishment) (bool, error) {
		punishmentKeys = append(punishmentKeys, key)
		punishments = append(punishments, entry)
		return false, nil
	}); err != nil {
		return fmt.Errorf("reading the pending equivocation punishments of consumer %d: %w", consumerId, err)
	}
	tombstoned := map[string]bool{}
	for i, key := range punishmentKeys {
		consAddr := sdk.ConsAddress(key.K2())
		if _, checked := tombstoned[string(consAddr)]; !checked {
			tombstoned[string(consAddr)] = k.slashingKeeper.IsTombstoned(ctx, consAddr)
			if tombstoned[string(consAddr)] {
				k.dropEntriesOfTombstonedValidator(ctx, consAddr)
			}
		}
		if tombstoned[string(consAddr)] || !punishments[i].ExecutesAt.After(pausedAt) {
			continue
		}
		punishments[i].ExecutesAt = punishments[i].ExecutesAt.Add(pausedFor)
		if err := k.PendingEquivocationPunishments.Set(ctx, key, punishments[i]); err != nil {
			return fmt.Errorf("moving a pending equivocation punishment of consumer %d past its pause: %w", consumerId, err)
		}
	}
	return nil
}

// forkWait reports when the fork of consumerId, paused for a light-client
// attack, became known, and how long its evidence stays verifiable against
// clientId from then: one trusting period plus the client's clock-drift
// allowance, capped at one provider unbonding period, since the client's
// values are set by whoever created it and no pause waits longer than that
// (a declared client fits within it, see SetConsumerClient; one substituted
// by governance may not). A resume is refused until the wait has run (see
// forkEvidenceExpired) and the auto-stop of the pause waits for it (see
// BeginBlockAutoStopPausedConsumers).
func (k Keeper) forkWait(ctx sdk.Context, consumerId uint64, clientId string) (time.Time, time.Duration, error) {
	forkKnownAt, err := k.GetConsumerForkKnownAt(ctx, consumerId)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("reading fork time for consumer %d: %w", consumerId, err)
	}
	clientState, found := k.clientKeeper.GetClientState(ctx, clientId)
	if !found {
		return time.Time{}, 0, errorsmod.Wrapf(types.ErrInvalidConsumerClient, "client %s of consumer %d has no client state", clientId, consumerId)
	}
	tmClientState, ok := clientState.(*ibctmtypes.ClientState)
	if !ok {
		return time.Time{}, 0, errorsmod.Wrapf(types.ErrInvalidConsumerClient, "client %s of consumer %d is not a tendermint client", clientId, consumerId)
	}
	providerUnbonding, err := k.stakingKeeper.UnbondingTime(ctx)
	if err != nil {
		return time.Time{}, 0, errorsmod.Wrapf(types.ErrNoUnbondingTime, "unbonding time not found: %s", err)
	}
	return forkKnownAt, clientForkWaitWithin(tmClientState, providerUnbonding), nil
}

// clientForkWaitExceeds reports whether the client's trusting period plus its
// clock-drift allowance is longer than limit. The parts are compared before
// they are added, so values near the range of a duration cannot wrap the sum.
func clientForkWaitExceeds(clientState *ibctmtypes.ClientState, limit time.Duration) bool {
	return clientState.TrustingPeriod > limit || clientState.MaxClockDrift > limit-clientState.TrustingPeriod
}

// clientForkWaitWithin is the client's trusting period plus its clock-drift
// allowance, or limit when the sum would exceed it (see
// clientForkWaitExceeds).
func clientForkWaitWithin(clientState *ibctmtypes.ClientState, limit time.Duration) time.Duration {
	if clientForkWaitExceeds(clientState, limit) {
		return limit
	}
	return clientState.TrustingPeriod + clientState.MaxClockDrift
}

// forkEvidenceExpired reports, as an error, that the provider learned of
// consumerId's fork less than its fork wait ago (see forkWait), so the fork's
// evidence can still be verified against the client and would pause the
// consumer again on resume. See ResumeConsumerChain.
func (k Keeper) forkEvidenceExpired(ctx sdk.Context, consumerId uint64, clientId string) error {
	forkKnownAt, wait, err := k.forkWait(ctx, consumerId, clientId)
	if err != nil {
		return err
	}
	resumableAt := forkKnownAt.Add(wait)
	if ctx.BlockTime().Before(resumableAt) {
		return errorsmod.Wrapf(types.ErrForkEvidenceStillVerifiable,
			"consumer %d was found forked at %s and its fork's evidence stays verifiable for one client trusting period (%s with the clock-drift allowance, capped at the provider unbonding period); resume at or after %s",
			consumerId, forkKnownAt.UTC().Format(time.RFC3339), wait, resumableAt.UTC().Format(time.RFC3339))
	}
	return nil
}

// lightClientPauseResumableAt is when the resume of consumerId, paused for a
// light-client attack, stops being refused for the fork's evidence (see
// forkWait). False when the consumer has no declared client or its client
// state cannot be read: there is no wait to measure then.
func (k Keeper) lightClientPauseResumableAt(ctx sdk.Context, consumerId uint64) (time.Time, bool) {
	clientId, found := k.GetConsumerClientId(ctx, consumerId)
	if !found {
		return time.Time{}, false
	}
	forkKnownAt, wait, err := k.forkWait(ctx, consumerId, clientId)
	if err != nil {
		return time.Time{}, false
	}
	return forkKnownAt.Add(wait), true
}

// PauseConsumersWithFrozenClients pauses, under the light-client reason,
// every launched consumer whose IBC client is Frozen, and moves a consumer
// already paused for a downtime challenge or a refusal under that reason
// when its client freezes during the pause. A tendermint client freezes only
// on verified misbehaviour, and a relayer or watcher reports it through
// MsgUpdateClient, which the provider never sees, so this BeginBlock mirror
// is what contains a fork reported the standard way; the VAAS message
// (HandleConsumerMisbehaviour) freezes and pauses in one transaction and adds
// the attribution, but nothing requires anyone to use it. Without the mirror
// a frozen client leaves a launched consumer launched with every VSC send
// refused, until the liveness sweep stops it for good instead of pausing it
// for governance, and a fork reported during another pause goes unseen: a
// recover-and-resume proposal would then land the consumer back in LAUNCHED
// only for the same headers to pause it again, now under the light-client
// reason and its trusting-period wait, one governance round late (see
// escalatePauseToLightClientAttack). A consumer already paused for a
// light-client attack is followed through a recovery and a later fork
// instead (see trackForkDuringLightClientPause). A pause that fails is
// logged and retried next block; nothing here may halt the chain.
func (k Keeper) PauseConsumersWithFrozenClients(ctx sdk.Context) {
	for _, consumerId := range k.GetAllConsumerIds(ctx) {
		phase := k.GetConsumerPhase(ctx, consumerId)
		if phase != types.CONSUMER_PHASE_LAUNCHED && phase != types.CONSUMER_PHASE_PAUSED {
			continue
		}
		clientId, found := k.GetConsumerClientId(ctx, consumerId)
		if !found {
			continue
		}
		status := k.clientKeeper.GetClientStatus(ctx, clientId)
		if phase == types.CONSUMER_PHASE_PAUSED && k.GetConsumerPauseReason(ctx, consumerId) == types.PAUSE_REASON_LIGHT_CLIENT_ATTACK {
			k.trackForkDuringLightClientPause(ctx, consumerId, clientId, status)
			continue
		}
		if status != ibcexported.Frozen {
			continue
		}
		var err error
		if phase == types.CONSUMER_PHASE_PAUSED {
			err = k.escalatePauseToLightClientAttack(ctx, consumerId)
		} else {
			err = k.PauseConsumerChain(ctx, consumerId, types.PAUSE_REASON_LIGHT_CLIENT_ATTACK)
		}
		if err != nil {
			k.Logger(ctx).Error("consumer client is frozen but the consumer could not be paused for it; retrying next block",
				"consumerId", consumerId, "clientId", clientId, "err", err.Error())
			continue
		}
		k.Logger(ctx).Info("consumer client frozen by verified misbehaviour: consumer paused pending a governance decision",
			"consumerId", consumerId, "clientId", clientId)
	}
}

// trackForkDuringLightClientPause follows the client of a consumer paused
// for a light-client attack. The client is Frozen from the pause on and stays
// so until governance recovers it (ibc-go's MsgRecoverClient), which it may
// do before the resume; seen Active, the recovery is noted. Seen Frozen
// after that, the client was forked again, by headers the recovered client
// verified, and the fork is recorded as known from this block: the resume's
// wait counts from the latest fork (see ResumeConsumerChain), or a resume
// due by the first one would land the consumer in the second. The pause
// keeps its start and the auto-stop it scheduled stands. A write that fails
// is logged and retried next block.
func (k Keeper) trackForkDuringLightClientPause(ctx sdk.Context, consumerId uint64, clientId string, status ibcexported.Status) {
	recovered, err := k.IsConsumerClientRecoveredSinceFork(ctx, consumerId)
	if err != nil {
		k.Logger(ctx).Error("cannot read whether a paused consumer's client was recovered; retrying next block",
			"consumerId", consumerId, "clientId", clientId, "err", err.Error())
		return
	}
	switch {
	case status == ibcexported.Active && !recovered:
		if err := k.SetConsumerClientRecoveredSinceFork(ctx, consumerId); err != nil {
			k.Logger(ctx).Error("consumer client recovered during a light-client pause but the recovery could not be recorded; retrying next block",
				"consumerId", consumerId, "clientId", clientId, "err", err.Error())
			return
		}
		k.Logger(ctx).Info("consumer client recovered during a light-client pause; a later freeze moves the fork time",
			"consumerId", consumerId, "clientId", clientId)
	case status == ibcexported.Frozen && recovered:
		if err := k.SetConsumerForkKnownAt(ctx, consumerId, ctx.BlockTime()); err != nil {
			k.Logger(ctx).Error("consumer client frozen again after a recovery but the fork time could not be moved; retrying next block",
				"consumerId", consumerId, "clientId", clientId, "err", err.Error())
			return
		}
		k.DeleteConsumerClientRecoveredSinceFork(ctx, consumerId)
		k.Logger(ctx).Info("consumer client frozen again after a recovery during its light-client pause: the fork is known from now",
			"consumerId", consumerId, "clientId", clientId)
	}
}

// escalatePauseToLightClientAttack moves a consumer paused for a downtime
// challenge or a refusal under the light-client reason, once its client has
// frozen during that pause. The fork is as real as one found on a launched
// consumer, and recording it is what makes the resume wait out its evidence
// (see ResumeConsumerChain) instead of landing the consumer back in LAUNCHED
// for the same headers to pause it again. The accusations the earlier pause
// left in place are discarded as a light-client pause discards them, a
// forked chain's accusations being no more trustworthy than its headers (see
// PauseConsumerChain); the fork is recorded as known from now, the block its
// evidence is known to verify at and what the resume's wait counts from; and
// the consumer_paused event fires again under the new reason. The paused-at
// time stays the start of the pause, which is what the pause's length is
// measured from, and the auto-stop the earlier pause scheduled stands: the
// consumer has been paused since then, whatever the reason.
func (k Keeper) escalatePauseToLightClientAttack(ctx sdk.Context, consumerId uint64) error {
	if err := k.DiscardConsumerAccusations(ctx, consumerId); err != nil {
		return err
	}
	if err := k.SetConsumerPauseReason(ctx, consumerId, types.PAUSE_REASON_LIGHT_CLIENT_ATTACK); err != nil {
		return fmt.Errorf("recording pause reason for consumer %d: %w", consumerId, err)
	}
	if err := k.SetConsumerForkKnownAt(ctx, consumerId, ctx.BlockTime()); err != nil {
		return fmt.Errorf("recording fork time for consumer %d: %w", consumerId, err)
	}

	ctx.EventManager().EmitEvent(sdk.NewEvent(
		vaastypes.EventTypeConsumerPaused,
		sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
		sdk.NewAttribute(types.AttributeConsumerId, fmt.Sprintf("%d", consumerId)),
		sdk.NewAttribute(types.AttributePauseReason, types.PAUSE_REASON_LIGHT_CLIENT_ATTACK.String()),
	))

	return nil
}

// ResumeConsumerChain resumes a PAUSED consumer chain via MsgResumeConsumer.
//
// It requires the provider's IBC client of the consumer to have status
// Active: with defaults, MaxPauseDuration (45 days) exceeds the
// consumer-client trusting period, so a long pause with idle relayers can
// expire the client before a resume is proposed (see docs/consumer-downtime.md,
// "The PAUSED phase"). Resuming onto an expired or frozen client
// would strand the consumer LAUNCHED with no way to receive the resync
// below, so this fails instead and directs the caller to bundle ibc-go's
// MsgRecoverClient (client substitution, already governance-gated) into the
// same governance proposal as the resume.
//
// It also requires the consumer's refusal signals to stand below the
// RefusalPauseThreshold: a coalition at the threshold would pause the consumer
// again in the very block it is resumed (the provider's EndBlock runs after
// gov's), so the resume is refused outright and governance gets a reason
// instead of a silent no-op that also resets the pause's auto-stop clock. The
// refusers withdraw first, or governance raises the threshold.
//
// On success: cancels the scheduled auto-stop (CancelConsumerPauseExpiration),
// restores phase LAUNCHED, reseeds the liveness clock (so the liveness sweep
// does not immediately re-flag the consumer for the pause duration it was
// rightfully silent), and forces an immediate snapshot VSC packet -- queued
// and sent right away rather than left for the next epoch boundary, which
// could be up to BlocksPerEpoch blocks away -- so the consumer's VAAS
// validator set is not stale for however long the pause lasted.
//
// The send is enforced, not best-effort: unlike the EndBlock path (which
// swallows send errors so a relayer hiccup never fails a block), this calls
// sendVSCPacketsToChainStrict and returns its error if the snapshot cannot
// actually be handed to IBC. Reporting success while the snapshot silently
// stayed queued would let the next epoch enqueue a diff on top of a
// consumer that never received the snapshot it was diffed against; under
// out-of-order IBC v2 delivery that diff can permanently corrupt the
// consumer's validator set. Failing here instead means the whole message
// execution rolls back (standard cosmos-sdk cache-context semantics): phase
// stays PAUSED and the auto-stop schedule is untouched, so governance can
// simply retry the resume once the underlying client/relayer issue is
// fixed, with no partial state left behind.
func (k Keeper) ResumeConsumerChain(ctx sdk.Context, consumerId uint64) error {
	phase := k.GetConsumerPhase(ctx, consumerId)
	if phase != types.CONSUMER_PHASE_PAUSED {
		return errorsmod.Wrapf(types.ErrInvalidPhase,
			"cannot resume consumer %d: expected phase paused, got %s", consumerId, phase)
	}

	standing, err := k.consumerRefusalStanding(ctx, consumerId)
	if err != nil {
		return fmt.Errorf("evaluating refusals for consumer %d: %w", consumerId, err)
	}
	if standing.atThreshold() {
		return errorsmod.Wrapf(types.ErrConsumerRefused,
			"cannot resume consumer %d: %s of bonded power refuses it (pause threshold %s); the refusals must be withdrawn first",
			consumerId, standing.fraction, standing.threshold)
	}

	clientId, found := k.GetConsumerClientId(ctx, consumerId)
	if !found {
		return errorsmod.Wrapf(types.ErrInvalidConsumerClient, "no client discovered for consumer %d", consumerId)
	}
	if status := k.clientKeeper.GetClientStatus(ctx, clientId); status != ibcexported.Active {
		return errorsmod.Wrapf(types.ErrConsumerClientNotActive,
			"consumer %d client %s has status %q; if expired or frozen, bundle ibc-go's MsgRecoverClient for this client in the same governance proposal as this resume",
			consumerId, clientId, status)
	}

	// After a light-client pause the fork's evidence stays verifiable, on
	// every submission path, until the pre-fork consensus states age out of
	// the client's trusting period (a client recovery keeps them), and a
	// resumed consumer would be paused again by the same headers. So the
	// resume waits out that period, counted from the moment the fork became
	// known (the pause, the block a pause for another reason was moved under
	// the light-client reason at, or the block the client was next found
	// frozen at after a recovery during the pause) and padded by the
	// client's clock-drift allowance, since a consensus state can carry a
	// timestamp that far ahead of the provider's. A downtime pause says
	// nothing about forks and waits for nothing.
	if k.GetConsumerPauseReason(ctx, consumerId) == types.PAUSE_REASON_LIGHT_CLIENT_ATTACK {
		if err := k.forkEvidenceExpired(ctx, consumerId, clientId); err != nil {
			return err
		}
	}

	// The accusations the pause froze resume their clocks where the pause
	// stopped them.
	pausedAt, err := k.GetConsumerPausedAt(ctx, consumerId)
	if err != nil {
		return err
	}
	if err := k.thawConsumerAccusations(ctx, consumerId, pausedAt); err != nil {
		return err
	}
	k.DeleteConsumerPauseReason(ctx, consumerId)
	k.DeleteConsumerPausedAt(ctx, consumerId)
	k.DeleteConsumerForkKnownAt(ctx, consumerId)
	k.DeleteConsumerClientRecoveredSinceFork(ctx, consumerId)

	if err := k.CancelConsumerPauseExpiration(ctx, consumerId); err != nil {
		return fmt.Errorf("cancelling pause-expiration schedule for consumer %d: %w", consumerId, err)
	}

	k.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_LAUNCHED)

	// The jails behind the consumer's pending equivocation punishments were
	// closed until the pause's expiration; now the consumer is launched
	// again they follow the moved execution times.
	k.refreshPendingEquivocationJailsForConsumer(ctx, consumerId)

	if err := k.SetConsumerLastAckTime(ctx, consumerId, ctx.BlockTime()); err != nil {
		return fmt.Errorf("reseeding liveness clock for consumer %d: %w", consumerId, err)
	}

	if err := k.QueueImmediateSnapshotVSCPacket(ctx, consumerId); err != nil {
		return fmt.Errorf("queueing resume snapshot for consumer %d: %w", consumerId, err)
	}
	if err := k.sendVSCPacketsToChainStrict(ctx, consumerId, clientId); err != nil {
		return fmt.Errorf("sending resume snapshot for consumer %d: %w", consumerId, err)
	}

	ctx.EventManager().EmitEvent(sdk.NewEvent(
		vaastypes.EventTypeConsumerResumed,
		sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
		sdk.NewAttribute(types.AttributeConsumerId, fmt.Sprintf("%d", consumerId)),
	))

	return nil
}

// CancelConsumerDowntimeState clears all in-flight downtime-detection state
// for a consumer: downtime slashes accepted but not yet executed
// (PendingDowntimeSlashes), and the current epoch's downtime marks used to
// exclude validators from fee distribution (EpochDowntime). It is the shared
// primitive behind DiscardConsumerAccusations, StopAndPrepareForConsumerRemoval,
// and DeleteConsumerChain: once a consumer's accusations are disproven, or
// the consumer stops or is deleted, there is no further epoch or challenge
// window to resolve this state against, so it is cancelled outright instead
// of left to expire on its own. A refusal pause leaves it alone (see
// PauseConsumerChain).
//
// AcceptedDowntimeWindows and DowntimeWindowFloors are deliberately left
// alone here: a window whose accusation was disproven or pause-cancelled must
// not become re-submittable, so the acceptance bookkeeping survives
// cancellation, and is only erased as part of full consumer removal, in
// DeleteConsumerChain. WithheldFeeRecords are left alone as well: a pause
// that discredits the accusations repays them first (see
// DiscardConsumerAccusations), and a stop, after which nothing can claim
// them, drops them (see StopAndPrepareForConsumerRemoval).
func (k Keeper) CancelConsumerDowntimeState(ctx sdk.Context, consumerId uint64) error {
	if err := k.PendingDowntimeSlashes.Clear(ctx, collections.NewPrefixedTripleRange[uint64, []byte, int64](consumerId)); err != nil {
		return fmt.Errorf("clearing pending downtime slashes for consumer %d: %w", consumerId, err)
	}
	if err := k.EpochDowntime.Clear(ctx, collections.NewPrefixedPairRange[uint64, []byte](consumerId)); err != nil {
		return fmt.Errorf("clearing epoch downtime marks for consumer %d: %w", consumerId, err)
	}
	return nil
}

// BeginBlockAutoStopPausedConsumers stops any consumer whose pause
// (CONSUMER_PHASE_PAUSED) has outlived MaxPauseDuration, via the same
// StopAndPrepareForConsumerRemoval path SweepUnresponsiveConsumers uses. This
// guarantees a paused consumer never remains paused indefinitely: an
// unresolved pause always resolves to STOPPED (and, after the unbonding
// period, DELETED).
func (k Keeper) BeginBlockAutoStopPausedConsumers(ctx sdk.Context) error {
	consumerIds, err := k.ConsumeIdsFromTimeQueue(
		ctx,
		k.PauseExpirationTimeToConsumerIds,
		k.GetConsumersToBeAutoStopped,
		k.DeleteAllConsumersToBeAutoStopped,
		k.AppendConsumerToBeAutoStopped,
		200,
	)
	if err != nil {
		return errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState, "getting consumers whose pause has expired: %s", err.Error())
	}
	for _, consumerId := range consumerIds {
		// Only still-paused consumers are stopped here: a resume cancels its
		// queue entry (CancelConsumerPauseExpiration), so this guard only
		// fires on a stale entry, which it skips.
		if k.GetConsumerPhase(ctx, consumerId) != types.CONSUMER_PHASE_PAUSED {
			continue
		}

		// A light-client pause is not stopped while its fork wait runs: the
		// resume is refused until the wait has run (see ResumeConsumerChain),
		// so stopping first would make every such pause terminal under a
		// MaxPauseDuration within the wait. The auto-stop moves to the end of
		// the wait instead, capped at one provider unbonding period after the
		// fork became known, and the jails behind the consumer's pending
		// equivocation punishments, closed until the pause's expiration, move
		// with it. A consumer whose client state cannot be read has no wait
		// to measure and stops as scheduled; so does one whose rescheduling
		// fails, since a pause must always end.
		if k.GetConsumerPauseReason(ctx, consumerId) == types.PAUSE_REASON_LIGHT_CLIENT_ATTACK {
			if resumableAt, ok := k.lightClientPauseResumableAt(ctx, consumerId); ok && ctx.BlockTime().Before(resumableAt) {
				if err := k.rescheduleConsumerAutoStop(ctx, consumerId, resumableAt); err == nil {
					k.refreshPendingEquivocationJailsForConsumer(ctx, consumerId)
					k.Logger(ctx).Info("light-client pause outlived max_pause_duration before its fork wait; the auto-stop waits for the resume to become possible",
						"consumerId", consumerId, "autoStopAt", resumableAt.UTC().Format(time.RFC3339))
					continue
				} else {
					k.Logger(ctx).Error("failed to move the auto-stop of a light-client pause to the end of its fork wait; stopping as scheduled",
						"consumerId", consumerId, "error", err.Error())
				}
			}
		}

		cachedCtx, writeFn := ctx.CacheContext()
		// The stop ends the freeze: the pending equivocation punishments run
		// from here with the delay the pause left them (see
		// thawPendingEquivocationPunishments), before the stop forgets when
		// the pause began.
		if pausedAt, err := k.GetConsumerPausedAt(cachedCtx, consumerId); err == nil {
			if err := k.thawPendingEquivocationPunishments(cachedCtx, consumerId, pausedAt); err != nil {
				k.Logger(ctx).Error("failed to thaw the pending equivocation punishments of a paused consumer whose pause expired",
					"consumerId", consumerId, "error", err.Error())
				continue
			}
		}
		if err := k.StopAndPrepareForConsumerRemoval(cachedCtx, consumerId); err != nil {
			k.Logger(ctx).Error("failed to auto-stop paused consumer whose pause expired",
				"consumerId", consumerId, "error", err.Error())
			continue
		}
		// The jails followed the pause's expiration; now they follow the
		// moved execution times, as after a resume.
		k.refreshPendingEquivocationJailsForConsumer(cachedCtx, consumerId)
		writeFn()
	}
	return nil
}

// rescheduleConsumerAutoStop moves the auto-stop of consumerId's pause to
// expirationTime, for BeginBlockAutoStopPausedConsumers once it has consumed
// the entry that was due.
func (k Keeper) rescheduleConsumerAutoStop(ctx sdk.Context, consumerId uint64, expirationTime time.Time) error {
	if err := k.SetConsumerPauseExpirationTime(ctx, consumerId, expirationTime); err != nil {
		return fmt.Errorf("setting pause expiration time for consumer %d: %w", consumerId, err)
	}
	if err := k.AppendConsumerToBeAutoStopped(ctx, consumerId, expirationTime); err != nil {
		return fmt.Errorf("scheduling auto-stop for consumer %d: %w", consumerId, err)
	}
	return nil
}

// BeginBlockRemoveConsumers removes stopped consumer chain for which the removal time has passed
func (k Keeper) BeginBlockRemoveConsumers(ctx sdk.Context) error {
	consumerIds, err := k.ConsumeIdsFromTimeQueue(
		ctx,
		k.RemovalTimeToConsumerIds,
		k.GetConsumersToBeRemoved,
		k.DeleteAllConsumersToBeRemoved,
		k.AppendConsumerToBeRemoved,
		200,
	)
	if err != nil {
		return errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState, "getting consumers ready to stop: %s", err.Error())
	}
	for _, consumerId := range consumerIds {
		// delete consumer chain in a cached context to abort deletion in case of errors
		cachedCtx, writeFn := ctx.CacheContext()
		err = k.DeleteConsumerChain(cachedCtx, consumerId)
		if err != nil {
			k.Logger(ctx).Error("consumer chain could not be removed",
				"consumerId", consumerId,
				"error", err.Error())
			continue
		}

		writeFn()
	}
	return nil
}

// DeleteConsumerChain cleans up the state of the given consumer chain.
//
// It accepts a consumer in either of the two positions from which erasure is
// final. STOPPED is the deferred route: StopAndPrepareForConsumerRemoval put
// the consumer there and BeginBlockRemoveConsumers waited out the unbonding
// delay before calling. A pre-launch phase, registered or initialized, is the
// immediate route taken by the pre-launch arm of RemoveConsumer: such a
// consumer has no counterpart to wind down, since no IBC client was ever
// associated with it (that only happens once a consumer launches), no
// validator set was ever computed or sent, and evidence, downtime accusations
// and fee distribution all require phase LAUNCHED. No validator ever
// validated it, so there is nothing to keep slashable for an unbonding period
// either.
//
// Two pieces of live state a pre-launch consumer can hold are worth naming:
// key assignments, which AssignConsumerKey accepts for registered and
// initialized consumers, and a funded fee pool, which anyone may deposit into
// before launch. The teardown clears the former and pays the latter back to
// its depositors.
func (k Keeper) DeleteConsumerChain(ctx sdk.Context, consumerId uint64) (err error) {
	// Both callers gate the phase before calling; this check is the
	// teardown's own contract, independent of caller discipline, so no
	// future caller can erase a launched consumer.
	phase := k.GetConsumerPhase(ctx, consumerId)
	deletable := phase == types.CONSUMER_PHASE_STOPPED || phase.Prelaunched()
	if !deletable {
		return fmt.Errorf("cannot delete chain %d in phase %s", consumerId, phase)
	}

	// An initialized consumer waits in the spawn-time queue: drop its entry so
	// the queue cannot hand an erased consumer to BeginBlockLaunchConsumers.
	// The phase and the entry are always written together (see
	// InitializeConsumer plus PrepareConsumerForLaunch, and the same derivation
	// at InitGenesis), so a missing entry means inconsistent state and is
	// reported rather than ignored.
	if phase == types.CONSUMER_PHASE_INITIALIZED {
		initializationParameters, err := k.GetConsumerInitializationParameters(ctx, consumerId)
		if err != nil {
			return fmt.Errorf("getting initialization parameters, consumerId(%d): %w", consumerId, err)
		}
		if err := k.RemoveConsumerToBeLaunched(ctx, consumerId, initializationParameters.SpawnTime); err != nil {
			return errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState,
				"cannot remove consumer %d from the launch queue: %s", consumerId, err.Error())
		}
	}

	// Auto-sweep the fee pool. This cannot fail under valid state; on state
	// corruption it panics rather than returning, so deletion is never silently
	// aborted (which would strand the consumer in STOPPED with no way out).
	k.SweepConsumerFeePool(ctx, consumerId, nil)

	// clean up states
	k.DeleteConsumerClientId(ctx, consumerId)
	k.DeleteConsumerGenesis(ctx, consumerId)
	// Note: this call panics if the key assignment state is invalid
	k.DeleteKeyAssignments(ctx, consumerId)
	k.DeleteEquivocationEvidenceMinHeight(ctx, consumerId)

	k.DeletePendingVSCPackets(ctx, consumerId)

	k.DeleteConsumerValSet(ctx, consumerId)

	k.DeleteConsumerRemovalTime(ctx, consumerId)
	k.DeleteConsumerLastAckTime(ctx, consumerId)
	if err := k.DeleteConsumerRefusals(ctx, consumerId); err != nil {
		return fmt.Errorf("deleting consumer refusals for consumer %d: %w", consumerId, err)
	}
	k.DeleteConsumerHighestSentVscId(ctx, consumerId)
	k.DeleteConsumerHighestAckedVscId(ctx, consumerId)
	k.DeleteConsumerPauseReason(ctx, consumerId)
	k.DeleteConsumerPausedAt(ctx, consumerId)
	k.DeleteConsumerRemovedByGovernance(ctx, consumerId)
	k.DeleteConsumerForkKnownAt(ctx, consumerId)
	k.DeleteConsumerClientRecoveredSinceFork(ctx, consumerId)
	k.DeleteConsumerDebt(ctx, consumerId)

	if err := k.ConsumerFeesPerBlockOverride.Remove(ctx, consumerId); err != nil {
		if !errors.Is(err, collections.ErrNotFound) {
			return err
		}
	}
	// Removing the reverse-lookup entry can only fail on a store/codec error,
	// i.e. corruption; panic rather than abort the delete (see auto-sweep above).
	if err := k.FeePoolAddressToConsumerId.Remove(ctx, k.GetConsumerFeePoolAddress(consumerId)); err != nil {
		panic(fmt.Sprintf("delete consumer %d: remove fee-pool reverse lookup: %s", consumerId, err))
	}

	// Cancel any downtime state left over for this consumer. In the normal
	// path this is already a no-op: both StopAndPrepareForConsumerRemoval and
	// PauseConsumerChain (via BeginBlockAutoStopPausedConsumers) cancel it
	// before this chain ever reaches STOPPED. Calling it again here is cheap
	// and keeps deletion correct even if a future path reaches STOPPED some
	// other way.
	if err := k.CancelConsumerDowntimeState(ctx, consumerId); err != nil {
		return fmt.Errorf("cancelling downtime state for consumer %d: %w", consumerId, err)
	}

	// Unlike CancelConsumerDowntimeState's other callers, deletion is the
	// consumer's full erasure: the infraction-window bookkeeping is no longer
	// meaningful once the consumer is gone, so it is wiped too, along with
	// any withheld fee record (the stop already dropped them; deletion
	// leaves nothing to chance).
	if err := k.WithheldFeeRecords.Clear(ctx, collections.NewPrefixedPairRange[uint64, []byte](consumerId)); err != nil {
		return fmt.Errorf("clearing withheld fee records for consumer %d: %w", consumerId, err)
	}
	if err := k.AcceptedDowntimeWindows.Clear(ctx, collections.NewPrefixedTripleRange[uint64, []byte, int64](consumerId)); err != nil {
		return fmt.Errorf("clearing accepted downtime windows for consumer %d: %w", consumerId, err)
	}
	if err := k.DowntimeWindowFloors.Clear(ctx, collections.NewPrefixedPairRange[uint64, []byte](consumerId)); err != nil {
		return fmt.Errorf("clearing downtime window floors for consumer %d: %w", consumerId, err)
	}

	// Release the chain id. The provider stores it to keep two consumers from
	// claiming the same chain (ChainIdInUse, consulted by MsgCreateConsumer and
	// MsgUpdateConsumer), and by this point nothing can name this consumer's
	// chain any more: its client mapping has just been removed, so an inbound
	// packet can no longer be attributed to it (the provider resolves packets
	// by destination client, see OnRecvPacket), and evidence, downtime
	// accusations and fee distribution all require phase LAUNCHED. On the
	// stop-then-remove path a full unbonding period has additionally passed
	// since the consumer was stopped, so any infraction it could still be
	// punished for is already outside the slashable window. Keeping the id past
	// this point would reserve that chain id for good, since DELETED is
	// terminal.
	k.DeleteConsumerChainId(ctx, consumerId)

	// Note that we do not delete ConsumerIdToPhase, as well as consumer
	// metadata, initialization parameters and owner address.
	// This is to enable block explorers and front ends to show information of
	// consumer chains that were removed without needing an archive node.

	k.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_DELETED)
	k.Logger(ctx).Info("consumer chain deleted from provider", "consumerId", consumerId)

	return nil
}

// SweepUnresponsiveConsumers stops any launched consumer that has produced no
// successful VSC ack within the liveness grace period. It is the sole authority
// for removing unresponsive consumers and runs on the provider block clock, so
// it does not depend on a live IBC client or an available relayer.
func (k Keeper) SweepUnresponsiveConsumers(ctx sdk.Context) error {
	grace, err := k.LivenessGracePeriod(ctx)
	if err != nil {
		return err
	}
	for _, consumerId := range k.GetAllLaunchedConsumerIds(ctx) {
		lastAck := k.GetConsumerLastAckTime(ctx, consumerId)
		if ctx.BlockTime().Sub(lastAck) <= grace {
			continue
		}
		k.Logger(ctx).Info("consumer unresponsive past liveness grace, stopping",
			"consumerId", consumerId, "lastAck", lastAck, "grace", grace)
		// Stop in a cached context so a partial failure does not commit the
		// STOPPED phase without also scheduling removal (which would strand the
		// consumer STOPPED-but-never-DELETED). On error nothing is written and
		// the next sweep retries, mirroring BeginBlockRemoveConsumers.
		cachedCtx, writeFn := ctx.CacheContext()
		if err := k.StopAndPrepareForConsumerRemoval(cachedCtx, consumerId); err != nil {
			k.Logger(ctx).Error("failed to stop unresponsive consumer", "consumerId", consumerId, "error", err.Error())
			continue
		}
		writeFn()
	}
	return nil
}

// SetConsumerClient records the IBC client the provider uses to reach the
// consumer, declared by the consumer's owner exactly once.
//
// Nothing is discovered or adopted: anyone can permissionlessly create a
// client whose state claims the consumer's chain id, and a creation-time
// consensus state is stored unverified, so no on-chain inference can tell the
// real consumer's client from a forged one. The binding is therefore an owner
// statement. What is validated is coherence, not provenance: the client must
// exist, be a tendermint client of the consumer's chain id, be Active, have a
// registered IBC v2 counterparty (without one no packet can ever be routed
// over it), and carry a trusting period strictly above the downtime challenge
// horizon (see ChallengeableInterval) so every accepted accusation stays
// disprovable for its whole challenge window.
//
// The binding is permanent. Replacing it would re-key the consumer's identity
// -- downtime state on the provider and the fee denom on the consumer both
// derive from client ids -- so a dead client is recovered in place by
// governance via ibc-go's MsgRecoverClient, which substitutes fresh client
// state under the same client id.
func (k Keeper) SetConsumerClient(ctx sdk.Context, consumerId uint64, clientID string) error {
	if existing, found := k.GetConsumerClientId(ctx, consumerId); found && existing != "" {
		return errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer,
			"consumer %d already has client %s; the binding is permanent (recover a dead client in place via MsgRecoverClient)",
			consumerId, existing)
	}

	chainID, err := k.GetConsumerChainId(ctx, consumerId)
	if err != nil {
		return errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState, "cannot get consumer chain id: %s", err.Error())
	}

	clientState, found := k.clientKeeper.GetClientState(ctx, clientID)
	if !found {
		return errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer, "client %s does not exist", clientID)
	}
	tmClientState, ok := clientState.(*ibctmtypes.ClientState)
	if !ok {
		return errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer, "client %s is not a tendermint client", clientID)
	}
	if tmClientState.ChainId != chainID {
		return errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer,
			"client %s tracks chain id %s, expected the consumer's chain id %s",
			clientID, tmClientState.ChainId, chainID)
	}
	if status := k.clientKeeper.GetClientStatus(ctx, clientID); status != ibcexported.Active {
		return errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer,
			"client %s is %s, not %s", clientID, status, ibcexported.Active)
	}
	if cp, found := k.clientV2Keeper.GetClientCounterparty(ctx, clientID); !found || cp.ClientId == "" {
		return errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer,
			"client %s has no registered IBC v2 counterparty, so no packet can be routed over it", clientID)
	}
	if horizon := k.GetInfractionParams(ctx).ChallengeableInterval(); tmClientState.TrustingPeriod <= horizon {
		return errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer,
			"client %s trusting period (%s) must exceed the downtime challenge horizon (%s): every accepted downtime accusation must stay disprovable by a header this client can still verify",
			clientID, tmClientState.TrustingPeriod, horizon)
	}
	// The fork wait of the client (see forkWait) is how long a light-client
	// pause can outlive MaxPauseDuration, and the provider bounds every
	// pause by its own unbonding period (see BeginBlockAutoStopPausedConsumers);
	// a client whose wait is longer could never be resumed after a fork.
	providerUnbonding, err := k.stakingKeeper.UnbondingTime(ctx)
	if err != nil {
		return errorsmod.Wrapf(types.ErrNoUnbondingTime, "unbonding time not found: %s", err)
	}
	if clientForkWaitExceeds(tmClientState, providerUnbonding) {
		return errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer,
			"client %s trusting period (%s) plus clock-drift allowance (%s) must not exceed the provider unbonding period (%s): a resume after a light-client pause waits that long from the fork, and no pause waits longer than the provider's unbonding period",
			clientID, tmClientState.TrustingPeriod, tmClientState.MaxClockDrift, providerUnbonding)
	}

	k.SetConsumerClientId(ctx, consumerId, clientID)
	k.Logger(ctx).Info("consumer client declared",
		"consumerId", consumerId,
		"clientId", clientID,
	)

	return nil
}
