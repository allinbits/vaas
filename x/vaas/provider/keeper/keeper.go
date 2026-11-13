package keeper

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tmprotocrypto "github.com/cometbft/cometbft/proto/tendermint/crypto"

	ibchost "github.com/cosmos/ibc-go/v10/modules/core/exported"
	ibctmtypes "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"

	"cosmossdk.io/collections"
	"cosmossdk.io/collections/indexes"
	addresscodec "cosmossdk.io/core/address"
	corestoretypes "cosmossdk.io/core/store"
	"cosmossdk.io/log"
	"cosmossdk.io/math"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/allinbits/vaas/x/vaas/provider/types"
	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

// Keeper defines the Cross-Chain Validation Provider Keeper
type Keeper struct {
	// address capable of executing gov messages (gov module account)
	authority string

	storeService corestoretypes.KVStoreService

	cdc                codec.BinaryCodec
	accountKeeper      vaastypes.AccountKeeper
	clientKeeper       vaastypes.ClientKeeper
	clientV2Keeper     vaastypes.ClientV2Keeper
	stakingKeeper      vaastypes.StakingKeeper
	slashingKeeper     vaastypes.SlashingKeeper
	photonKeeper       vaastypes.PhotonKeeper
	bankKeeper         vaastypes.BankKeeper
	distributionKeeper vaastypes.DistributionKeeper
	// govKeeper is read by the removal-vote deferral (removalVote and
	// removalProposalStatus). The app constructs gov after this keeper, so it
	// is wired afterwards through SetGovKeeper and required from the first
	// block on (see BeginBlock).
	govKeeper        vaastypes.GovKeeper
	feeCollectorName string
	// feeDenom is the denom charged to consumers per block. It is fixed at
	// construction and cannot be changed without a binary upgrade. The amount
	// is instead governed via Params.FeesPerBlockAmount.
	feeDenom string

	validatorAddressCodec addresscodec.Codec
	consensusAddressCodec addresscodec.Codec

	channelKeeperV2 vaastypes.ChannelV2Keeper
	// Collections schema
	Schema collections.Schema

	// State collections
	Params                        collections.Item[types.Params]
	ValidatorSetUpdateId          collections.Sequence
	ConsumerId                    collections.Sequence
	ConsumerClients               *collections.IndexedMap[uint64, string, ConsumerClientIndexes]
	ConsumerGenesis               collections.Map[uint64, vaastypes.ConsumerGenesisState]
	PendingVSCPackets             collections.Map[uint64, types.ValidatorSetChangePackets]
	ConsumerChainId               collections.Map[uint64, string]
	ConsumerOwnerAddress          collections.Map[uint64, string]
	ConsumerMetadata              collections.Map[uint64, types.ConsumerMetadata]
	ConsumerInitParams            collections.Map[uint64, types.ConsumerInitializationParameters]
	ConsumerPhase                 collections.Map[uint64, uint32]
	ConsumerDebt                  collections.Map[uint64, bool]
	ConsumerFeesPerBlockOverride  collections.Map[uint64, math.Int]
	EquivocationEvidenceMinHeight collections.Map[uint64, uint64]
	ConsumerRemovalTime           collections.Map[uint64, []byte]
	ConsumerLastAckTime           collections.Map[uint64, []byte]
	ConsumerHighestSentVscId      collections.Map[uint64, uint64]
	ConsumerHighestAckedVscId     collections.Map[uint64, uint64]
	SpawnTimeToConsumerIds        collections.Map[[]byte, types.ConsumerIds]
	RemovalTimeToConsumerIds      collections.Map[[]byte, types.ConsumerIds]

	// ConsumerPauseExpirationTime and PauseExpirationTimeToConsumerIds queue a
	// PAUSED consumer's auto-stop: PauseConsumerChain schedules a consumer here
	// for now + MaxPauseDuration, and BeginBlockAutoStopPausedConsumers
	// consumes the queue by calling StopAndPrepareForConsumerRemoval, the same
	// path RemoveConsumer/SweepUnresponsiveConsumers use -- never the removal
	// queue directly, since BeginBlockRemoveConsumers' DeleteConsumerChain
	// requires phase STOPPED and would reject a still-PAUSED consumer.
	ConsumerPauseExpirationTime      collections.Map[uint64, []byte]
	PauseExpirationTimeToConsumerIds collections.Map[[]byte, types.ConsumerIds]
	// ConsumerPauseReason keeps, per paused consumer, the PauseReason it was
	// paused for: set by PauseConsumerChain, cleared when the consumer leaves
	// PAUSED (ResumeConsumerChain, StopAndPrepareForConsumerRemoval).
	ConsumerPauseReason collections.Map[uint64, int32]
	// ConsumerPausedAt keeps, per paused consumer, the block time its pause
	// began at, kept when the pause is moved under another reason (see
	// escalatePauseToLightClientAttack). Cleared with the pause reason.
	ConsumerPausedAt collections.Map[uint64, []byte]
	// ConsumerForkKnownAt keeps, per consumer paused for a light-client
	// attack, the block time the provider learned of the fork: the pause time
	// of a light-client pause, or the block a pause for another reason was
	// moved under the light-client reason at. A resume waits one client
	// trusting period from it (see ResumeConsumerChain). Cleared with the
	// pause reason.
	ConsumerForkKnownAt collections.Map[uint64, []byte]
	// ConsumerClientRecoveredSinceFork marks a consumer paused for a
	// light-client attack whose client has been seen Active since the fork
	// became known: a recovery landed during the pause. The next time the
	// BeginBlock mirror sees that client Frozen, the fork is recorded as
	// known from that block and the mark is cleared (see
	// trackForkDuringLightClientPause). Cleared with the pause reason.
	ConsumerClientRecoveredSinceFork collections.KeySet[uint64]

	// Key assignment collections
	ValidatorConsumerPubKey collections.Map[collections.Pair[uint64, []byte], []byte]
	ValidatorByConsumerAddr collections.Map[collections.Pair[uint64, []byte], []byte]
	ConsumerAddrsToPrune    collections.Map[collections.Pair[uint64, []byte], types.AddressList]

	// Validator set collections
	ConsumerValidators        collections.Map[collections.Pair[uint64, []byte], types.ConsensusValidator]
	LastProviderConsensusVals collections.Map[[]byte, types.ConsensusValidator]

	// Fee pool collections.
	//
	// ConsumerFeePoolShares is keyed (consumer_id, denom, depositor): denom
	// is the second component so that per-denom operations (sweep, claim,
	// invalidation) can prefix-iterate a single (consumer_id, denom) range
	// without scanning across the full depositor set for the consumer.
	ConsumerFeePoolShares      collections.Map[collections.Triple[uint64, string, sdk.AccAddress], math.Int]
	ConsumerFeePoolTotalShares collections.Map[collections.Pair[uint64, string], math.Int]
	FeePoolAddressToConsumerId collections.Map[sdk.AccAddress, uint64]

	// EpochDowntime tracks per-consumer provider consensus addresses of
	// validators that received downtime evidence during the current epoch.
	// Keyed by (consumer_id, cons_addr) so that downtime on one consumer
	// does not exclude a validator from rewards on another. Cleared at each
	// epoch boundary.
	EpochDowntime collections.Map[collections.Pair[uint64, []byte], bool]

	// PreviousDowntimeParams retains the downtime-window params that were in
	// effect immediately before the last change to the infraction parameters, along
	// with the time of that change, so evidence computed under the old
	// params is still accepted for a bounded grace window.
	PreviousDowntimeParams collections.Item[types.PreviousDowntimeParams]

	// EpochShareRecords records, for each consumer, the per-validator fee
	// share actually paid out by each fee distribution run. Keyed by
	// (consumer_id, distributedAt.UnixNano()) so that the record covering a
	// given downtime window's end time can be resolved by scanning the
	// consumer's records ascending from that time. Used to price downtime
	// slashes at the fee level that was in effect when the infraction
	// occurred, for windows that ended in an already-distributed epoch.
	EpochShareRecords collections.Map[collections.Pair[uint64, int64], math.Int]

	// PendingDowntimeSlashes holds downtime slashes that have been validated
	// and priced but not yet executed, keyed by (consumer_id, provider cons
	// addr, window_end_height): every disjoint missed-block window accepted
	// for a (consumer, validator) pair gets its own entry, so more than one
	// can be pending at once. Entries mature (become executable)
	// DowntimeChallengeWindow after acceptance; SweepPendingDowntimeSlashes
	// executes matured entries each BeginBlock.
	PendingDowntimeSlashes collections.Map[collections.Triple[uint64, []byte, int64], types.PendingDowntimeSlash]

	// AcceptedDowntimeWindows records, per (consumer_id, provider cons addr,
	// window-end height), each downtime-detection window whose evidence has
	// been accepted for that pair, whether or not the resulting slash has
	// since executed. The value carries the window's start height and the
	// acceptance time. Checked in HandleConsumerDowntime to reject evidence
	// whose window intersects any retained record -- an intersection check
	// against every record keeps acceptance order-independent, so the
	// delivery order of disjoint windows never affects which are accepted.
	// Records old enough that no acceptable evidence can still intersect
	// them are pruned per block (see PruneAcceptedDowntimeWindows), which
	// advances the pair's DowntimeWindowFloors entry in their stead.
	AcceptedDowntimeWindows collections.Map[collections.Triple[uint64, []byte, int64], types.AcceptedDowntimeWindow]

	// DowntimeWindowFloors records, per (consumer_id, provider cons addr),
	// the window-end height at or below which downtime evidence is rejected
	// outright: the AcceptedDowntimeWindows records covering those heights
	// have been pruned, so intersection cannot be checked against them.
	// Advanced only by pruning, never by acceptance.
	DowntimeWindowFloors collections.Map[collections.Pair[uint64, []byte], int64]

	// PunishedEquivocations records, per (chain id, live provider cons addr,
	// infraction height), a consumer double-sign whose punishment was
	// queued, so the same infraction is never punished twice. The record is
	// written whatever the tombstone policy says at the time: the policy is
	// read again when the punishment executes, and the record is what holds
	// when the two disagree. Keyed by the chain id rather than the consumer
	// id, and kept when the consumer is deleted, because the evidence is
	// signed over the chain id: a consumer that re-registers the id could
	// otherwise be handed the dead chain's double-signs and punish them
	// again. A tombstone stops every later submission by itself, so the
	// records of a validator it lands on are dropped as redundant (see
	// forgetPunishedEquivocationsOf). Keyed by the live address, so a
	// rotation moves the entries (see migratePunishedEquivocations).
	PunishedEquivocations collections.KeySet[collections.Triple[string, []byte, int64]]

	// WithheldFeeRecords holds fee shares withheld from a validator due to a
	// downtime-driven epoch exclusion, keyed by (consumer_id, provider cons
	// addr). At most one record exists per pair: a later exclusion within an
	// unexpired record's window sums into it and refreshes the expiry (see
	// recordWithheldFee); an expired-but-not-yet-swept record is replaced
	// outright. Deleted at expiry (funds stay in the consumer pool, see
	// SweepExpiredWithheldFeeRecords), or paid out to the validator and
	// deleted by PayWithheldFees on a successful challenge.
	WithheldFeeRecords collections.Map[collections.Pair[uint64, []byte], types.WithheldFeeRecord]

	// ConsumerRefusals records validators' public refusals to validate a
	// consumer, keyed (consumerId, validator operator address bytes). See
	// SetConsumerRefusal and EvaluateConsumerRefusals.
	ConsumerRefusals collections.KeySet[collections.Pair[uint64, []byte]]

	// PendingEquivocationPunishments holds verified consumer equivocations
	// whose slash and tombstone are deferred, keyed (consumerId, provider
	// consensus address, infraction height). See QueuePendingEquivocationPunishment.
	PendingEquivocationPunishments collections.Map[collections.Triple[uint64, []byte, int64], types.PendingEquivocationPunishment]

	// HeldUnbondingOps records the staking unbonding-operation ids held per
	// accused validator while it has pending equivocation punishments, keyed
	// (provider consensus address, unbonding op id).
	HeldUnbondingOps collections.KeySet[collections.Pair[[]byte, uint64]]
	// ConsumersRemovedByGovernance holds the consumers a governance removal
	// stopped, or whose removal vote passed after they had stopped: the one
	// verdict that voids their equivocation evidence, past and future (see
	// HandleConsumerDoubleVoting). Cleared with the consumer's state.
	ConsumersRemovedByGovernance collections.KeySet[uint64]

	// PendingEquivocationJails records, per accused validator (provider
	// consensus address), the jail end this module last set on account of
	// its pending equivocation punishments and the jail end it owes
	// regardless of them. See jailValidatorUntil.
	PendingEquivocationJails collections.Map[[]byte, types.PendingEquivocationJail]

	// windowEndTimestampFn resolves the timestamp anchor for a downtime
	// evidence window. Nil in production, where NewKeeper leaves it unset and
	// windowEndTimestamp falls back to the real IBC-client-backed
	// implementation. Tests may override it via
	// OverrideWindowEndTimestampForTest to supply an anchor timestamp without
	// fabricating real IBC consensus states.
	windowEndTimestampFn func(ctx sdk.Context, clientId string, windowEnd int64) (time.Time, error)

	// verifyDowntimeChallengeHeaderFn verifies a MsgChallengeConsumerDowntime
	// header against the consumer's IBC client. Nil in production, where
	// verifyDowntimeChallengeHeader falls back to the real 07-tendermint
	// light client module (the same verification CheckMisbehaviour uses).
	// Tests may override it via OverrideVerifyDowntimeChallengeHeaderForTest
	// to bypass the real light-client call when a real client store proves
	// impractical to fabricate.
	verifyDowntimeChallengeHeaderFn func(ctx sdk.Context, clientId string, header *ibctmtypes.Header) error
}

// NewKeeper creates a new provider Keeper instance
func NewKeeper(
	cdc codec.BinaryCodec, storeService corestoretypes.KVStoreService,
	clientKeeper vaastypes.ClientKeeper,
	clientV2Keeper vaastypes.ClientV2Keeper,
	channelKeeperV2 vaastypes.ChannelV2Keeper,
	stakingKeeper vaastypes.StakingKeeper, slashingKeeper vaastypes.SlashingKeeper,
	photonKeeper vaastypes.PhotonKeeper,
	accountKeeper vaastypes.AccountKeeper,
	bankKeeper vaastypes.BankKeeper,
	distributionKeeper vaastypes.DistributionKeeper,
	govKeeper vaastypes.GovKeeper,
	authority string,
	validatorAddressCodec, consensusAddressCodec addresscodec.Codec,
	feeCollectorName string,
	feeDenom string,
) Keeper {
	// The per-block fee denom is fixed for the lifetime of the binary. A bad
	// value is a wiring mistake that must fail loudly at startup rather than
	// surface later as malformed fee coins.
	if err := sdk.ValidateDenom(feeDenom); err != nil {
		panic(fmt.Errorf("invalid provider fee denom %q: %w", feeDenom, err))
	}

	sb := collections.NewSchemaBuilder(storeService)

	k := Keeper{
		cdc:                   cdc,
		storeService:          storeService,
		authority:             authority,
		clientKeeper:          clientKeeper,
		clientV2Keeper:        clientV2Keeper,
		stakingKeeper:         stakingKeeper,
		slashingKeeper:        slashingKeeper,
		photonKeeper:          photonKeeper,
		accountKeeper:         accountKeeper,
		bankKeeper:            bankKeeper,
		distributionKeeper:    distributionKeeper,
		feeCollectorName:      feeCollectorName,
		feeDenom:              feeDenom,
		validatorAddressCodec: validatorAddressCodec,
		consensusAddressCodec: consensusAddressCodec,
		channelKeeperV2:       channelKeeperV2,

		// Initialize collections
		Params:               collections.NewItem(sb, types.ParametersPrefix, "params", codec.CollValue[types.Params](cdc)),
		ValidatorSetUpdateId: collections.NewSequence(sb, types.ValidatorSetUpdateIdPrefix, "validator_set_update_id"),
		ConsumerId:           collections.NewSequence(sb, types.ConsumerIdPrefix, "consumer_id"),
		ConsumerClients: collections.NewIndexedMap(
			sb,
			types.ConsumerIdToClientIdPrefix,
			"consumer_clients",
			collections.Uint64Key,
			collections.StringValue,
			ConsumerClientIndexes{
				ByClientId: indexes.NewUnique(
					sb,
					types.ClientIdToConsumerIdPrefix,
					"consumer_clients_by_client_id",
					collections.StringKey,
					collections.Uint64Key,
					func(_ uint64, clientId string) (string, error) {
						return clientId, nil
					},
				),
			},
		),
		ConsumerGenesis:                  collections.NewMap(sb, types.ConsumerGenesisPrefix, "consumer_genesis", collections.Uint64Key, codec.CollValue[vaastypes.ConsumerGenesisState](cdc)),
		PendingVSCPackets:                collections.NewMap(sb, types.PendingVSCsPrefix, "pending_vsc_packets", collections.Uint64Key, codec.CollValue[types.ValidatorSetChangePackets](cdc)),
		ConsumerChainId:                  collections.NewMap(sb, types.ConsumerIdToChainIdPrefix, "consumer_chain_id", collections.Uint64Key, collections.StringValue),
		ConsumerOwnerAddress:             collections.NewMap(sb, types.ConsumerIdToOwnerAddressPrefix, "consumer_owner_address", collections.Uint64Key, collections.StringValue),
		ConsumerMetadata:                 collections.NewMap(sb, types.ConsumerIdToMetadataPrefix, "consumer_metadata", collections.Uint64Key, codec.CollValue[types.ConsumerMetadata](cdc)),
		ConsumerInitParams:               collections.NewMap(sb, types.ConsumerIdToInitializationParamsPrefix, "consumer_init_params", collections.Uint64Key, codec.CollValue[types.ConsumerInitializationParameters](cdc)),
		ConsumerPhase:                    collections.NewMap(sb, types.ConsumerIdToPhasePrefix, "consumer_phase", collections.Uint64Key, collections.Uint32Value),
		ConsumerDebt:                     collections.NewMap(sb, types.ConsumerIdToDebtPrefix, "consumer_debt", collections.Uint64Key, collections.BoolValue),
		ConsumerFeesPerBlockOverride:     collections.NewMap(sb, types.ConsumerIdToFeesPerBlockOverridePrefix, "consumer_fees_per_block_override", collections.Uint64Key, sdk.IntValue),
		EquivocationEvidenceMinHeight:    collections.NewMap(sb, types.EquivocationEvidenceMinHeightPrefix, "equivocation_evidence_min_height", collections.Uint64Key, collections.Uint64Value),
		ConsumerRemovalTime:              collections.NewMap(sb, types.ConsumerIdToRemovalTimePrefix, "consumer_removal_time", collections.Uint64Key, collections.BytesValue),
		ConsumerLastAckTime:              collections.NewMap(sb, types.ConsumerIdToLastAckTimePrefix, "consumer_last_ack_time", collections.Uint64Key, collections.BytesValue),
		ConsumerHighestSentVscId:         collections.NewMap(sb, types.ConsumerIdToHighestSentVscIdPrefix, "consumer_highest_sent_vsc_id", collections.Uint64Key, collections.Uint64Value),
		ConsumerHighestAckedVscId:        collections.NewMap(sb, types.ConsumerIdToHighestAckedVscIdPrefix, "consumer_highest_acked_vsc_id", collections.Uint64Key, collections.Uint64Value),
		SpawnTimeToConsumerIds:           collections.NewMap(sb, types.SpawnTimeToConsumerIdsPrefix, "spawn_time_to_consumer_ids", collections.BytesKey, codec.CollValue[types.ConsumerIds](cdc)),
		RemovalTimeToConsumerIds:         collections.NewMap(sb, types.RemovalTimeToConsumerIdsPrefix, "removal_time_to_consumer_ids", collections.BytesKey, codec.CollValue[types.ConsumerIds](cdc)),
		ConsumerPauseExpirationTime:      collections.NewMap(sb, types.ConsumerIdToPauseExpirationTimePrefix, "consumer_pause_expiration_time", collections.Uint64Key, collections.BytesValue),
		PauseExpirationTimeToConsumerIds: collections.NewMap(sb, types.PauseExpirationTimeToConsumerIdsPrefix, "pause_expiration_time_to_consumer_ids", collections.BytesKey, codec.CollValue[types.ConsumerIds](cdc)),
		ConsumerPauseReason:              collections.NewMap(sb, types.ConsumerPauseReasonPrefix, "consumer_pause_reason", collections.Uint64Key, collections.Int32Value),
		ConsumerPausedAt:                 collections.NewMap(sb, types.ConsumerPausedAtPrefix, "consumer_paused_at", collections.Uint64Key, collections.BytesValue),
		ConsumerForkKnownAt:              collections.NewMap(sb, types.ConsumerForkKnownAtPrefix, "consumer_fork_known_at", collections.Uint64Key, collections.BytesValue),
		ConsumerClientRecoveredSinceFork: collections.NewKeySet(sb, types.ConsumerClientRecoveredSinceForkPrefix, "consumer_client_recovered_since_fork", collections.Uint64Key),

		// Key assignment collections
		ValidatorConsumerPubKey: collections.NewMap(sb, types.ConsumerValidatorsPrefix, "validator_consumer_pub_key", collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey), collections.BytesValue),
		ValidatorByConsumerAddr: collections.NewMap(sb, types.ValidatorsByConsumerAddrPrefix, "validator_by_consumer_addr", collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey), collections.BytesValue),
		ConsumerAddrsToPrune:    collections.NewMap(sb, types.ConsumerAddrsToPrunePrefix, "consumer_addrs_to_prune", collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey), codec.CollValue[types.AddressList](cdc)),

		// Validator set collections
		ConsumerValidators:        collections.NewMap(sb, types.ConsumerValidatorPrefix, "consumer_validators", collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey), codec.CollValue[types.ConsensusValidator](cdc)),
		LastProviderConsensusVals: collections.NewMap(sb, types.LastProviderConsensusValsPrefix, "last_provider_consensus_vals", collections.BytesKey, codec.CollValue[types.ConsensusValidator](cdc)),
	}

	// Fee pool collections
	k.ConsumerFeePoolShares = collections.NewMap(
		sb, types.ConsumerFeePoolSharesPrefix,
		"consumer_fee_pool_shares",
		collections.TripleKeyCodec(collections.Uint64Key, collections.StringKey, sdk.AccAddressKey),
		sdk.IntValue,
	)
	k.ConsumerFeePoolTotalShares = collections.NewMap(
		sb, types.ConsumerFeePoolTotalSharesPrefix,
		"consumer_fee_pool_total_shares",
		collections.PairKeyCodec(collections.Uint64Key, collections.StringKey),
		sdk.IntValue,
	)
	k.FeePoolAddressToConsumerId = collections.NewMap(
		sb, types.FeePoolAddressToConsumerIdPrefix,
		"fee_pool_address_to_consumer_id",
		sdk.AccAddressKey,
		collections.Uint64Value,
	)

	k.EpochDowntime = collections.NewMap(
		sb, types.EpochDowntimePrefix,
		"epoch_downtime",
		collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey),
		collections.BoolValue,
	)

	k.PreviousDowntimeParams = collections.NewItem(
		sb, types.PreviousDowntimeParamsPrefix,
		"previous_downtime_params",
		codec.CollValue[types.PreviousDowntimeParams](cdc),
	)

	k.EpochShareRecords = collections.NewMap(
		sb, types.EpochShareRecordsPrefix,
		"epoch_share_records",
		collections.PairKeyCodec(collections.Uint64Key, collections.Int64Key),
		sdk.IntValue,
	)

	k.PendingDowntimeSlashes = collections.NewMap(
		sb, types.PendingDowntimeSlashesPrefix,
		"pending_downtime_slashes",
		collections.TripleKeyCodec(collections.Uint64Key, collections.BytesKey, collections.Int64Key),
		codec.CollValue[types.PendingDowntimeSlash](cdc),
	)

	k.AcceptedDowntimeWindows = collections.NewMap(
		sb, types.AcceptedDowntimeWindowsPrefix,
		"accepted_downtime_windows",
		collections.TripleKeyCodec(collections.Uint64Key, collections.BytesKey, collections.Int64Key),
		codec.CollValue[types.AcceptedDowntimeWindow](cdc),
	)

	k.DowntimeWindowFloors = collections.NewMap(
		sb, types.DowntimeWindowFloorsPrefix,
		"downtime_window_floors",
		collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey),
		collections.Int64Value,
	)

	k.PunishedEquivocations = collections.NewKeySet(
		sb, types.PunishedEquivocationsPrefix,
		"punished_equivocations",
		collections.TripleKeyCodec(collections.StringKey, collections.BytesKey, collections.Int64Key),
	)

	k.ConsumerRefusals = collections.NewKeySet(
		sb, types.ConsumerRefusalsPrefix,
		"consumer_refusals",
		collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey),
	)

	k.PendingEquivocationPunishments = collections.NewMap(
		sb, types.PendingEquivocationPunishmentsPrefix,
		"pending_equivocation_punishments",
		collections.TripleKeyCodec(collections.Uint64Key, collections.BytesKey, collections.Int64Key),
		codec.CollValue[types.PendingEquivocationPunishment](cdc),
	)

	k.HeldUnbondingOps = collections.NewKeySet(
		sb, types.HeldUnbondingOpsPrefix,
		"held_unbonding_ops",
		collections.PairKeyCodec(collections.BytesKey, collections.Uint64Key),
	)

	k.ConsumersRemovedByGovernance = collections.NewKeySet(
		sb, types.ConsumersRemovedByGovernancePrefix,
		"consumers_removed_by_governance",
		collections.Uint64Key,
	)

	k.PendingEquivocationJails = collections.NewMap(
		sb, types.PendingEquivocationJailsPrefix,
		"pending_equivocation_jails",
		collections.BytesKey,
		codec.CollValue[types.PendingEquivocationJail](cdc),
	)

	k.WithheldFeeRecords = collections.NewMap(
		sb, types.WithheldFeeRecordsPrefix,
		"withheld_fee_records",
		collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey),
		codec.CollValue[types.WithheldFeeRecord](cdc),
	)

	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema

	return k
}

// GetAuthority returns the provider module's authority.
func (k Keeper) GetAuthority() string {
	return k.authority
}

// IsAuthority reports whether addr is the module authority (the account
// permitted to execute gov-gated messages). The comparison is case-insensitive
// via EqualFold, so a valid-but-non-canonical bech32 (e.g. uppercase) still
// matches.
func (k Keeper) IsAuthority(addr string) bool {
	return strings.EqualFold(addr, k.authority)
}

// GetFeeDenom returns the denom charged to consumer chains per block. It is
// fixed at module wiring and immutable without a binary upgrade.
func (k Keeper) GetFeeDenom() string {
	return k.feeDenom
}

// ValidatorAddressCodec returns the app validator address codec.
func (k Keeper) ValidatorAddressCodec() addresscodec.Codec {
	return k.validatorAddressCodec
}

// ConsensusAddressCodec returns the app consensus address codec.
func (k Keeper) ConsensusAddressCodec() addresscodec.Codec {
	return k.consensusAddressCodec
}

// SetGovKeeper wires the gov keeper the removal-vote deferral reads; the app
// calls it once the gov keeper exists, before the chain runs.
func (k *Keeper) SetGovKeeper(govKeeper vaastypes.GovKeeper) {
	k.govKeeper = govKeeper
}

// Logger returns a module-specific logger.
func (k Keeper) Logger(ctx context.Context) log.Logger {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	return sdkCtx.Logger().With("module", "x/"+ibchost.ModuleName+"-"+types.ModuleName)
}

func (k Keeper) SetConsumerGenesis(ctx context.Context, consumerId uint64, gen vaastypes.ConsumerGenesisState) error {
	return k.ConsumerGenesis.Set(ctx, consumerId, gen)
}

func (k Keeper) GetConsumerGenesis(ctx context.Context, consumerId uint64) (vaastypes.ConsumerGenesisState, bool) {
	gen, err := k.ConsumerGenesis.Get(ctx, consumerId)
	if err != nil {
		return vaastypes.ConsumerGenesisState{}, false
	}
	return gen, true
}

func (k Keeper) DeleteConsumerGenesis(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerGenesis.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete consumer genesis: %w", err))
	}
}

func (k Keeper) IncrementValidatorSetUpdateId(ctx context.Context) {
	validatorSetUpdateId := k.GetValidatorSetUpdateId(ctx)
	k.SetValidatorSetUpdateId(ctx, validatorSetUpdateId+1)
}

func (k Keeper) SetValidatorSetUpdateId(ctx context.Context, valUpdateID uint64) {
	if err := k.ValidatorSetUpdateId.Set(ctx, valUpdateID); err != nil {
		panic(fmt.Errorf("failed to set validator set update id: %w", err))
	}
}

func (k Keeper) GetValidatorSetUpdateId(ctx context.Context) (validatorSetUpdateId uint64) {
	val, err := k.ValidatorSetUpdateId.Peek(ctx)
	if err != nil {
		return 0
	}
	return val
}

// GetPendingVSCPackets returns the list of pending ValidatorSetChange packets stored under consumer id
func (k Keeper) GetPendingVSCPackets(ctx context.Context, consumerId uint64) []vaastypes.ValidatorSetChangePacketData {
	packets, err := k.PendingVSCPackets.Get(ctx, consumerId)
	if err != nil {
		return []vaastypes.ValidatorSetChangePacketData{}
	}
	return packets.GetList()
}

// AppendPendingVSCPackets adds the given ValidatorSetChange packet to the list
// of pending ValidatorSetChange packets stored under consumer id
func (k Keeper) AppendPendingVSCPackets(ctx context.Context, consumerId uint64, newPackets ...vaastypes.ValidatorSetChangePacketData) {
	pds := append(k.GetPendingVSCPackets(ctx, consumerId), newPackets...)

	packets := types.ValidatorSetChangePackets{List: pds}
	if err := k.PendingVSCPackets.Set(ctx, consumerId, packets); err != nil {
		panic(fmt.Errorf("failed to append pending VSC packets: %w", err))
	}
}

// DeletePendingVSCPackets deletes the list of pending ValidatorSetChange packets for chain ID
func (k Keeper) DeletePendingVSCPackets(ctx context.Context, consumerId uint64) {
	if err := k.PendingVSCPackets.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete pending VSC packets: %w", err))
	}
}

// SetConsumerClientId sets the client id for the given consumer id.
// The reverse index is automatically maintained by the indexed map.
func (k Keeper) SetConsumerClientId(ctx context.Context, consumerId uint64, clientId string) {
	if err := k.ConsumerClients.Set(ctx, consumerId, clientId); err != nil {
		panic(fmt.Errorf("failed to set consumer id to client id: %w", err))
	}
}

// GetConsumerClientId returns the client id for the given consumer id.
func (k Keeper) GetConsumerClientId(ctx context.Context, consumerId uint64) (string, bool) {
	clientId, err := k.ConsumerClients.Get(ctx, consumerId)
	if err != nil {
		return "", false
	}
	return clientId, true
}

// GetClientIdToConsumerId returns the consumer id associated with this client id
func (k Keeper) GetClientIdToConsumerId(ctx context.Context, clientId string) (uint64, bool) {
	consumerId, err := k.ConsumerClients.Indexes.ByClientId.MatchExact(ctx, clientId)
	if err != nil {
		return 0, false
	}
	return consumerId, true
}

// DeleteConsumerClientId removes from the store the client id for the given consumer id.
// The reverse index is automatically cleaned up by the indexed map.
//
// A consumer with no client mapping is not an error: the indexed map has to read
// the value to unreference the index, so it reports a missing entry, and a
// consumer that never launched never had a client adopted for it (see
// DeleteConsumerChain). Only a genuine store failure panics.
func (k Keeper) DeleteConsumerClientId(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerClients.Remove(ctx, consumerId); err != nil && !errors.Is(err, collections.ErrNotFound) {
		panic(fmt.Errorf("failed to remove consumer id to client id mapping: %w", err))
	}
}

func (k Keeper) BondDenom(ctx sdk.Context) (string, error) {
	return k.stakingKeeper.BondDenom(ctx)
}

// GetAllConsumerIds returns all the existing consumer ids
func (k Keeper) GetAllConsumerIds(ctx context.Context) []uint64 {
	latestConsumerId, found := k.GetConsumerId(ctx)
	if !found {
		return []uint64{}
	}

	consumerIds := make([]uint64, 0, latestConsumerId)
	for i := uint64(0); i < latestConsumerId; i++ {
		consumerIds = append(consumerIds, i)
	}

	return consumerIds
}

// GetAllActiveConsumerIds returns all the consumer ids of chains that are registered, initialized, launched, or paused
func (k Keeper) GetAllActiveConsumerIds(ctx context.Context) []uint64 {
	consumerIds := []uint64{}
	for _, consumerId := range k.GetAllConsumerIds(ctx) {
		if !k.IsConsumerActive(ctx, consumerId) {
			continue
		}
		consumerIds = append(consumerIds, consumerId)
	}
	return consumerIds
}

// GetAllLaunchedConsumerIds returns all consumer ids in the launched phase.
func (k Keeper) GetAllLaunchedConsumerIds(ctx context.Context) []uint64 {
	consumerIds := []uint64{}
	for _, consumerId := range k.GetAllConsumerIds(ctx) {
		if k.GetConsumerPhase(ctx, consumerId) != types.CONSUMER_PHASE_LAUNCHED {
			continue
		}
		consumerIds = append(consumerIds, consumerId)
	}
	return consumerIds
}

func (k Keeper) UnbondingCanComplete(ctx sdk.Context, id uint64) error {
	return k.stakingKeeper.UnbondingCanComplete(ctx, id)
}

func (k Keeper) UnbondingTime(ctx sdk.Context) (time.Duration, error) {
	return k.stakingKeeper.UnbondingTime(ctx)
}

// CreateProviderConsensusValidator creates a new ConsensusValidator from the given staking validator
func (k Keeper) CreateProviderConsensusValidator(ctx sdk.Context, val stakingtypes.Validator) (types.ConsensusValidator, error) {
	consAddr, err := val.GetConsAddr()
	if err != nil {
		return types.ConsensusValidator{}, fmt.Errorf("getting consensus address: %w", err)
	}
	pubKey, err := val.CmtConsPublicKey()
	if err != nil {
		return types.ConsensusValidator{}, fmt.Errorf("getting consensus public key: %w", err)
	}
	valAddr, err := sdk.ValAddressFromBech32(val.GetOperator())
	if err != nil {
		return types.ConsensusValidator{}, fmt.Errorf("getting validator address: %w", err)
	}

	power, err := k.stakingKeeper.GetLastValidatorPower(ctx, valAddr)
	if err != nil {
		return types.ConsensusValidator{}, fmt.Errorf("getting validator power: %w", err)
	}

	return types.ConsensusValidator{
		ProviderConsAddr: consAddr,
		PublicKey:        &pubKey,
		Power:            power,
	}, nil
}

// SetEquivocationEvidenceMinHeight sets the minimum height for a valid consumer equivocation evidence
func (k Keeper) SetEquivocationEvidenceMinHeight(ctx context.Context, consumerId uint64, height uint64) {
	if err := k.EquivocationEvidenceMinHeight.Set(ctx, consumerId, height); err != nil {
		panic(fmt.Errorf("failed to set equivocation evidence min height: %w", err))
	}
}

// GetEquivocationEvidenceMinHeight returns the minimum height for a valid consumer equivocation evidence
func (k Keeper) GetEquivocationEvidenceMinHeight(ctx context.Context, consumerId uint64) uint64 {
	height, err := k.EquivocationEvidenceMinHeight.Get(ctx, consumerId)
	if err != nil {
		return 0
	}
	return height
}

// DeleteEquivocationEvidenceMinHeight deletes the minimum height for a valid consumer equivocation evidence
func (k Keeper) DeleteEquivocationEvidenceMinHeight(ctx context.Context, consumerId uint64) {
	if err := k.EquivocationEvidenceMinHeight.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete equivocation evidence min height: %w", err))
	}
}

// SetConsumerRemovalTime sets the removal time associated with this consumer id
func (k Keeper) SetConsumerRemovalTime(ctx context.Context, consumerId uint64, removalTime time.Time) error {
	buf, err := removalTime.MarshalBinary()
	if err != nil {
		return fmt.Errorf("failed to marshal removal time (%+v) for consumer id (%d): %w", removalTime, consumerId, err)
	}
	if err := k.ConsumerRemovalTime.Set(ctx, consumerId, buf); err != nil {
		return fmt.Errorf("failed to set removal time for consumer id (%d): %w", consumerId, err)
	}
	return nil
}

// GetConsumerRemovalTime returns the removal time associated with the to-be-removed chain with consumer id
func (k Keeper) GetConsumerRemovalTime(ctx context.Context, consumerId uint64) (time.Time, error) {
	buf, err := k.ConsumerRemovalTime.Get(ctx, consumerId)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to retrieve removal time for consumer id (%d): %w", consumerId, err)
	}
	var t time.Time
	if err := t.UnmarshalBinary(buf); err != nil {
		return time.Time{}, fmt.Errorf("failed to unmarshal removal time for consumer id (%d): %w", consumerId, err)
	}
	return t, nil
}

// DeleteConsumerRemovalTime deletes the removal time associated with this consumer id
func (k Keeper) DeleteConsumerRemovalTime(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerRemovalTime.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete removal time for consumer id (%d): %w", consumerId, err))
	}
}

// SetConsumerLastAckTime records the block time of the consumer's most recent successful VSC ack.
func (k Keeper) SetConsumerLastAckTime(ctx context.Context, consumerId uint64, t time.Time) error {
	buf, err := t.MarshalBinary()
	if err != nil {
		return fmt.Errorf("failed to marshal last ack time (%+v) for consumer id (%d): %w", t, consumerId, err)
	}
	return k.ConsumerLastAckTime.Set(ctx, consumerId, buf)
}

// GetConsumerLastAckTime returns the consumer's last successful VSC ack time.
// When absent it returns the current block time, so a consumer is never treated
// as stale before its first recorded ack.
func (k Keeper) GetConsumerLastAckTime(ctx context.Context, consumerId uint64) time.Time {
	buf, err := k.ConsumerLastAckTime.Get(ctx, consumerId)
	if err != nil {
		return sdk.UnwrapSDKContext(ctx).BlockTime()
	}
	var t time.Time
	if err := t.UnmarshalBinary(buf); err != nil {
		return sdk.UnwrapSDKContext(ctx).BlockTime()
	}
	return t
}

func (k Keeper) DeleteConsumerLastAckTime(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerLastAckTime.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete last ack time for consumer id (%d): %w", consumerId, err))
	}
}

func (k Keeper) SetConsumerHighestSentVscId(ctx context.Context, consumerId, vscId uint64) {
	if err := k.ConsumerHighestSentVscId.Set(ctx, consumerId, vscId); err != nil {
		panic(fmt.Errorf("failed to set highest sent vscId for consumer id (%d): %w", consumerId, err))
	}
}

func (k Keeper) GetConsumerHighestSentVscId(ctx context.Context, consumerId uint64) uint64 {
	v, err := k.ConsumerHighestSentVscId.Get(ctx, consumerId)
	if err != nil {
		return 0
	}
	return v
}

func (k Keeper) DeleteConsumerHighestSentVscId(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerHighestSentVscId.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete highest sent vscId for consumer id (%d): %w", consumerId, err))
	}
}

func (k Keeper) SetConsumerHighestAckedVscId(ctx context.Context, consumerId, vscId uint64) {
	if err := k.ConsumerHighestAckedVscId.Set(ctx, consumerId, vscId); err != nil {
		panic(fmt.Errorf("failed to set highest acked vscId for consumer id (%d): %w", consumerId, err))
	}
}

func (k Keeper) GetConsumerHighestAckedVscId(ctx context.Context, consumerId uint64) uint64 {
	v, err := k.ConsumerHighestAckedVscId.Get(ctx, consumerId)
	if err != nil {
		return 0
	}
	return v
}

func (k Keeper) DeleteConsumerHighestAckedVscId(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerHighestAckedVscId.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete highest acked vscId for consumer id (%d): %w", consumerId, err))
	}
}

// timeToBytes converts a time.Time to bytes for use as a key
func timeToBytes(t time.Time) []byte {
	bz, _ := t.MarshalBinary()
	return bz
}

// bytesToTime converts bytes back to time.Time
func bytesToTime(bz []byte) (time.Time, error) {
	var t time.Time
	if err := t.UnmarshalBinary(bz); err != nil {
		return time.Time{}, err
	}
	return t, nil
}

// removeConsumerFromTimeQueue removes consumerId from the ConsumerIds bucket
// stored under ts in queue, deleting the bucket once it empties. Errors if
// the bucket does not contain consumerId.
func removeConsumerFromTimeQueue(ctx context.Context, queue collections.Map[[]byte, types.ConsumerIds], consumerId uint64, ts time.Time) error {
	key := timeToBytes(ts)
	consumers, err := queue.Get(ctx, key)
	if err != nil {
		consumers = types.ConsumerIds{}
	}

	if len(consumers.Ids) == 0 {
		return fmt.Errorf("no consumer ids found for this time: %s", ts.String())
	}

	// find the index of the consumer we want to remove
	index := -1
	for i := 0; i < len(consumers.Ids); i++ {
		if consumers.Ids[i] == consumerId {
			index = i
			break
		}
	}

	if index == -1 {
		return fmt.Errorf("failed to find consumer id (%d)", consumerId)
	}

	if len(consumers.Ids) == 1 {
		return queue.Remove(ctx, key)
	}

	return queue.Set(ctx, key, types.ConsumerIds{
		Ids: append(consumers.Ids[:index], consumers.Ids[index+1:]...),
	})
}

// GetConsumersToBeLaunched returns all the consumer ids of chains stored under this spawn time
func (k Keeper) GetConsumersToBeLaunched(ctx context.Context, spawnTime time.Time) (types.ConsumerIds, error) {
	key := timeToBytes(spawnTime)
	consumerIds, err := k.SpawnTimeToConsumerIds.Get(ctx, key)
	if err != nil {
		return types.ConsumerIds{}, nil
	}
	return consumerIds, nil
}

// AppendConsumerToBeLaunched appends the provider consumer id for the given spawn time
func (k Keeper) AppendConsumerToBeLaunched(ctx context.Context, consumerId uint64, spawnTime time.Time) error {
	consumers, err := k.GetConsumersToBeLaunched(ctx, spawnTime)
	if err != nil {
		return err
	}

	consumersWithAppend := types.ConsumerIds{
		Ids: append(consumers.Ids, consumerId),
	}

	key := timeToBytes(spawnTime)
	return k.SpawnTimeToConsumerIds.Set(ctx, key, consumersWithAppend)
}

// RemoveConsumerToBeLaunched removes consumer id from if stored for this specific spawn time
func (k Keeper) RemoveConsumerToBeLaunched(ctx context.Context, consumerId uint64, spawnTime time.Time) error {
	return removeConsumerFromTimeQueue(ctx, k.SpawnTimeToConsumerIds, consumerId, spawnTime)
}

// DeleteAllConsumersToBeLaunched deletes all consumer to be launched at this specific spawn time
func (k Keeper) DeleteAllConsumersToBeLaunched(ctx context.Context, spawnTime time.Time) {
	key := timeToBytes(spawnTime)
	if err := k.SpawnTimeToConsumerIds.Remove(ctx, key); err != nil {
		panic(fmt.Errorf("failed to delete consumers to be launched: %w", err))
	}
}

// GetConsumersToBeRemoved returns all the consumer ids of chains stored under this removal time
func (k Keeper) GetConsumersToBeRemoved(ctx context.Context, removalTime time.Time) (types.ConsumerIds, error) {
	key := timeToBytes(removalTime)
	consumerIds, err := k.RemovalTimeToConsumerIds.Get(ctx, key)
	if err != nil {
		return types.ConsumerIds{}, nil
	}
	return consumerIds, nil
}

// AppendConsumerToBeRemoved appends the provider consumer id for the given removal time
func (k Keeper) AppendConsumerToBeRemoved(ctx context.Context, consumerId uint64, removalTime time.Time) error {
	consumers, err := k.GetConsumersToBeRemoved(ctx, removalTime)
	if err != nil {
		return err
	}

	consumersWithAppend := types.ConsumerIds{
		Ids: append(consumers.Ids, consumerId),
	}

	key := timeToBytes(removalTime)
	return k.RemovalTimeToConsumerIds.Set(ctx, key, consumersWithAppend)
}

// DeleteAllConsumersToBeRemoved deletes all consumer to be removed at this specific removal time
func (k Keeper) DeleteAllConsumersToBeRemoved(ctx context.Context, removalTime time.Time) {
	key := timeToBytes(removalTime)
	if err := k.RemovalTimeToConsumerIds.Remove(ctx, key); err != nil {
		panic(fmt.Errorf("failed to delete consumers to be removed: %w", err))
	}
}

// SetConsumerPauseExpirationTime sets the time at which a PAUSED consumer will be
// auto-stopped if the pause has not otherwise been resolved by then.
func (k Keeper) SetConsumerPauseExpirationTime(ctx context.Context, consumerId uint64, expirationTime time.Time) error {
	buf, err := expirationTime.MarshalBinary()
	if err != nil {
		return fmt.Errorf("failed to marshal pause expiration time (%+v) for consumer id (%d): %w", expirationTime, consumerId, err)
	}
	if err := k.ConsumerPauseExpirationTime.Set(ctx, consumerId, buf); err != nil {
		return fmt.Errorf("failed to set pause expiration time for consumer id (%d): %w", consumerId, err)
	}
	return nil
}

// GetConsumerPauseExpirationTime returns the auto-stop time scheduled for a paused consumer.
func (k Keeper) GetConsumerPauseExpirationTime(ctx context.Context, consumerId uint64) (time.Time, error) {
	buf, err := k.ConsumerPauseExpirationTime.Get(ctx, consumerId)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to retrieve pause expiration time for consumer id (%d): %w", consumerId, err)
	}
	var t time.Time
	if err := t.UnmarshalBinary(buf); err != nil {
		return time.Time{}, fmt.Errorf("failed to unmarshal pause expiration time for consumer id (%d): %w", consumerId, err)
	}
	return t, nil
}

// DeleteConsumerPauseExpirationTime deletes the scheduled auto-stop time for a consumer.
func (k Keeper) DeleteConsumerPauseExpirationTime(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerPauseExpirationTime.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete pause expiration time for consumer id (%d): %w", consumerId, err))
	}
}

// SetConsumerPauseReason records why consumerId is paused.
func (k Keeper) SetConsumerPauseReason(ctx context.Context, consumerId uint64, reason types.PauseReason) error {
	return k.ConsumerPauseReason.Set(ctx, consumerId, int32(reason))
}

// GetConsumerPauseReason returns why consumerId is paused, or
// PAUSE_REASON_UNSPECIFIED when it is not paused.
func (k Keeper) GetConsumerPauseReason(ctx context.Context, consumerId uint64) types.PauseReason {
	reason, err := k.ConsumerPauseReason.Get(ctx, consumerId)
	if err != nil {
		return types.PAUSE_REASON_UNSPECIFIED
	}
	return types.PauseReason(reason)
}

// DeleteConsumerPauseReason forgets why consumerId was paused.
func (k Keeper) DeleteConsumerPauseReason(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerPauseReason.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete pause reason for consumer id (%d): %w", consumerId, err))
	}
}

// SetConsumerPausedAt records when consumerId was paused.
func (k Keeper) SetConsumerPausedAt(ctx context.Context, consumerId uint64, pausedAt time.Time) error {
	buf, err := pausedAt.MarshalBinary()
	if err != nil {
		return fmt.Errorf("failed to marshal paused-at time (%+v) for consumer id (%d): %w", pausedAt, consumerId, err)
	}
	if err := k.ConsumerPausedAt.Set(ctx, consumerId, buf); err != nil {
		return fmt.Errorf("failed to set paused-at time for consumer id (%d): %w", consumerId, err)
	}
	return nil
}

// GetConsumerPausedAt returns when consumerId was paused; an error wrapping
// collections.ErrNotFound when it is not paused.
func (k Keeper) GetConsumerPausedAt(ctx context.Context, consumerId uint64) (time.Time, error) {
	buf, err := k.ConsumerPausedAt.Get(ctx, consumerId)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to retrieve paused-at time for consumer id (%d): %w", consumerId, err)
	}
	var t time.Time
	if err := t.UnmarshalBinary(buf); err != nil {
		return time.Time{}, fmt.Errorf("failed to unmarshal paused-at time for consumer id (%d): %w", consumerId, err)
	}
	return t, nil
}

// DeleteConsumerPausedAt forgets when consumerId was paused.
func (k Keeper) DeleteConsumerPausedAt(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerPausedAt.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete paused-at time for consumer id (%d): %w", consumerId, err))
	}
}

// SetConsumerForkKnownAt records when the provider learned that consumerId,
// paused for a light-client attack, forked.
func (k Keeper) SetConsumerForkKnownAt(ctx context.Context, consumerId uint64, forkKnownAt time.Time) error {
	buf, err := forkKnownAt.MarshalBinary()
	if err != nil {
		return fmt.Errorf("failed to marshal fork-known-at time (%+v) for consumer id (%d): %w", forkKnownAt, consumerId, err)
	}
	if err := k.ConsumerForkKnownAt.Set(ctx, consumerId, buf); err != nil {
		return fmt.Errorf("failed to set fork-known-at time for consumer id (%d): %w", consumerId, err)
	}
	return nil
}

// GetConsumerForkKnownAt returns when the provider learned that consumerId
// forked; an error wrapping collections.ErrNotFound when it is not paused for
// a light-client attack.
func (k Keeper) GetConsumerForkKnownAt(ctx context.Context, consumerId uint64) (time.Time, error) {
	buf, err := k.ConsumerForkKnownAt.Get(ctx, consumerId)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to retrieve fork-known-at time for consumer id (%d): %w", consumerId, err)
	}
	var t time.Time
	if err := t.UnmarshalBinary(buf); err != nil {
		return time.Time{}, fmt.Errorf("failed to unmarshal fork-known-at time for consumer id (%d): %w", consumerId, err)
	}
	return t, nil
}

// DeleteConsumerForkKnownAt forgets when the provider learned that
// consumerId forked.
func (k Keeper) DeleteConsumerForkKnownAt(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerForkKnownAt.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete fork-known-at time for consumer id (%d): %w", consumerId, err))
	}
}

// SetConsumerClientRecoveredSinceFork records that the client of consumerId,
// paused for a light-client attack, was seen Active after the fork became
// known.
func (k Keeper) SetConsumerClientRecoveredSinceFork(ctx context.Context, consumerId uint64) error {
	return k.ConsumerClientRecoveredSinceFork.Set(ctx, consumerId)
}

// IsConsumerClientRecoveredSinceFork reports whether the client of
// consumerId was seen Active since its fork became known.
func (k Keeper) IsConsumerClientRecoveredSinceFork(ctx context.Context, consumerId uint64) (bool, error) {
	recovered, err := k.ConsumerClientRecoveredSinceFork.Has(ctx, consumerId)
	if err != nil {
		return false, fmt.Errorf("failed to read the client-recovered mark for consumer id (%d): %w", consumerId, err)
	}
	return recovered, nil
}

// DeleteConsumerClientRecoveredSinceFork forgets that the client of
// consumerId was seen Active since its fork became known.
func (k Keeper) DeleteConsumerClientRecoveredSinceFork(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerClientRecoveredSinceFork.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete the client-recovered mark for consumer id (%d): %w", consumerId, err))
	}
}

// GetConsumersToBeAutoStopped returns all the consumer ids scheduled to be
// auto-stopped (see BeginBlockAutoStopPausedConsumers) at this expiration time.
func (k Keeper) GetConsumersToBeAutoStopped(ctx context.Context, expirationTime time.Time) (types.ConsumerIds, error) {
	key := timeToBytes(expirationTime)
	consumerIds, err := k.PauseExpirationTimeToConsumerIds.Get(ctx, key)
	if err != nil {
		return types.ConsumerIds{}, nil
	}
	return consumerIds, nil
}

// AppendConsumerToBeAutoStopped schedules consumerId to be auto-stopped at expirationTime.
func (k Keeper) AppendConsumerToBeAutoStopped(ctx context.Context, consumerId uint64, expirationTime time.Time) error {
	consumers, err := k.GetConsumersToBeAutoStopped(ctx, expirationTime)
	if err != nil {
		return err
	}

	consumersWithAppend := types.ConsumerIds{
		Ids: append(consumers.Ids, consumerId),
	}

	key := timeToBytes(expirationTime)
	return k.PauseExpirationTimeToConsumerIds.Set(ctx, key, consumersWithAppend)
}

// RemoveConsumerToBeAutoStopped removes consumerId from the pause-expiration
// time bucket for expirationTime, mirroring RemoveConsumerToBeLaunched for the
// spawn-time queue.
func (k Keeper) RemoveConsumerToBeAutoStopped(ctx context.Context, consumerId uint64, expirationTime time.Time) error {
	return removeConsumerFromTimeQueue(ctx, k.PauseExpirationTimeToConsumerIds, consumerId, expirationTime)
}

// DeleteAllConsumersToBeAutoStopped deletes all consumers scheduled to be
// auto-stopped at this specific expiration time.
func (k Keeper) DeleteAllConsumersToBeAutoStopped(ctx context.Context, expirationTime time.Time) {
	key := timeToBytes(expirationTime)
	if err := k.PauseExpirationTimeToConsumerIds.Remove(ctx, key); err != nil {
		panic(fmt.Errorf("failed to delete consumers to be auto-stopped: %w", err))
	}
}

// CancelConsumerPauseExpiration clears any scheduled auto-stop for a
// consumer: it removes both the per-consumer ConsumerPauseExpirationTime
// entry and, if still present, the consumer's id from the
// PauseExpirationTimeToConsumerIds time bucket for that expiration time. It
// is a no-op when the consumer has no scheduled auto-stop, e.g. it was never
// paused.
//
// Bucket membership is checked before removal rather than removed
// unconditionally because the bucket entry is not always still there: the
// auto-stop path (BeginBlockAutoStopPausedConsumers, via
// StopAndPrepareForConsumerRemoval) calls this after already consuming and
// deleting the whole bucket entry for the matured expiration time, so in
// that path the id is legitimately already gone from the bucket. Skipping
// the removal when the id is absent lets that call remain a clean no-op
// instead of erroring on a bucket entry that was expected to be gone.
func (k Keeper) CancelConsumerPauseExpiration(ctx context.Context, consumerId uint64) error {
	expirationTime, err := k.GetConsumerPauseExpirationTime(ctx, consumerId)
	if err != nil {
		return nil
	}

	consumers, err := k.GetConsumersToBeAutoStopped(ctx, expirationTime)
	if err != nil {
		return fmt.Errorf("getting consumers scheduled to be auto-stopped at %s: %w", expirationTime.String(), err)
	}
	for _, id := range consumers.Ids {
		if id == consumerId {
			if err := k.RemoveConsumerToBeAutoStopped(ctx, consumerId, expirationTime); err != nil {
				return fmt.Errorf("removing consumer %d from pause-expiration bucket: %w", consumerId, err)
			}
			break
		}
	}

	k.DeleteConsumerPauseExpirationTime(ctx, consumerId)

	return nil
}

// Key assignment methods using collections

// GetValidatorConsumerPubKey returns a validator's public key assigned for a consumer chain
func (k Keeper) GetValidatorConsumerPubKey(
	ctx context.Context,
	consumerId uint64,
	providerAddr types.ProviderConsAddress,
) (consumerKey tmprotocrypto.PublicKey, found bool) {
	bz, err := k.ValidatorConsumerPubKey.Get(ctx, collections.Join(consumerId, providerAddr.ToSdkConsAddr().Bytes()))
	if err != nil {
		return consumerKey, false
	}
	if err := consumerKey.Unmarshal(bz); err != nil {
		panic(fmt.Sprintf("failed to unmarshal consumer key: %v", err))
	}
	return consumerKey, true
}

// SetValidatorConsumerPubKey sets a validator's public key assigned for a consumer chain
func (k Keeper) SetValidatorConsumerPubKey(
	ctx context.Context,
	consumerId uint64,
	providerAddr types.ProviderConsAddress,
	consumerKey tmprotocrypto.PublicKey,
) {
	bz, err := consumerKey.Marshal()
	if err != nil {
		panic(fmt.Sprintf("failed to marshal consumer key: %v", err))
	}
	if err := k.ValidatorConsumerPubKey.Set(ctx, collections.Join(consumerId, providerAddr.ToSdkConsAddr().Bytes()), bz); err != nil {
		panic(fmt.Errorf("failed to set validator consumer pub key: %w", err))
	}
}

// DeleteValidatorConsumerPubKey deletes a validator's public key assigned for a consumer chain
func (k Keeper) DeleteValidatorConsumerPubKey(ctx context.Context, consumerId uint64, providerAddr types.ProviderConsAddress) {
	if err := k.ValidatorConsumerPubKey.Remove(ctx, collections.Join(consumerId, providerAddr.ToSdkConsAddr().Bytes())); err != nil {
		panic(fmt.Errorf("failed to delete validator consumer pub key: %w", err))
	}
}

// GetAllValidatorConsumerPubKeys gets all the validators public keys assigned for a consumer chain
func (k Keeper) GetAllValidatorConsumerPubKeys(ctx context.Context, consumerId *uint64) (validatorConsumerPubKeys []types.ValidatorConsumerPubKey) {
	var iter collections.Iterator[collections.Pair[uint64, []byte], []byte]
	var err error

	if consumerId == nil {
		iter, err = k.ValidatorConsumerPubKey.Iterate(ctx, nil)
	} else {
		iter, err = k.ValidatorConsumerPubKey.Iterate(ctx, collections.NewPrefixedPairRange[uint64, []byte](*consumerId))
	}
	if err != nil {
		return validatorConsumerPubKeys
	}
	defer iter.Close()

	for ; iter.Valid(); iter.Next() {
		kv, err := iter.KeyValue()
		if err != nil {
			continue
		}
		var consumerKey tmprotocrypto.PublicKey
		if err := consumerKey.Unmarshal(kv.Value); err != nil {
			panic(fmt.Sprintf("failed to unmarshal consumer key: %v", err))
		}
		validatorConsumerPubKeys = append(validatorConsumerPubKeys, types.ValidatorConsumerPubKey{
			ConsumerId:   kv.Key.K1(),
			ProviderAddr: kv.Key.K2(),
			ConsumerKey:  &consumerKey,
		})
	}

	return validatorConsumerPubKeys
}

// GetValidatorByConsumerAddr returns a validator's consensus address on the provider
// given the validator's consensus address on a consumer
func (k Keeper) GetValidatorByConsumerAddr(
	ctx context.Context,
	consumerId uint64,
	consumerAddr types.ConsumerConsAddress,
) (providerAddr types.ProviderConsAddress, found bool) {
	bz, err := k.ValidatorByConsumerAddr.Get(ctx, collections.Join(consumerId, consumerAddr.ToSdkConsAddr().Bytes()))
	if err != nil {
		return providerAddr, false
	}
	providerAddr = types.NewProviderConsAddress(bz)
	return providerAddr, true
}

// SetValidatorByConsumerAddr sets the mapping from a validator's consensus address on a consumer
// to the validator's consensus address on the provider
func (k Keeper) SetValidatorByConsumerAddr(
	ctx context.Context,
	consumerId uint64,
	consumerAddr types.ConsumerConsAddress,
	providerAddr types.ProviderConsAddress,
) {
	if err := k.ValidatorByConsumerAddr.Set(ctx, collections.Join(consumerId, consumerAddr.ToSdkConsAddr().Bytes()), providerAddr.ToSdkConsAddr().Bytes()); err != nil {
		panic(fmt.Errorf("failed to set validator by consumer addr: %w", err))
	}
}

// DeleteValidatorByConsumerAddr deletes the mapping from a validator's consensus address on a consumer
// to the validator's consensus address on the provider
func (k Keeper) DeleteValidatorByConsumerAddr(ctx context.Context, consumerId uint64, consumerAddr types.ConsumerConsAddress) {
	if err := k.ValidatorByConsumerAddr.Remove(ctx, collections.Join(consumerId, consumerAddr.ToSdkConsAddr().Bytes())); err != nil {
		panic(fmt.Errorf("failed to delete validator by consumer addr: %w", err))
	}
}

// GetAllValidatorsByConsumerAddr gets all the mappings from consensus addresses on consumer chains
// to consensus addresses on the provider chain
func (k Keeper) GetAllValidatorsByConsumerAddr(ctx context.Context, consumerId *uint64) (validatorConsumerAddrs []types.ValidatorByConsumerAddr) {
	var iter collections.Iterator[collections.Pair[uint64, []byte], []byte]
	var err error

	if consumerId == nil {
		iter, err = k.ValidatorByConsumerAddr.Iterate(ctx, nil)
	} else {
		iter, err = k.ValidatorByConsumerAddr.Iterate(ctx, collections.NewPrefixedPairRange[uint64, []byte](*consumerId))
	}
	if err != nil {
		return validatorConsumerAddrs
	}
	defer iter.Close()

	for ; iter.Valid(); iter.Next() {
		kv, err := iter.KeyValue()
		if err != nil {
			continue
		}
		consumerAddr := types.NewConsumerConsAddress(kv.Key.K2())
		providerAddr := types.NewProviderConsAddress(kv.Value)

		validatorConsumerAddrs = append(validatorConsumerAddrs, types.ValidatorByConsumerAddr{
			ConsumerAddr: consumerAddr.ToSdkConsAddr(),
			ProviderAddr: providerAddr.ToSdkConsAddr(),
			ConsumerId:   kv.Key.K1(),
		})
	}

	return validatorConsumerAddrs
}

// AppendConsumerAddrsToPrune appends a consumer validator address to the list of consumer addresses
// that can be pruned once the block time is at least pruneTs.
func (k Keeper) AppendConsumerAddrsToPrune(
	ctx context.Context,
	consumerId uint64,
	pruneTs time.Time,
	consumerAddr types.ConsumerConsAddress,
) {
	key := collections.Join(consumerId, timeToBytes(pruneTs))
	addrList, err := k.ConsumerAddrsToPrune.Get(ctx, key)
	if err != nil {
		addrList = types.AddressList{}
	}
	addrList.Addresses = append(addrList.Addresses, consumerAddr.ToSdkConsAddr())
	if err := k.ConsumerAddrsToPrune.Set(ctx, key, addrList); err != nil {
		panic(fmt.Errorf("failed to append consumer addrs to prune: %w", err))
	}
}

// GetConsumerAddrsToPrune returns the list of consumer addresses to prune stored under timestamp ts.
func (k Keeper) GetConsumerAddrsToPrune(
	ctx context.Context,
	consumerId uint64,
	ts time.Time,
) (consumerAddrsToPrune types.AddressList) {
	key := collections.Join(consumerId, timeToBytes(ts))
	addrList, err := k.ConsumerAddrsToPrune.Get(ctx, key)
	if err != nil {
		return types.AddressList{}
	}
	return addrList
}

// DeleteConsumerAddrsToPrune deletes the list of consumer addresses mapped to a timestamp
func (k Keeper) DeleteConsumerAddrsToPrune(ctx context.Context, consumerId uint64, pruneTs time.Time) {
	key := collections.Join(consumerId, timeToBytes(pruneTs))
	if err := k.ConsumerAddrsToPrune.Remove(ctx, key); err != nil {
		panic(fmt.Errorf("failed to delete consumer addrs to prune: %w", err))
	}
}

// GetAllConsumerAddrsToPrune gets all consumer addresses that can be eventually pruned for a given consumerId.
func (k Keeper) GetAllConsumerAddrsToPrune(ctx context.Context, consumerId uint64) (consumerAddrsToPrune []types.ConsumerAddrsToPrune) {
	iter, err := k.ConsumerAddrsToPrune.Iterate(ctx, collections.NewPrefixedPairRange[uint64, []byte](consumerId))
	if err != nil {
		return consumerAddrsToPrune
	}
	defer iter.Close()

	for ; iter.Valid(); iter.Next() {
		kv, err := iter.KeyValue()
		if err != nil {
			continue
		}
		ts, err := bytesToTime(kv.Key.K2())
		if err != nil {
			continue
		}
		consumerAddrsToPrune = append(consumerAddrsToPrune, types.ConsumerAddrsToPrune{
			PruneTs:       ts,
			ConsumerAddrs: &kv.Value,
			ConsumerId:    consumerId,
		})
	}

	return consumerAddrsToPrune
}

// ConsumeConsumerAddrsToPrune returns the list of consumer addresses that can be pruned at timestamp ts.
// The returned addresses are removed from the store.
func (k Keeper) ConsumeConsumerAddrsToPrune(
	ctx context.Context,
	consumerId uint64,
	ts time.Time,
) (consumerAddrsToPrune types.AddressList) {
	iter, err := k.ConsumerAddrsToPrune.Iterate(ctx, collections.NewPrefixedPairRange[uint64, []byte](consumerId))
	if err != nil {
		return consumerAddrsToPrune
	}
	defer iter.Close()

	var keysToDel []collections.Pair[uint64, []byte]
	for ; iter.Valid(); iter.Next() {
		kv, err := iter.KeyValue()
		if err != nil {
			continue
		}
		pruneTs, err := bytesToTime(kv.Key.K2())
		if err != nil {
			k.Logger(ctx).Error("bytesToTime failed", "error", err.Error())
			continue
		}
		if pruneTs.After(ts) {
			continue
		}

		keysToDel = append(keysToDel, kv.Key)
		consumerAddrsToPrune.Addresses = append(consumerAddrsToPrune.Addresses, kv.Value.Addresses...)
	}

	for _, key := range keysToDel {
		if err := k.ConsumerAddrsToPrune.Remove(ctx, key); err != nil {
			k.Logger(ctx).Error("failed to delete consumer addr to prune", "error", err.Error())
		}
	}

	return consumerAddrsToPrune
}

// Validator set storage methods using collections

// SetConsumerValidator sets provided consumer `validator` on the consumer chain with `consumerId`
func (k Keeper) SetConsumerValidator(
	ctx context.Context,
	consumerId uint64,
	validator types.ConsensusValidator,
) error {
	return k.ConsumerValidators.Set(ctx, collections.Join(consumerId, validator.ProviderConsAddr), validator)
}

// GetConsumerValidator returns the consumer validator with `providerAddr` if it exists for chain with `consumerId`
func (k Keeper) GetConsumerValidator(ctx context.Context, consumerId uint64, providerAddr types.ProviderConsAddress) (types.ConsensusValidator, bool) {
	validator, err := k.ConsumerValidators.Get(ctx, collections.Join(consumerId, providerAddr.ToSdkConsAddr().Bytes()))
	if err != nil {
		return types.ConsensusValidator{}, false
	}
	return validator, true
}

// IsConsumerValidator returns `true` if the consumer validator with `providerAddr` exists for chain with `consumerId`
func (k Keeper) IsConsumerValidator(ctx context.Context, consumerId uint64, providerAddr types.ProviderConsAddress) bool {
	has, err := k.ConsumerValidators.Has(ctx, collections.Join(consumerId, providerAddr.ToSdkConsAddr().Bytes()))
	if err != nil {
		return false
	}
	return has
}

// DeleteConsumerValidator removes the consumer validator with `providerAddr` from
// chain with `consumerId`
func (k Keeper) DeleteConsumerValidator(
	ctx context.Context,
	consumerId uint64,
	providerConsAddr types.ProviderConsAddress,
) {
	if err := k.ConsumerValidators.Remove(ctx, collections.Join(consumerId, providerConsAddr.ToSdkConsAddr().Bytes())); err != nil {
		panic(fmt.Errorf("failed to delete consumer validator: %w", err))
	}
}

// GetConsumerValSet returns all the consumer validators for chain with `consumerId`
func (k Keeper) GetConsumerValSet(
	ctx context.Context,
	consumerId uint64,
) ([]types.ConsensusValidator, error) {
	var validators []types.ConsensusValidator
	iter, err := k.ConsumerValidators.Iterate(ctx, collections.NewPrefixedPairRange[uint64, []byte](consumerId))
	if err != nil {
		return validators, err
	}
	defer iter.Close()

	for ; iter.Valid(); iter.Next() {
		val, err := iter.Value()
		if err != nil {
			return validators, err
		}
		validators = append(validators, val)
	}

	return validators, nil
}

// SetConsumerValSet resets the current consumer validators with the `nextValidators`.
func (k Keeper) SetConsumerValSet(ctx context.Context, consumerId uint64, nextValidators []types.ConsensusValidator) error {
	// First delete existing validators
	k.DeleteConsumerValSet(ctx, consumerId)

	// Then set new validators
	for _, val := range nextValidators {
		if err := k.SetConsumerValidator(ctx, consumerId, val); err != nil {
			return err
		}
	}
	return nil
}

// DeleteConsumerValSet deletes all the stored consumer validators for chain with `consumerId`
func (k Keeper) DeleteConsumerValSet(ctx context.Context, consumerId uint64) {
	iter, err := k.ConsumerValidators.Iterate(ctx, collections.NewPrefixedPairRange[uint64, []byte](consumerId))
	if err != nil {
		return
	}
	defer iter.Close()

	var keysToDel []collections.Pair[uint64, []byte]
	for ; iter.Valid(); iter.Next() {
		key, err := iter.Key()
		if err != nil {
			continue
		}
		keysToDel = append(keysToDel, key)
	}

	for _, key := range keysToDel {
		if err := k.ConsumerValidators.Remove(ctx, key); err != nil {
			panic(fmt.Errorf("failed to delete consumer validator: %w", err))
		}
	}
}

// SetLastProviderConsensusValSet resets the stored last validator set sent to the consensus engine on the provider
// to the provided next validators.
func (k Keeper) SetLastProviderConsensusValSet(ctx context.Context, nextValidators []types.ConsensusValidator) error {
	// First delete existing validators
	iter, err := k.LastProviderConsensusVals.Iterate(ctx, nil)
	if err != nil {
		return err
	}
	var keysToDel [][]byte
	for ; iter.Valid(); iter.Next() {
		key, err := iter.Key()
		if err != nil {
			continue
		}
		keysToDel = append(keysToDel, key)
	}
	iter.Close()

	for _, key := range keysToDel {
		if err := k.LastProviderConsensusVals.Remove(ctx, key); err != nil {
			return err
		}
	}

	// Then set new validators
	for _, val := range nextValidators {
		if err := k.LastProviderConsensusVals.Set(ctx, val.ProviderConsAddr, val); err != nil {
			return err
		}
	}
	return nil
}

// GetLastProviderConsensusValSet returns the last stored validator set sent to
// the consensus engine on the provider
func (k Keeper) GetLastProviderConsensusValSet(ctx context.Context) ([]types.ConsensusValidator, error) {
	var validators []types.ConsensusValidator
	iter, err := k.LastProviderConsensusVals.Iterate(ctx, nil)
	if err != nil {
		return validators, err
	}
	defer iter.Close()

	for ; iter.Valid(); iter.Next() {
		val, err := iter.Value()
		if err != nil {
			return validators, err
		}
		validators = append(validators, val)
	}

	return validators, nil
}
