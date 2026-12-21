package keeper_test

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	abci "github.com/cometbft/cometbft/abci/types"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	ibctmtypes "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"

	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	cryptotestutil "github.com/allinbits/vaas/testutil/crypto"
	testkeeper "github.com/allinbits/vaas/testutil/keeper"
	providertypes "github.com/allinbits/vaas/x/vaas/provider/types"
	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

func TestExportGenesis_ConsumerWithoutGenesis(t *testing.T) {
	pk, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrl.Finish()

	pk.SetParams(ctx, providertypes.DefaultParams())

	consumerId := pk.FetchAndIncrementConsumerId(ctx)
	pk.SetConsumerChainId(ctx, consumerId, fmt.Sprintf("chain-%d", consumerId))
	pk.SetConsumerPhase(ctx, consumerId, providertypes.CONSUMER_PHASE_REGISTERED)

	genState := pk.ExportGenesis(ctx)
	require.NotNil(t, genState)
	require.Len(t, genState.ConsumerStates, 1)
	require.Equal(t, fmt.Sprintf("chain-%d", consumerId), genState.ConsumerStates[0].ChainId)
	require.Equal(t, providertypes.CONSUMER_PHASE_REGISTERED, genState.ConsumerStates[0].Phase)
	require.Equal(t, "", genState.ConsumerStates[0].ClientId)
}

func TestExportGenesis_InitializedConsumerWithoutGenesis(t *testing.T) {
	pk, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrl.Finish()

	pk.SetParams(ctx, providertypes.DefaultParams())

	consumerId := pk.FetchAndIncrementConsumerId(ctx)
	pk.SetConsumerChainId(ctx, consumerId, fmt.Sprintf("chain-%d", consumerId))
	pk.SetConsumerPhase(ctx, consumerId, providertypes.CONSUMER_PHASE_INITIALIZED)

	genState := pk.ExportGenesis(ctx)
	require.NotNil(t, genState)
	require.Len(t, genState.ConsumerStates, 1)
	require.Equal(t, fmt.Sprintf("chain-%d", consumerId), genState.ConsumerStates[0].ChainId)
	require.Equal(t, providertypes.CONSUMER_PHASE_INITIALIZED, genState.ConsumerStates[0].Phase)
}

func TestExportGenesisIncludesNewFields(t *testing.T) {
	pk, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrl.Finish()

	owner := sdk.AccAddress([]byte("vaas-test-owner-1234")).String()
	metadata := providertypes.ConsumerMetadata{Name: "n", Description: "d", Metadata: "m"}
	initParams := providertypes.ConsumerInitializationParameters{
		InitialHeight:     clienttypes.Height{RevisionNumber: 0, RevisionHeight: 42},
		GenesisHash:       []byte("g"),
		BinaryHash:        []byte("b"),
		SpawnTime:         time.Unix(1_700_000_000, 0).UTC(),
		UnbondingPeriod:   time.Hour,
		VaasTimeoutPeriod: time.Hour,
		HistoricalEntries: 10,
	}
	removalTime := time.Unix(1_800_000_000, 0).UTC()
	lastAckTime := time.Unix(1_850_000_000, 0).UTC()
	cg := launchedConsumerGenesis()

	// Chain IDs use a non-numeric suffix so ParseChainID returns revision 0 for
	// all of them, letting a single initParams (RevisionNumber: 0) pass Validate().
	chainIDs := []string{"consumer-alpha", "consumer-beta", "consumer-gamma", "consumer-delta", "consumer-epsilon"}

	// Allocate five consumer ids ("0".."4") and set their chain ids.
	for i := range 5 {
		id := pk.FetchAndIncrementConsumerId(ctx)
		pk.SetConsumerChainId(ctx, id, chainIDs[i])
	}

	// id 0 REGISTERED.
	pk.SetConsumerPhase(ctx, 0, providertypes.CONSUMER_PHASE_REGISTERED)
	pk.SetConsumerOwnerAddress(ctx, 0, owner)
	require.NoError(t, pk.SetConsumerMetadata(ctx, 0, metadata))

	// id 1 INITIALIZED.
	pk.SetConsumerPhase(ctx, 1, providertypes.CONSUMER_PHASE_INITIALIZED)
	pk.SetConsumerOwnerAddress(ctx, 1, owner)
	require.NoError(t, pk.SetConsumerMetadata(ctx, 1, metadata))
	require.NoError(t, pk.SetConsumerInitializationParameters(ctx, 1, initParams))

	// id 2 LAUNCHED.
	pk.SetConsumerPhase(ctx, 2, providertypes.CONSUMER_PHASE_LAUNCHED)
	pk.SetConsumerOwnerAddress(ctx, 2, owner)
	require.NoError(t, pk.SetConsumerMetadata(ctx, 2, metadata))
	require.NoError(t, pk.SetConsumerInitializationParameters(ctx, 2, initParams))
	pk.SetConsumerClientId(ctx, 2, "07-tendermint-0")
	require.NoError(t, pk.SetConsumerGenesis(ctx, 2, cg))
	require.NoError(t, pk.SetConsumerLastAckTime(ctx, 2, lastAckTime))
	pk.SetConsumerHighestSentVscId(ctx, 2, 9)
	pk.SetConsumerHighestAckedVscId(ctx, 2, 8)

	// id 3 STOPPED.
	pk.SetConsumerPhase(ctx, 3, providertypes.CONSUMER_PHASE_STOPPED)
	pk.SetConsumerOwnerAddress(ctx, 3, owner)
	require.NoError(t, pk.SetConsumerMetadata(ctx, 3, metadata))
	require.NoError(t, pk.SetConsumerInitializationParameters(ctx, 3, initParams))
	pk.SetConsumerClientId(ctx, 3, "07-tendermint-1")
	require.NoError(t, pk.SetConsumerGenesis(ctx, 3, cg))
	require.NoError(t, pk.SetConsumerRemovalTime(ctx, 3, removalTime))

	// id 4 DELETED: the teardown released its chain id (see
	// DeleteConsumerChain), so the exported tombstone carries none.
	pk.SetConsumerPhase(ctx, 4, providertypes.CONSUMER_PHASE_DELETED)
	pk.SetConsumerOwnerAddress(ctx, 4, owner)
	require.NoError(t, pk.SetConsumerMetadata(ctx, 4, metadata))
	require.NoError(t, pk.SetConsumerInitializationParameters(ctx, 4, initParams))
	pk.DeleteConsumerChainId(ctx, 4)

	pk.SetParams(ctx, providertypes.DefaultParams())
	pk.SetValidatorSetUpdateId(ctx, 1)

	got := pk.ExportGenesis(ctx)
	require.NoError(t, got.Validate())

	require.Len(t, got.ConsumerStates, 5, "all five phases must be exported (including DELETED)")

	byID := map[string]providertypes.ConsumerState{}
	for _, cs := range got.ConsumerStates {
		byID[cs.ChainId] = cs
	}

	// The deleted consumer no longer has a chain id, so it is keyed by "".
	for _, id := range chainIDs[:4] {
		cs, ok := byID[id]
		require.True(t, ok, "consumer %s missing from export", id)
		require.Equal(t, owner, cs.OwnerAddress, "owner missing on consumer %s", id)
		require.NotNil(t, cs.Metadata, "metadata missing on consumer %s", id)
	}

	require.Nil(t, byID["consumer-alpha"].InitParams, "REGISTERED must not have init_params")
	require.NotNil(t, byID["consumer-beta"].InitParams, "INITIALIZED must have init_params")
	require.Equal(t, "07-tendermint-0", byID["consumer-gamma"].ClientId, "LAUNCHED must have client_id")
	require.NotNil(t, byID["consumer-delta"].RemovalTime, "STOPPED must carry removal_time")
	require.Equal(t, removalTime, *byID["consumer-delta"].RemovalTime)

	deleted, ok := byID[""]
	require.True(t, ok, "DELETED consumer missing from export")
	require.Equal(t, uint64(4), deleted.ConsumerId)
	require.Equal(t, providertypes.CONSUMER_PHASE_DELETED, deleted.Phase)
	require.Equal(t, owner, deleted.OwnerAddress, "DELETED must keep its owner")
	require.NotNil(t, deleted.Metadata, "DELETED must keep its metadata")
	require.NotNil(t, deleted.InitParams, "DELETED must keep its init_params")

	// LAUNCHED consumer carries the liveness clock (last-ack + resync counters).
	require.NotNil(t, byID["consumer-gamma"].LastAckTime, "LAUNCHED must carry last_ack_time")
	require.Equal(t, lastAckTime, *byID["consumer-gamma"].LastAckTime)
	require.Equal(t, uint64(9), byID["consumer-gamma"].HighestSentVscId)
	require.Equal(t, uint64(8), byID["consumer-gamma"].HighestAckedVscId)
}

func TestInitGenesisRestoresPerConsumerStateAndDerivedQueues(t *testing.T) {
	pk, ctx, ctrl, mocks := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrl.Finish()

	// InitGenesis calls InitGenesisValUpdates, which builds validator updates
	// from the full bonded validator set, so we only expect GetBondedValidatorsByPower once.
	mocks.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return([]stakingtypes.Validator{}, nil).Times(1)

	// InitGenesis walks each non-DELETED consumer's pool address to check for
	// orphan balances. No genesis fixture in this test puts any coins at those
	// addresses, so the bank reports empty balances.
	mocks.MockBankKeeper.EXPECT().GetAllBalances(gomock.Any(), gomock.Any()).
		Return(sdk.NewCoins()).AnyTimes()

	owner := sdk.AccAddress([]byte("vaas-test-owner-1234")).String()
	md := providertypes.ConsumerMetadata{Name: "n", Description: "d", Metadata: "m"}
	spawnAt := time.Unix(1_700_000_000, 0).UTC()
	removeAt := time.Unix(1_800_000_000, 0).UTC()
	initialHeight := clienttypes.Height{RevisionNumber: 0, RevisionHeight: 42}
	ip := providertypes.ConsumerInitializationParameters{
		InitialHeight:     initialHeight,
		GenesisHash:       []byte("g"),
		BinaryHash:        []byte("b"),
		SpawnTime:         spawnAt,
		UnbondingPeriod:   time.Hour,
		VaasTimeoutPeriod: time.Hour,
		HistoricalEntries: 10,
	}
	cg := launchedConsumerGenesis()

	gs := &providertypes.GenesisState{
		ValsetUpdateId: 1,
		Params:         providertypes.DefaultParams(),
		ConsumerStates: []providertypes.ConsumerState{
			{
				ConsumerId: 0, ChainId: "consumer-alpha", Phase: providertypes.CONSUMER_PHASE_REGISTERED,
				OwnerAddress: owner, Metadata: &md,
			},
			{
				ConsumerId: 1, ChainId: "consumer-beta", Phase: providertypes.CONSUMER_PHASE_INITIALIZED,
				OwnerAddress: owner, Metadata: &md, InitParams: &ip,
			},
			{
				ConsumerId: 2, ChainId: "consumer-gamma", Phase: providertypes.CONSUMER_PHASE_LAUNCHED,
				OwnerAddress: owner, Metadata: &md, InitParams: &ip,
				ClientId: "07-tendermint-0", ConsumerGenesis: cg,
			},
			{
				ConsumerId: 3, ChainId: "consumer-delta", Phase: providertypes.CONSUMER_PHASE_STOPPED,
				OwnerAddress: owner, Metadata: &md, InitParams: &ip,
				ClientId: "07-tendermint-1", ConsumerGenesis: cg, RemovalTime: &removeAt,
			},
			// A deleted consumer is imported without a chain id: its teardown
			// released it (see DeleteConsumerChain) and importing one back would
			// reserve that chain id again.
			{
				ConsumerId: 4, Phase: providertypes.CONSUMER_PHASE_DELETED,
				OwnerAddress: owner, Metadata: &md, InitParams: &ip,
			},
		},
	}

	require.NoError(t, gs.Validate(), "test fixture must validate")

	_ = pk.InitGenesis(ctx, gs)

	// Sanity check: the sequence counter must have advanced so that
	// GetAllConsumerIds returns all 5 imported consumers.
	allIds := pk.GetAllConsumerIds(ctx)
	require.Equal(t, []uint64{0, 1, 2, 3, 4}, allIds,
		"GetAllConsumerIds must return all imported consumer ids in order")

	// ConsumerStates are imported in order; InitGenesis allocates numeric ids
	// starting at "0":
	//   "0" -> consumer-alpha  (REGISTERED)
	//   "1" -> consumer-beta   (INITIALIZED)
	//   "2" -> consumer-gamma  (LAUNCHED)
	//   "3" -> consumer-delta  (STOPPED)
	//   "4" -> no chain id     (DELETED)
	idChain := []struct {
		consumerId uint64
		chainId    string
	}{
		{0, "consumer-alpha"},
		{1, "consumer-beta"},
		{2, "consumer-gamma"},
		{3, "consumer-delta"},
	}

	// Per-consumer fields: chain id, owner, metadata must be present on all
	// four consumers that still hold a chain id.
	for _, entry := range idChain {
		gotChain, err := pk.GetConsumerChainId(ctx, entry.consumerId)
		require.NoError(t, err, "chain id missing for consumer %d", entry.consumerId)
		require.Equal(t, entry.chainId, gotChain)

		gotOwner, err := pk.GetConsumerOwnerAddress(ctx, entry.consumerId)
		require.NoError(t, err, "owner missing for consumer %d", entry.consumerId)
		require.Equal(t, owner, gotOwner)

		gotMd, err := pk.GetConsumerMetadata(ctx, entry.consumerId)
		require.NoError(t, err, "metadata missing for consumer %d", entry.consumerId)
		require.Equal(t, md, gotMd)
	}

	// The deleted consumer keeps owner and metadata but no chain id.
	_, err := pk.GetConsumerChainId(ctx, 4)
	require.ErrorIs(t, err, collections.ErrNotFound, "DELETED must not hold a chain id")
	gotOwner, err := pk.GetConsumerOwnerAddress(ctx, 4)
	require.NoError(t, err)
	require.Equal(t, owner, gotOwner)
	gotMd, err := pk.GetConsumerMetadata(ctx, 4)
	require.NoError(t, err)
	require.Equal(t, md, gotMd)

	// init_params are set on INITIALIZED, LAUNCHED, STOPPED, DELETED (ids 1–4).
	for _, consumerId := range []uint64{1, 2, 3, 4} {
		gotIp, err := pk.GetConsumerInitializationParameters(ctx, consumerId)
		require.NoError(t, err, "init_params missing for consumer %d", consumerId)
		require.Equal(t, ip, gotIp)
	}

	// Spawn queue: only INITIALIZED (id 1) is enqueued at init_params.spawn_time.
	spawnIds, err := pk.GetConsumersToBeLaunched(ctx, spawnAt)
	require.NoError(t, err)
	require.Equal(t, []uint64{1}, spawnIds.Ids)

	// Removal queue: only STOPPED (id 3) is enqueued at removal_time.
	removeIds, err := pk.GetConsumersToBeRemoved(ctx, removeAt)
	require.NoError(t, err)
	require.Equal(t, []uint64{3}, removeIds.Ids)

	// EquivocationEvidenceMinHeight: set for LAUNCHED (2) and STOPPED (3) only.
	require.Equal(t, initialHeight.RevisionHeight, pk.GetEquivocationEvidenceMinHeight(ctx, 2))
	require.Equal(t, initialHeight.RevisionHeight, pk.GetEquivocationEvidenceMinHeight(ctx, 3))
	require.Zero(t, pk.GetEquivocationEvidenceMinHeight(ctx, 0))
	require.Zero(t, pk.GetEquivocationEvidenceMinHeight(ctx, 1))
	require.Zero(t, pk.GetEquivocationEvidenceMinHeight(ctx, 4))

	// RemovalTime: per-consumer collection set for STOPPED (id 3).
	rt, err := pk.GetConsumerRemovalTime(ctx, 3)
	require.NoError(t, err)
	require.Equal(t, removeAt, rt)
}

// TestGenesisRoundTrip verifies that ExportGenesis -> Validate -> fresh
// keeper -> InitGenesis -> ExportGenesis produces an equal GenesisState
// across all five consumer phases.
func TestGenesisRoundTrip(t *testing.T) {
	pkA, ctxA, ctrlA, stakingA := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrlA.Finish()

	owner := sdk.AccAddress([]byte("vaas-test-owner-1234")).String()
	md := providertypes.ConsumerMetadata{Name: "n", Description: "d", Metadata: "m"}
	spawnAt := time.Unix(1_700_000_000, 0).UTC()
	removeAt := time.Unix(1_800_000_000, 0).UTC()
	pauseExpiresAt := time.Unix(1_820_000_000, 0).UTC()
	pausedAt := time.Unix(1_816_000_000, 0).UTC()
	ip := providertypes.ConsumerInitializationParameters{
		InitialHeight:     clienttypes.Height{RevisionNumber: 0, RevisionHeight: 42},
		GenesisHash:       []byte("g"),
		BinaryHash:        []byte("b"),
		SpawnTime:         spawnAt,
		UnbondingPeriod:   time.Hour,
		VaasTimeoutPeriod: time.Hour,
		HistoricalEntries: 10,
	}
	cg := launchedConsumerGenesis()

	// Seed keeper A by going through FetchAndIncrementConsumerId for each
	// consumer, mirroring what production code does at MsgCreateConsumer time.
	// This produces consumer ids "0".."5" in alpha..zeta order.
	type seed struct {
		chainId  string
		phase    providertypes.ConsumerPhase
		clientId string
		setRT    bool
		setSpawn bool // enqueue spawn
		setRem   bool // enqueue removal + setMinHeight
		setMinHt bool // setEquivocationEvidenceMinHeight (LAUNCHED+STOPPED+PAUSED)
		setPET   bool // enqueue pause-expiration (PAUSED)
	}
	seeds := []seed{
		{"consumer-alpha", providertypes.CONSUMER_PHASE_REGISTERED, "", false, false, false, false, false},
		{"consumer-beta", providertypes.CONSUMER_PHASE_INITIALIZED, "", false, true, false, false, false},
		{"consumer-gamma", providertypes.CONSUMER_PHASE_LAUNCHED, "07-tendermint-0", false, false, false, true, false},
		{"consumer-delta", providertypes.CONSUMER_PHASE_STOPPED, "07-tendermint-1", true, false, true, true, false},
		{"consumer-epsilon", providertypes.CONSUMER_PHASE_DELETED, "", false, false, false, false, false},
		{"consumer-zeta", providertypes.CONSUMER_PHASE_PAUSED, "07-tendermint-2", false, false, false, true, true},
	}
	for _, s := range seeds {
		id := pkA.FetchAndIncrementConsumerId(ctxA)
		pkA.SetConsumerChainId(ctxA, id, s.chainId)
		pkA.SetConsumerPhase(ctxA, id, s.phase)
		pkA.SetConsumerOwnerAddress(ctxA, id, owner)
		require.NoError(t, pkA.SetConsumerMetadata(ctxA, id, md))
		// init_params present in every phase: CreateConsumer stores them
		// (defaulted when the message carries none), so a REGISTERED consumer
		// has them too.
		require.NoError(t, pkA.SetConsumerInitializationParameters(ctxA, id, ip))
		// A deleted consumer holds no chain id: its teardown released it (see
		// DeleteConsumerChain), so seed the state deletion actually leaves.
		if s.phase == providertypes.CONSUMER_PHASE_DELETED {
			pkA.DeleteConsumerChainId(ctxA, id)
		}
		if s.clientId != "" {
			pkA.SetConsumerClientId(ctxA, id, s.clientId)
		}
		if s.phase == providertypes.CONSUMER_PHASE_LAUNCHED || s.phase == providertypes.CONSUMER_PHASE_STOPPED || s.phase == providertypes.CONSUMER_PHASE_PAUSED {
			require.NoError(t, pkA.SetConsumerGenesis(ctxA, id, cg))
		}
		if s.setRT {
			require.NoError(t, pkA.SetConsumerRemovalTime(ctxA, id, removeAt))
		}
		if s.setSpawn {
			require.NoError(t, pkA.AppendConsumerToBeLaunched(ctxA, id, spawnAt))
		}
		if s.setRem {
			require.NoError(t, pkA.AppendConsumerToBeRemoved(ctxA, id, removeAt))
		}
		if s.setMinHt {
			pkA.SetEquivocationEvidenceMinHeight(ctxA, id, ip.InitialHeight.RevisionHeight)
		}
		if s.setPET {
			require.NoError(t, pkA.SetConsumerPauseExpirationTime(ctxA, id, pauseExpiresAt))
			require.NoError(t, pkA.AppendConsumerToBeAutoStopped(ctxA, id, pauseExpiresAt))
			require.NoError(t, pkA.SetConsumerPauseReason(ctxA, id, providertypes.PAUSE_REASON_DOWNTIME_CHALLENGE))
			require.NoError(t, pkA.SetConsumerPausedAt(ctxA, id, pausedAt))
		}
	}
	// Seed one entry per consumer-id-keyed key-assignment / prune collection
	// so the round-trip actually covers them. Without these entries those
	// three import loops iterate over empty slices and a future regression
	// that mis-keys them (e.g. anything that breaks consumer-id continuity
	// between Export and Init) would pass the round-trip silently.
	assignedConsumerKey := cryptotestutil.NewCryptoIdentityFromIntSeed(42).TMProtoCryptoPublicKey()
	assignedProviderConsAddr := providertypes.NewProviderConsAddress([]byte("provider-addr-key-asn"))
	assignedConsumerConsAddr := providertypes.NewConsumerConsAddress([]byte("consumer-addr-key-asn"))
	pruneTs := time.Unix(1_900_000_000, 0).UTC()
	prunedAddr := providertypes.NewConsumerConsAddress([]byte("consumer-addr-to-prune-x"))

	// Seed on consumer 2 (LAUNCHED — has a populated state to assign keys against).
	const keyedConsumerID uint64 = 2
	pkA.SetValidatorConsumerPubKey(ctxA, keyedConsumerID, assignedProviderConsAddr, assignedConsumerKey)
	pkA.SetValidatorByConsumerAddr(ctxA, keyedConsumerID, assignedConsumerConsAddr, assignedProviderConsAddr)
	pkA.AppendConsumerAddrsToPrune(ctxA, keyedConsumerID, pruneTs, prunedAddr)

	// Seed the liveness clock on the LAUNCHED consumer so the round-trip covers
	// the last-ack time and the resync counters (highest sent / acked).
	require.NoError(t, pkA.SetConsumerLastAckTime(ctxA, keyedConsumerID, time.Unix(1_850_000_000, 0).UTC()))
	pkA.SetConsumerHighestSentVscId(ctxA, keyedConsumerID, 7)
	pkA.SetConsumerHighestAckedVscId(ctxA, keyedConsumerID, 5)

	// A packet still in the send queue and the validator set as last sent:
	// the first is what the next epoch's snapshot decision reads, the second
	// is what evidence is judged against from the first post-restart block.
	setValidator := cryptotestutil.NewCryptoIdentityFromIntSeed(77)
	setKey := setValidator.TMProtoCryptoPublicKey()
	queuedPacket := vaastypes.ValidatorSetChangePacketData{
		ValidatorUpdates: []abci.ValidatorUpdate{{PubKey: setKey, Power: 10}},
		ValsetUpdateId:   7,
	}
	pkA.AppendPendingVSCPackets(ctxA, keyedConsumerID, queuedPacket)
	lastSentSet := []providertypes.ConsensusValidator{{
		ProviderConsAddr: setValidator.SDKValConsAddress().Bytes(),
		Power:            10,
		PublicKey:        &setKey,
		JoinHeight:       3,
	}}
	require.NoError(t, pkA.SetConsumerValSet(ctxA, keyedConsumerID, lastSentSet))

	// Seed the debt flag on the PAUSED consumer: nothing re-derives it for a
	// consumer outside LAUNCHED, and a resume queues an immediate snapshot VSC
	// stamped with whatever the flag then says, so this is the case the export
	// exists for.
	const pausedConsumerID uint64 = 5 // consumer-zeta
	pkA.SetConsumerInDebt(ctxA, pausedConsumerID, true)

	// Seed the downtime-detection state (pending slash, previous downtime
	// params, epoch share records) so the round-trip covers it too.
	downtimeProviderAddr := providertypes.NewProviderConsAddress([]byte("provider-addr-downtime-x1"))
	pendingSlash := providertypes.PendingDowntimeSlash{
		ConsumerId:        keyedConsumerID,
		ProviderConsAddr:  downtimeProviderAddr.ToSdkConsAddr().Bytes(),
		ConsumerConsAddr:  downtimeProviderAddr.ToSdkConsAddr().Bytes(),
		WindowStartHeight: 100,
		Span:              50,
		MissedCount:       30,
		// ceil(50/8) = 7 bytes, per the bitmap-length/span check in Validate().
		MissedBlocksBitmap: []byte{0xFF, 0x0F, 0xFF, 0x0F, 0xFF, 0x0F, 0xFF},
		SlashTokens:        math.NewInt(12345),
		MaturesAt:          time.Unix(1_950_000_000, 0).UTC(),
	}
	// windowEnd = WindowStartHeight(100) + Span(50) - 1 = 149.
	require.NoError(t, pkA.PendingDowntimeSlashes.Set(ctxA,
		collections.Join3(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes(), int64(149)), pendingSlash))
	keyedChainID, err := pkA.GetConsumerChainId(ctxA, keyedConsumerID)
	require.NoError(t, err)
	require.NoError(t, pkA.PunishedEquivocations.Set(ctxA,
		collections.Join3(keyedChainID, downtimeProviderAddr.ToSdkConsAddr().Bytes(), int64(77))))

	// A second entry, already deferred behind a removal vote, on the next
	// window [150, 199]; its accepted record is seeded below.
	deferredSlash := pendingSlash
	deferredSlash.WindowStartHeight = 150
	deferredSlash.MaturesAt = time.Unix(1_951_000_000, 0).UTC()
	deferredSlash.MaturesAtExtended = true
	deferredSlash.DeferredByProposalId = 8
	require.NoError(t, pkA.PendingDowntimeSlashes.Set(ctxA,
		collections.Join3(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes(), int64(199)), deferredSlash))

	previousDowntimeParams := providertypes.PreviousDowntimeParams{
		Params: vaastypes.DowntimeParams{
			SignedBlocksWindow: 100,
			MinSignedPerWindow: math.LegacyNewDecWithPrec(5, 1),
		},
		ChangedAt: time.Unix(1_960_000_000, 0).UTC(),
	}

	const otherConsumerID uint64 = 3 // consumer-delta
	require.NoError(t, pkA.EpochShareRecords.Set(ctxA,
		collections.Join(keyedConsumerID, time.Unix(1_700_000_001, 0).UTC().UnixNano()), math.NewInt(500)))
	require.NoError(t, pkA.EpochShareRecords.Set(ctxA,
		collections.Join(otherConsumerID, time.Unix(1_700_000_002, 0).UTC().UnixNano()), math.NewInt(700)))
	// An epoch distribution recorded at the end of the downtime window
	// delivered to the re-imported keeper below, past the default grace
	// period after spawnAt, so that accusation prices its slash from an
	// exported record.
	accusedWindowEnd := spawnAt.Add(8 * 24 * time.Hour)
	pkA.SetEpochShareRecord(ctxA, keyedConsumerID, accusedWindowEnd, math.NewInt(1000))

	// Seed one WithheldFeeRecords / EpochDowntime entry, two
	// AcceptedDowntimeWindows records for the same pair, and one
	// DowntimeWindowFloors entry so the round-trip covers those collections
	// too, including more than one accepted window per pair.
	withheldFeeRecord := providertypes.WithheldFeeRecord{
		ConsumerId:       keyedConsumerID,
		ProviderConsAddr: downtimeProviderAddr.ToSdkConsAddr().Bytes(),
		Amount:           sdk.NewInt64Coin("uphoton", 777),
		ExpiresAt:        time.Unix(1_970_000_000, 0).UTC(),
	}
	require.NoError(t, pkA.WithheldFeeRecords.Set(ctxA,
		collections.Join(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes()), withheldFeeRecord))

	// The pending slash seeded above covers window [100, 149]; its accepted
	// record must exist with the same boundaries for the export to validate.
	acceptedAt := time.Unix(1_940_000_000, 0).UTC()
	require.NoError(t, pkA.AcceptedDowntimeWindows.Set(ctxA,
		collections.Join3(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes(), int64(149)),
		providertypes.AcceptedDowntimeWindow{WindowStart: 100, AcceptedAt: acceptedAt}))
	require.NoError(t, pkA.AcceptedDowntimeWindows.Set(ctxA,
		collections.Join3(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes(), int64(199)),
		providertypes.AcceptedDowntimeWindow{WindowStart: 150, AcceptedAt: acceptedAt}))

	require.NoError(t, pkA.DowntimeWindowFloors.Set(ctxA,
		collections.Join(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes()), int64(99)))

	require.NoError(t, pkA.EpochDowntime.Set(ctxA,
		collections.Join(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes()), true))

	// Seed the refusal model's state: refusals on a launched and a stopped
	// consumer, a pending equivocation punishment on the launched consumer and
	// one, already deferred behind a vote, on the DELETED consumer (entries
	// outlive a deletion, and the export's consumer set must still cover
	// them), plus the accused validators' unbonding holds.
	refuser := sdk.ValAddress([]byte("refusing-validator-1"))
	require.NoError(t, pkA.RecordConsumerRefusal(ctxA, keyedConsumerID, refuser, true))
	require.NoError(t, pkA.RecordConsumerRefusal(ctxA, otherConsumerID, refuser, true))
	const deletedConsumerID uint64 = 4 // consumer-epsilon
	accusedAddr := providertypes.NewProviderConsAddress([]byte("provider-addr-accused-x1"))
	pendingPunishment := providertypes.PendingEquivocationPunishment{
		ConsumerId:       keyedConsumerID,
		ProviderConsAddr: accusedAddr.ToSdkConsAddr().Bytes(),
		InfractionHeight: 77,
		ExecutesAt:       time.Unix(1_955_000_000, 0).UTC(),
	}
	require.NoError(t, pkA.PendingEquivocationPunishments.Set(ctxA,
		collections.Join3(keyedConsumerID, accusedAddr.ToSdkConsAddr().Bytes(), int64(77)), pendingPunishment))
	deferredPunishment := providertypes.PendingEquivocationPunishment{
		ConsumerId:           deletedConsumerID,
		ProviderConsAddr:     accusedAddr.ToSdkConsAddr().Bytes(),
		InfractionHeight:     78,
		ExecutesAt:           time.Unix(1_956_000_000, 0).UTC(),
		ExecutesAtExtended:   true,
		DeferredByProposalId: 9,
	}
	require.NoError(t, pkA.PendingEquivocationPunishments.Set(ctxA,
		collections.Join3(deletedConsumerID, accusedAddr.ToSdkConsAddr().Bytes(), int64(78)), deferredPunishment))
	for _, id := range []uint64{31, 32} {
		require.NoError(t, pkA.HeldUnbondingOps.Set(ctxA, collections.Join(accusedAddr.ToSdkConsAddr().Bytes(), id)))
	}
	accusedJail := providertypes.PendingEquivocationJail{
		ProviderConsAddr: accusedAddr.ToSdkConsAddr().Bytes(),
		JailedUntil:      time.Unix(1_956_100_000, 0).UTC(),
		OwedUntil:        time.Unix(1_955_500_000, 0).UTC(),
	}
	require.NoError(t, pkA.PendingEquivocationJails.Set(ctxA, accusedAddr.ToSdkConsAddr().Bytes(), accusedJail))

	pkA.SetParams(ctxA, providertypes.DefaultParams())
	pkA.SetValidatorSetUpdateId(ctxA, 1)

	// Seed non-default infraction parameters so the round-trip covers them
	// with the rest of Params.
	customInfractionParams := providertypes.DefaultInfractionParameters()
	customInfractionParams.DowntimeChallengeWindow = 1 * time.Hour
	customInfractionParams.DowntimeEvidenceMaxAge = 1 * time.Hour
	customInfractionParams.SignedBlocksWindow = 30
	customInfractionParams.MinSignedPerWindow = math.LegacyNewDecWithPrec(5, 1)
	pkA.SetInfractionParams(ctxA, customInfractionParams)
	// Seeded after the infraction parameters, which SetParams stages a
	// superseded window for on its own; the seed is the one the round trip
	// must carry.
	require.NoError(t, pkA.PreviousDowntimeParams.Set(ctxA, previousDowntimeParams))

	expA := pkA.ExportGenesis(ctxA)
	require.NoError(t, expA.Validate(), "first export must validate")
	require.Equal(t, customInfractionParams, expA.Params.InfractionParameters, "infraction params lost at export")

	// Sanity: the export must carry the key-assignment / prune entries
	// keyed by the actual consumer id (matching the original alloc).
	require.Len(t, expA.ValidatorConsumerPubkeys, 1)
	require.Equal(t, keyedConsumerID, expA.ValidatorConsumerPubkeys[0].ConsumerId)
	require.Len(t, expA.ValidatorsByConsumerAddr, 1)
	require.Equal(t, keyedConsumerID, expA.ValidatorsByConsumerAddr[0].ConsumerId)
	require.Len(t, expA.ConsumerAddrsToPrune, 1)
	require.Equal(t, keyedConsumerID, expA.ConsumerAddrsToPrune[0].ConsumerId)

	// Sanity: the export must carry the downtime-detection state.
	require.Equal(t, []providertypes.PendingDowntimeSlash{pendingSlash, deferredSlash}, expA.PendingDowntimeSlashes)
	require.Equal(t, []providertypes.PunishedEquivocation{{
		ChainId:          keyedChainID,
		ProviderConsAddr: downtimeProviderAddr.ToSdkConsAddr().Bytes(),
		InfractionHeight: 77,
	}}, expA.PunishedEquivocations)
	require.NotNil(t, expA.PreviousDowntimeParams)
	require.Equal(t, previousDowntimeParams, *expA.PreviousDowntimeParams)
	require.Len(t, expA.EpochShareRecords, 3)
	require.Len(t, expA.WithheldFeeRecords, 1)
	require.Equal(t, withheldFeeRecord, expA.WithheldFeeRecords[0])
	require.ElementsMatch(t, []providertypes.AcceptedDowntimeWindowRecord{
		{
			ConsumerId:        keyedConsumerID,
			ProviderConsAddr:  downtimeProviderAddr.ToSdkConsAddr().Bytes(),
			WindowEndHeight:   149,
			WindowStartHeight: 100,
			AcceptedAt:        acceptedAt,
		},
		{
			ConsumerId:        keyedConsumerID,
			ProviderConsAddr:  downtimeProviderAddr.ToSdkConsAddr().Bytes(),
			WindowEndHeight:   199,
			WindowStartHeight: 150,
			AcceptedAt:        acceptedAt,
		},
	}, expA.AcceptedDowntimeWindows)
	require.Equal(t, []providertypes.DowntimeWindowFloor{{
		ConsumerId:       keyedConsumerID,
		ProviderConsAddr: downtimeProviderAddr.ToSdkConsAddr().Bytes(),
		WindowEndHeight:  99,
	}}, expA.DowntimeWindowFloors)
	require.Len(t, expA.EpochDowntimeEntries, 1)
	require.Equal(t, providertypes.EpochDowntimeEntry{
		ConsumerId:       keyedConsumerID,
		ProviderConsAddr: downtimeProviderAddr.ToSdkConsAddr().Bytes(),
	}, expA.EpochDowntimeEntries[0])

	// Sanity: the export must carry the refusal model's state.
	require.Equal(t, []providertypes.ConsumerRefusal{
		{ConsumerId: keyedConsumerID, ValidatorAddress: refuser.String()},
		{ConsumerId: otherConsumerID, ValidatorAddress: refuser.String()},
	}, expA.ConsumerRefusals)
	require.Equal(t, []providertypes.PendingEquivocationPunishment{pendingPunishment, deferredPunishment}, expA.PendingEquivocationPunishments)
	require.Equal(t, []providertypes.HeldUnbondingOps{{
		ProviderConsAddr: accusedAddr.ToSdkConsAddr().Bytes(),
		UnbondingOpIds:   []uint64{31, 32},
	}}, expA.HeldUnbondingOps)
	require.Equal(t, []providertypes.PendingEquivocationJail{accusedJail}, expA.PendingEquivocationJails)

	// Sanity: the PAUSED consumer (zeta) carries its pause-expiration time.
	byChainId := map[string]providertypes.ConsumerState{}
	for _, cs := range expA.ConsumerStates {
		byChainId[cs.ChainId] = cs
	}
	zeta, ok := byChainId["consumer-zeta"]
	require.True(t, ok, "consumer-zeta missing from export")
	require.Equal(t, providertypes.CONSUMER_PHASE_PAUSED, zeta.Phase)
	require.NotNil(t, zeta.PauseExpirationTime, "PAUSED consumer must carry pause_expiration_time")
	require.Equal(t, pauseExpiresAt, *zeta.PauseExpirationTime)
	require.True(t, zeta.InDebt, "PAUSED consumer must carry its debt flag")
	require.False(t, byChainId["consumer-gamma"].InDebt, "a consumer not in debt must export a false flag")

	_, ok = byChainId["consumer-gamma"]
	require.True(t, ok, "consumer-gamma missing from export")

	// Fresh keeper B.
	pkB, ctxB, ctrlB, stakingB := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrlB.Finish()

	// InitGenesisValUpdates reads from staking; mock it on both keepers.
	stakingA.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).AnyTimes()
	stakingB.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).AnyTimes()
	// InitGenesis walks fee-pool addresses for an orphan-balance check.
	stakingB.MockBankKeeper.EXPECT().GetAllBalances(gomock.Any(), gomock.Any()).
		Return(sdk.NewCoins()).AnyTimes()

	_ = pkB.InitGenesis(ctxB, expA)

	// After import, the consumer-id-keyed key-assignment state must reconnect
	// to the same consumer id; this is the bug guard for the proto rename
	// (chain_id → consumer_id on ValidatorConsumerPubKey / ValidatorByConsumerAddr
	// / ConsumerAddrsToPrune).
	gotKey, foundKey := pkB.GetValidatorConsumerPubKey(ctxB, keyedConsumerID, assignedProviderConsAddr)
	require.True(t, foundKey, "ValidatorConsumerPubKey lost across round-trip")
	require.Equal(t, assignedConsumerKey, gotKey)
	gotProvider, foundProvider := pkB.GetValidatorByConsumerAddr(ctxB, keyedConsumerID, assignedConsumerConsAddr)
	require.True(t, foundProvider, "ValidatorByConsumerAddr lost across round-trip")
	require.Equal(t, assignedProviderConsAddr, gotProvider)
	require.Len(t, pkB.GetAllConsumerAddrsToPrune(ctxB, keyedConsumerID), 1,
		"ConsumerAddrsToPrune lost across round-trip")

	// Downtime-detection state must also reconnect across the round-trip.
	gotPending, err := pkB.PendingDowntimeSlashes.Get(ctxB,
		collections.Join3(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes(), int64(149)))
	require.NoError(t, err, "PendingDowntimeSlashes lost across round-trip")
	require.Equal(t, pendingSlash, gotPending)
	punished, err := pkB.PunishedEquivocations.Has(ctxB,
		collections.Join3(keyedChainID, downtimeProviderAddr.ToSdkConsAddr().Bytes(), int64(77)))
	require.NoError(t, err)
	require.True(t, punished, "PunishedEquivocations lost across round-trip")
	gotPrevious, err := pkB.PreviousDowntimeParams.Get(ctxB)
	require.NoError(t, err, "PreviousDowntimeParams lost across round-trip")
	require.Equal(t, previousDowntimeParams, gotPrevious)

	require.Equal(t, customInfractionParams, pkB.GetInfractionParams(ctxB),
		"InfractionParameters lost across round-trip")

	// WithheldFeeRecords, AcceptedDowntimeWindows, DowntimeWindowFloors, and
	// EpochDowntime must also reconnect across the round-trip.
	gotWithheld, err := pkB.WithheldFeeRecords.Get(ctxB,
		collections.Join(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes()))
	require.NoError(t, err, "WithheldFeeRecords lost across round-trip")
	require.Equal(t, withheldFeeRecord, gotWithheld)

	gotFirstAccepted, err := pkB.AcceptedDowntimeWindows.Get(ctxB,
		collections.Join3(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes(), int64(149)))
	require.NoError(t, err, "AcceptedDowntimeWindows lost across round-trip")
	require.Equal(t, providertypes.AcceptedDowntimeWindow{WindowStart: 100, AcceptedAt: acceptedAt}, gotFirstAccepted)
	gotSecondAccepted, err := pkB.AcceptedDowntimeWindows.Get(ctxB,
		collections.Join3(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes(), int64(199)))
	require.NoError(t, err, "second AcceptedDowntimeWindows record lost across round-trip")
	require.Equal(t, providertypes.AcceptedDowntimeWindow{WindowStart: 150, AcceptedAt: acceptedAt}, gotSecondAccepted)

	gotFloor, err := pkB.DowntimeWindowFloors.Get(ctxB,
		collections.Join(keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr().Bytes()))
	require.NoError(t, err, "DowntimeWindowFloors lost across round-trip")
	require.Equal(t, int64(99), gotFloor)

	require.True(t, pkB.IsEpochDowntime(ctxB, keyedConsumerID, downtimeProviderAddr.ToSdkConsAddr()),
		"EpochDowntime lost across round-trip")

	// The refusal model's state must reconnect too, the deleted consumer's
	// deferred punishment included.
	require.True(t, pkB.HasConsumerRefusal(ctxB, keyedConsumerID, refuser), "ConsumerRefusals lost across round-trip")
	require.True(t, pkB.HasConsumerRefusal(ctxB, otherConsumerID, refuser))
	gotDeferred, err := pkB.PendingEquivocationPunishments.Get(ctxB,
		collections.Join3(deletedConsumerID, accusedAddr.ToSdkConsAddr().Bytes(), int64(78)))
	require.NoError(t, err, "PendingEquivocationPunishments lost across round-trip")
	require.Equal(t, deferredPunishment, gotDeferred)
	for _, id := range []uint64{31, 32} {
		held, err := pkB.HeldUnbondingOps.Has(ctxB, collections.Join(accusedAddr.ToSdkConsAddr().Bytes(), id))
		require.NoError(t, err)
		require.True(t, held, "HeldUnbondingOps lost across round-trip")
	}
	gotJail, err := pkB.PendingEquivocationJails.Get(ctxB, accusedAddr.ToSdkConsAddr().Bytes())
	require.NoError(t, err, "PendingEquivocationJails lost across round-trip")
	require.Equal(t, accusedJail, gotJail)

	// The PAUSED consumer's pause-expiration queue must be rebuilt from the
	// per-consumer pause_expiration_time, mirroring the removal-time queue.
	require.Equal(t, providertypes.CONSUMER_PHASE_PAUSED, pkB.GetConsumerPhase(ctxB, pausedConsumerID))
	gotPET, err := pkB.GetConsumerPauseExpirationTime(ctxB, pausedConsumerID)
	require.NoError(t, err, "ConsumerPauseExpirationTime lost across round-trip")
	require.Equal(t, pauseExpiresAt, gotPET)
	autoStopIds, err := pkB.GetConsumersToBeAutoStopped(ctxB, pauseExpiresAt)
	require.NoError(t, err)
	require.Equal(t, []uint64{pausedConsumerID}, autoStopIds.Ids,
		"pause-expiration queue not rebuilt at InitGenesis")

	// The debt flag must reconnect too, and only for the consumer that carried
	// it -- this is what buildVSCPacket stamps onto the next VSC packet.
	require.Equal(t, []vaastypes.ValidatorSetChangePacketData{queuedPacket}, pkB.GetPendingVSCPackets(ctxB, keyedConsumerID),
		"pending VSC packets lost across round-trip")
	gotSet, err := pkB.GetConsumerValSet(ctxB, keyedConsumerID)
	require.NoError(t, err)
	require.Equal(t, lastSentSet, gotSet, "the consumer validator set lost across round-trip")
	require.True(t, pkB.IsConsumerInDebt(ctxB, pausedConsumerID),
		"consumer debt flag lost across round-trip")
	require.False(t, pkB.IsConsumerInDebt(ctxB, keyedConsumerID),
		"a consumer not in debt must not come back in debt")

	expB := pkB.ExportGenesis(ctxB)

	// Order-independent comparison on ConsumerStates (the only slice whose
	// order is not part of the contract).
	sort.Slice(expA.ConsumerStates, func(i, j int) bool {
		return expA.ConsumerStates[i].ConsumerId < expA.ConsumerStates[j].ConsumerId
	})
	sort.Slice(expB.ConsumerStates, func(i, j int) bool {
		return expB.ConsumerStates[i].ConsumerId < expB.ConsumerStates[j].ConsumerId
	})

	require.Equal(t, expA, expB, "round-trip must be a fixed point")

	// A downtime accusation naming the restored validator is judged against
	// the imported set from the restarted provider's first block: with the
	// window-end anchor and the client's trusting period supplied the way
	// the downtime tests supply them, keeper B accepts it and queues the
	// priced slash. The restored params (window 30, min signed 0.5) put the
	// threshold at 15 missed; 24 of 30 clears it.
	accuseCtx := ctxB.WithBlockTime(accusedWindowEnd)
	pkB.OverrideWindowEndTimestampForTest(func(_ sdk.Context, _ string, _ int64) (time.Time, error) {
		return accusedWindowEnd, nil
	})
	stakingB.MockClientKeeper.EXPECT().GetClientState(gomock.Any(), "07-tendermint-0").
		Return(&ibctmtypes.ClientState{TrustingPeriod: 365 * 24 * time.Hour}, true)
	stakingB.MockPhotonKeeper.EXPECT().ConversionRate(accuseCtx).Return(math.LegacyNewDec(2), nil)

	restoredAddr := setValidator.SDKValConsAddress()
	// windowStart 61, span 30 => window end height 90.
	accusation := vaastypes.NewEvidencePacketData(
		restoredAddr, 61, []byte{0xFF, 0xFF, 0xFF, 0x00}, 30,
		customInfractionParams.SignedBlocksWindow, customInfractionParams.MinSignedPerWindow,
	)
	require.NoError(t, pkB.HandleConsumerEvidencePacket(accuseCtx, keyedConsumerID, accusation))

	restoredPending, err := pkB.PendingDowntimeSlashes.Get(accuseCtx,
		collections.Join3(keyedConsumerID, restoredAddr.Bytes(), int64(90)))
	require.NoError(t, err, "an accusation naming a restored validator must queue a pending slash")
	require.Equal(t, int64(61), restoredPending.WindowStartHeight)
	require.Equal(t, int64(24), restoredPending.MissedCount)
	// P = 1000 from the record at the window end, M = 24/30, C = 2:
	// 1000 * 0.8 / 2 = 400.
	require.True(t, math.NewInt(400).Equal(restoredPending.SlashTokens), "expected 400, got %s", restoredPending.SlashTokens)
	require.Equal(t, accusedWindowEnd.Add(customInfractionParams.DowntimeChallengeWindow), restoredPending.MaturesAt)
}

// TestGenesisRoundTrip_PreservesFeesPerBlockOverrides verifies that
// per-consumer fees_per_block overrides are exported, validated, and
// re-imported losslessly.
func TestGenesisRoundTrip_PreservesFeesPerBlockOverrides(t *testing.T) {
	params := testkeeper.NewInMemKeeperParams(t)
	k, ctx, ctrl, mocks := testkeeper.GetProviderKeeperAndCtx(t, params)
	defer ctrl.Finish()

	owner := sdk.AccAddress([]byte("vaas-test-owner-1234")).String()
	md := providertypes.ConsumerMetadata{Name: "n", Description: "d", Metadata: "m"}
	ip := providertypes.ConsumerInitializationParameters{
		InitialHeight:     clienttypes.Height{RevisionNumber: 0, RevisionHeight: 42},
		GenesisHash:       []byte("g"),
		BinaryHash:        []byte("b"),
		SpawnTime:         time.Unix(1_700_000_000, 0).UTC(),
		UnbondingPeriod:   time.Hour,
		VaasTimeoutPeriod: time.Hour,
		HistoricalEntries: 10,
	}
	cg := launchedConsumerGenesis()

	consumerA := k.FetchAndIncrementConsumerId(ctx)
	consumerB := k.FetchAndIncrementConsumerId(ctx)
	consumerC := k.FetchAndIncrementConsumerId(ctx)

	// Minimum per-consumer scaffolding so ExportGenesis doesn't choke and
	// the exported state validates: chain_id, owner, metadata (all phases);
	// init_params, client_id, ConsumerGenesis for LAUNCHED.
	k.SetConsumerChainId(ctx, consumerA, "consumer-a")
	k.SetConsumerPhase(ctx, consumerA, providertypes.CONSUMER_PHASE_LAUNCHED)
	k.SetConsumerOwnerAddress(ctx, consumerA, owner)
	require.NoError(t, k.SetConsumerMetadata(ctx, consumerA, md))
	require.NoError(t, k.SetConsumerInitializationParameters(ctx, consumerA, ip))
	k.SetConsumerClientId(ctx, consumerA, "07-tendermint-0")
	require.NoError(t, k.SetConsumerGenesis(ctx, consumerA, cg))

	k.SetConsumerChainId(ctx, consumerB, "consumer-b")
	k.SetConsumerPhase(ctx, consumerB, providertypes.CONSUMER_PHASE_REGISTERED)
	k.SetConsumerOwnerAddress(ctx, consumerB, owner)
	require.NoError(t, k.SetConsumerMetadata(ctx, consumerB, md))

	k.SetConsumerChainId(ctx, consumerC, "consumer-c")
	k.SetConsumerPhase(ctx, consumerC, providertypes.CONSUMER_PHASE_LAUNCHED)
	k.SetConsumerOwnerAddress(ctx, consumerC, owner)
	require.NoError(t, k.SetConsumerMetadata(ctx, consumerC, md))
	require.NoError(t, k.SetConsumerInitializationParameters(ctx, consumerC, ip))
	k.SetConsumerClientId(ctx, consumerC, "07-tendermint-1")
	require.NoError(t, k.SetConsumerGenesis(ctx, consumerC, cg))

	k.SetParams(ctx, providertypes.DefaultParams())
	k.SetValidatorSetUpdateId(ctx, 1)

	// Both overrides must stay strictly above the global fees_per_block floor
	// (DefaultParams uses 1000), or exported.Validate() would reject them.
	require.NoError(t, k.ConsumerFeesPerBlockOverride.Set(ctx, consumerA, math.NewInt(2500)))
	require.NoError(t, k.ConsumerFeesPerBlockOverride.Set(ctx, consumerC, math.NewInt(1500)))

	exported := k.ExportGenesis(ctx)
	require.Len(t, exported.ConsumerFeesPerBlockOverrides, 2)
	require.NoError(t, exported.Validate())

	// Fresh keeper, import the exported state.
	params2 := testkeeper.NewInMemKeeperParams(t)
	k2, ctx2, ctrl2, mocks2 := testkeeper.GetProviderKeeperAndCtx(t, params2)
	defer ctrl2.Finish()

	mocks.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).AnyTimes()
	mocks2.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).AnyTimes()
	mocks2.MockBankKeeper.EXPECT().GetAllBalances(gomock.Any(), gomock.Any()).
		Return(sdk.NewCoins()).AnyTimes()

	k2.InitGenesis(ctx2, exported)

	amtA, err := k2.ConsumerFeesPerBlockOverride.Get(ctx2, consumerA)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(2500), amtA)

	hasB, err := k2.ConsumerFeesPerBlockOverride.Has(ctx2, consumerB)
	require.NoError(t, err)
	require.False(t, hasB)

	amtC, err := k2.ConsumerFeesPerBlockOverride.Get(ctx2, consumerC)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(1500), amtC)
}

func TestGenesisState_Validate_OverrideRejections(t *testing.T) {
	owner := sdk.AccAddress([]byte("vaas-test-owner-1234")).String()
	md := providertypes.ConsumerMetadata{Name: "n", Description: "d", Metadata: "m"}
	knownConsumer := providertypes.ConsumerState{
		ConsumerId: 1, ChainId: "test-1", Phase: providertypes.CONSUMER_PHASE_REGISTERED,
		OwnerAddress: owner, Metadata: &md,
	}

	// DefaultGenesisState carries a global fees_per_block of 1000, which acts as
	// the floor every override must exceed.
	cases := []struct {
		name       string
		consumers  []providertypes.ConsumerState
		override   providertypes.ConsumerFeesPerBlockOverride
		wantErrMsg string
	}{
		{
			name:       "orphan override for unknown consumer",
			consumers:  nil, // consumer 99 is not present in consumer_states
			override:   providertypes.ConsumerFeesPerBlockOverride{ConsumerId: 99, Amount: "2000"},
			wantErrMsg: "orphan",
		},
		{
			name:       "malformed amount",
			consumers:  []providertypes.ConsumerState{knownConsumer},
			override:   providertypes.ConsumerFeesPerBlockOverride{ConsumerId: 1, Amount: "garbage"},
			wantErrMsg: "not a valid integer",
		},
		{
			name:       "negative amount is below the floor",
			consumers:  []providertypes.ConsumerState{knownConsumer},
			override:   providertypes.ConsumerFeesPerBlockOverride{ConsumerId: 1, Amount: "-1"},
			wantErrMsg: "must be greater than",
		},
		{
			name:       "positive amount below the floor",
			consumers:  []providertypes.ConsumerState{knownConsumer},
			override:   providertypes.ConsumerFeesPerBlockOverride{ConsumerId: 1, Amount: "500"},
			wantErrMsg: "must be greater than",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			gs := providertypes.DefaultGenesisState()
			if tc.consumers != nil {
				gs.ConsumerStates = tc.consumers
			}
			gs.ConsumerFeesPerBlockOverrides = []providertypes.ConsumerFeesPerBlockOverride{tc.override}
			err := gs.Validate()
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.wantErrMsg)
		})
	}
}

func TestExportGenesis_IncludesShares(t *testing.T) {
	k, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrl.Finish()

	k.SetParams(ctx, providertypes.DefaultParams())

	alice := sdk.AccAddress([]byte("alice___________"))
	bob := sdk.AccAddress([]byte("bob_____________"))
	require.NoError(t, k.ConsumerFeePoolShares.Set(ctx,
		collections.Join3(uint64(0), "uphoton", alice), math.NewInt(60)))
	require.NoError(t, k.ConsumerFeePoolShares.Set(ctx,
		collections.Join3(uint64(0), "uphoton", bob), math.NewInt(40)))
	require.NoError(t, k.ConsumerFeePoolTotalShares.Set(ctx,
		collections.Join(uint64(0), "uphoton"), math.NewInt(100)))

	gs := k.ExportGenesis(ctx)
	require.Len(t, gs.ConsumerFeePoolShares, 2)
	found := map[string]math.Int{}
	for _, s := range gs.ConsumerFeePoolShares {
		found[s.Depositor] = s.Shares
	}
	require.Equal(t, math.NewInt(60), found[alice.String()])
	require.Equal(t, math.NewInt(40), found[bob.String()])
}

func TestInitGenesis_RebuildsDerivedCollections(t *testing.T) {
	k, ctx, ctrl, mocks := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrl.Finish()

	// InitGenesisValUpdates queries the staking keeper for the validator set.
	mocks.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).Times(1)
	// InitGenesis walks fee-pool addresses for an orphan-balance check.
	mocks.MockBankKeeper.EXPECT().GetAllBalances(gomock.Any(), gomock.Any()).
		Return(sdk.NewCoins()).AnyTimes()

	alice := sdk.AccAddress([]byte("alice___________"))
	bob := sdk.AccAddress([]byte("bob_____________"))
	gs := &providertypes.GenesisState{
		Params: providertypes.DefaultParams(),
		ConsumerStates: []providertypes.ConsumerState{
			{
				ConsumerId:      0,
				ChainId:         "chain-a",
				Phase:           providertypes.CONSUMER_PHASE_LAUNCHED,
				ConsumerGenesis: launchedConsumerGenesis(),
			},
			{
				ConsumerId:      1,
				ChainId:         "chain-b",
				Phase:           providertypes.CONSUMER_PHASE_DELETED,
				ConsumerGenesis: *vaastypes.DefaultConsumerGenesisState(),
			},
		},
		ConsumerFeePoolShares: []providertypes.ConsumerFeePoolShare{
			{ConsumerId: 0, Depositor: alice.String(), Denom: "uphoton", Shares: math.NewInt(60)},
			{ConsumerId: 0, Depositor: bob.String(), Denom: "uphoton", Shares: math.NewInt(40)},
		},
	}

	k.InitGenesis(ctx, gs)

	s, err := k.ConsumerFeePoolShares.Get(ctx, collections.Join3(uint64(0), "uphoton", alice))
	require.NoError(t, err)
	require.Equal(t, math.NewInt(60), s)

	total, err := k.ConsumerFeePoolTotalShares.Get(ctx, collections.Join(uint64(0), "uphoton"))
	require.NoError(t, err)
	require.Equal(t, math.NewInt(100), total)

	cid, err := k.FeePoolAddressToConsumerId.Get(ctx, k.GetConsumerFeePoolAddress(0))
	require.NoError(t, err)
	require.Equal(t, uint64(0), cid)

	// The deleted consumer's reverse lookup is rebuilt too, so the send
	// restriction keeps refusing sends to its pool after a restart.
	cid, err = k.FeePoolAddressToConsumerId.Get(ctx, k.GetConsumerFeePoolAddress(1))
	require.NoError(t, err)
	require.Equal(t, uint64(1), cid)
}

// TestInitGenesisPanicsOnNilDowntimeSlashFraction verifies that InitGenesis
// halts on infraction parameters whose downtime SlashFraction is a nil
// LegacyDec -- the value a genesis JSON that omits the slash_fraction key
// deserializes to -- instead of storing a zero slash ceiling.
func TestInitGenesisPanicsOnNilDowntimeSlashFraction(t *testing.T) {
	k, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrl.Finish()

	gs := providertypes.DefaultGenesisState()
	gs.Params.InfractionParameters.Downtime.SlashFraction = math.LegacyDec{}

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		k.InitGenesis(ctx, gs)
	}()
	require.NotNil(t, recovered)
	require.Contains(t, fmt.Sprint(recovered), "slash_fraction")
}

// TestInitGenesisAcceptsDefaultGenesis verifies that the infraction-parameter
// check in InitGenesis accepts the module's own default genesis state.
func TestInitGenesisAcceptsDefaultGenesis(t *testing.T) {
	k, ctx, ctrl, mocks := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrl.Finish()

	// InitGenesisValUpdates queries the staking keeper for the validator set.
	mocks.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).Times(1)

	require.NotPanics(t, func() { k.InitGenesis(ctx, providertypes.DefaultGenesisState()) })
}

// TestGenesisRoundTripKeepsPauseReasonAndPausedAt: the reason a consumer is
// paused for and the time it was paused at travel through export, validation
// and import, and a launched consumer carries neither.
func TestGenesisRoundTripKeepsPauseReasonAndPausedAt(t *testing.T) {
	pkA, ctxA, ctrlA, mocksA := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrlA.Finish()
	pkA.SetParams(ctxA, providertypes.DefaultParams())
	pkA.SetValidatorSetUpdateId(ctxA, 1)

	owner := sdk.AccAddress([]byte("vaas-test-owner-1234")).String()
	md := providertypes.ConsumerMetadata{Name: "n", Description: "d", Metadata: "m"}
	ip := providertypes.ConsumerInitializationParameters{
		InitialHeight:     clienttypes.Height{RevisionNumber: 0, RevisionHeight: 42},
		GenesisHash:       []byte("g"),
		BinaryHash:        []byte("b"),
		SpawnTime:         time.Unix(1_700_000_000, 0).UTC(),
		UnbondingPeriod:   time.Hour,
		VaasTimeoutPeriod: time.Hour,
		HistoricalEntries: 10,
	}
	cg := launchedConsumerGenesis()
	seed := func(chainId string, phase providertypes.ConsumerPhase, clientId string) uint64 {
		id := pkA.FetchAndIncrementConsumerId(ctxA)
		pkA.SetConsumerChainId(ctxA, id, chainId)
		pkA.SetConsumerPhase(ctxA, id, phase)
		pkA.SetConsumerOwnerAddress(ctxA, id, owner)
		require.NoError(t, pkA.SetConsumerMetadata(ctxA, id, md))
		require.NoError(t, pkA.SetConsumerInitializationParameters(ctxA, id, ip))
		pkA.SetConsumerClientId(ctxA, id, clientId)
		require.NoError(t, pkA.SetConsumerGenesis(ctxA, id, cg))
		pkA.SetEquivocationEvidenceMinHeight(ctxA, id, ip.InitialHeight.RevisionHeight)
		return id
	}

	// consumer 0: paused after a light-client containment.
	paused := seed("consumer-alpha", providertypes.CONSUMER_PHASE_PAUSED, "07-tendermint-0")
	pauseExpiresAt := time.Unix(1_820_000_000, 0).UTC()
	require.NoError(t, pkA.SetConsumerPauseExpirationTime(ctxA, paused, pauseExpiresAt))
	require.NoError(t, pkA.AppendConsumerToBeAutoStopped(ctxA, paused, pauseExpiresAt))
	require.NoError(t, pkA.SetConsumerPauseReason(ctxA, paused, providertypes.PAUSE_REASON_LIGHT_CLIENT_ATTACK))
	pausedAt := time.Unix(1_816_000_000, 0).UTC()
	require.NoError(t, pkA.SetConsumerPausedAt(ctxA, paused, pausedAt))

	// consumer 1: launched, never paused.
	launched := seed("consumer-beta", providertypes.CONSUMER_PHASE_LAUNCHED, "07-tendermint-1")

	expA := pkA.ExportGenesis(ctxA)
	require.NoError(t, expA.Validate(), "export must validate")
	require.Len(t, expA.ConsumerStates, 2)
	require.Equal(t, providertypes.PAUSE_REASON_LIGHT_CLIENT_ATTACK, expA.ConsumerStates[0].PauseReason)
	require.Equal(t, &pausedAt, expA.ConsumerStates[0].PausedAt)
	require.Equal(t, providertypes.PAUSE_REASON_UNSPECIFIED, expA.ConsumerStates[1].PauseReason)
	require.Nil(t, expA.ConsumerStates[1].PausedAt)

	pkB, ctxB, ctrlB, mocksB := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrlB.Finish()
	mocksA.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).AnyTimes()
	mocksB.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).AnyTimes()
	mocksB.MockBankKeeper.EXPECT().GetAllBalances(gomock.Any(), gomock.Any()).Return(sdk.NewCoins()).AnyTimes()

	_ = pkB.InitGenesis(ctxB, expA)

	require.Equal(t, providertypes.PAUSE_REASON_LIGHT_CLIENT_ATTACK, pkB.GetConsumerPauseReason(ctxB, paused))
	got, err := pkB.GetConsumerPausedAt(ctxB, paused)
	require.NoError(t, err)
	require.Equal(t, pausedAt, got)
	require.Equal(t, providertypes.PAUSE_REASON_UNSPECIFIED, pkB.GetConsumerPauseReason(ctxB, launched))
	_, err = pkB.GetConsumerPausedAt(ctxB, launched)
	require.Error(t, err)
}

// TestInitGenesisPanicsOnWithheldFeeDenomMismatch: the record denom is fixed
// by the module wiring, so a genesis record in any other denom would panic
// sdk.Coin.Add the first time BeginBlock accumulates onto it. InitChain fails
// instead.
func TestInitGenesisPanicsOnWithheldFeeDenomMismatch(t *testing.T) {
	pk, ctx, ctrl, mocks := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrl.Finish()
	mocks.MockBankKeeper.EXPECT().GetAllBalances(gomock.Any(), gomock.Any()).
		Return(sdk.NewCoins()).AnyTimes()

	owner := sdk.AccAddress([]byte("consumer-owner-addr1")).String()
	md := providertypes.ConsumerMetadata{Name: "n", Description: "d", Metadata: "{}"}
	gs := &providertypes.GenesisState{
		ValsetUpdateId: 1,
		Params:         providertypes.DefaultParams(),
		ConsumerStates: []providertypes.ConsumerState{
			{
				ConsumerId: 0, ChainId: "consumer-alpha", Phase: providertypes.CONSUMER_PHASE_REGISTERED,
				OwnerAddress: owner, Metadata: &md,
			},
		},
		WithheldFeeRecords: []providertypes.WithheldFeeRecord{{
			ConsumerId:       0,
			ProviderConsAddr: []byte("provider-cons-addr-1"),
			Amount:           sdk.NewInt64Coin("notthefee", 5),
			ExpiresAt:        ctx.BlockTime().Add(time.Hour),
		}},
	}
	require.NoError(t, gs.Validate(), "fixture must pass stateless validation")

	require.Panics(t, func() { pk.InitGenesis(ctx, gs) },
		"a withheld record in a denom the module does not charge must fail InitChain")
}

// TestGenesisRoundTripKeepsTheGovernanceRemovalRecord: the verdict that
// voids a consumer's equivocation evidence survives a restart, and a
// consumer stopped for another reason comes back without it.
func TestGenesisRoundTripKeepsTheGovernanceRemovalRecord(t *testing.T) {
	pkA, ctxA, ctrlA, mocksA := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrlA.Finish()
	pkA.SetParams(ctxA, providertypes.DefaultParams())
	pkA.SetValidatorSetUpdateId(ctxA, 1)

	owner := sdk.AccAddress([]byte("vaas-test-owner-1234")).String()
	md := providertypes.ConsumerMetadata{Name: "n", Description: "d", Metadata: "m"}
	ip := providertypes.ConsumerInitializationParameters{
		InitialHeight:     clienttypes.Height{RevisionNumber: 0, RevisionHeight: 42},
		GenesisHash:       []byte("g"),
		BinaryHash:        []byte("b"),
		SpawnTime:         time.Unix(1_700_000_000, 0).UTC(),
		UnbondingPeriod:   time.Hour,
		VaasTimeoutPeriod: time.Hour,
		HistoricalEntries: 10,
	}
	cg := launchedConsumerGenesis()
	removeAt := time.Unix(1_830_000_000, 0).UTC()
	seedStopped := func(chainId, clientId string) uint64 {
		id := pkA.FetchAndIncrementConsumerId(ctxA)
		pkA.SetConsumerChainId(ctxA, id, chainId)
		pkA.SetConsumerPhase(ctxA, id, providertypes.CONSUMER_PHASE_STOPPED)
		pkA.SetConsumerOwnerAddress(ctxA, id, owner)
		require.NoError(t, pkA.SetConsumerMetadata(ctxA, id, md))
		require.NoError(t, pkA.SetConsumerInitializationParameters(ctxA, id, ip))
		pkA.SetConsumerClientId(ctxA, id, clientId)
		require.NoError(t, pkA.SetConsumerGenesis(ctxA, id, cg))
		pkA.SetEquivocationEvidenceMinHeight(ctxA, id, ip.InitialHeight.RevisionHeight)
		require.NoError(t, pkA.SetConsumerRemovalTime(ctxA, id, removeAt))
		require.NoError(t, pkA.AppendConsumerToBeRemoved(ctxA, id, removeAt))
		return id
	}
	removed := seedStopped("consumer-alpha", "07-tendermint-0")
	pkA.MarkConsumerRemovedByGovernance(ctxA, removed)
	swept := seedStopped("consumer-beta", "07-tendermint-1")

	expA := pkA.ExportGenesis(ctxA)
	require.NoError(t, expA.Validate(), "export must validate")
	require.True(t, expA.ConsumerStates[0].RemovedByGovernance)
	require.False(t, expA.ConsumerStates[1].RemovedByGovernance)

	pkB, ctxB, ctrlB, mocksB := testkeeper.GetProviderKeeperAndCtx(t, testkeeper.NewInMemKeeperParams(t))
	defer ctrlB.Finish()
	mocksA.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).AnyTimes()
	mocksB.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).Return(nil, nil).AnyTimes()
	mocksB.MockBankKeeper.EXPECT().GetAllBalances(gomock.Any(), gomock.Any()).Return(sdk.NewCoins()).AnyTimes()
	_ = pkB.InitGenesis(ctxB, expA)

	require.True(t, pkB.IsConsumerRemovedByGovernance(ctxB, removed))
	require.False(t, pkB.IsConsumerRemovedByGovernance(ctxB, swept))

	// The record belongs to a stopped consumer only.
	expA.ConsumerStates[1].Phase = providertypes.CONSUMER_PHASE_LAUNCHED
	expA.ConsumerStates[1].RemovedByGovernance = true
	require.ErrorContains(t, expA.Validate(), "only set on a stopped consumer")
}
