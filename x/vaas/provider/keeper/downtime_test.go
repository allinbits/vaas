package keeper_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	tmtypes "github.com/cometbft/cometbft/types"

	ibctmtypes "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"

	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	testkeeper "github.com/allinbits/vaas/testutil/keeper"
	providerkeeper "github.com/allinbits/vaas/x/vaas/provider/keeper"
	"github.com/allinbits/vaas/x/vaas/provider/types"
	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

// setupDowntimeTest builds a launched consumer with a registered client and
// validator, wires infractionParams and spawnTime, and overrides
// windowEndTimestamp resolution to return windowEndTime (see
// Keeper.OverrideWindowEndTimestampForTest) -- so tests exercising the
// grace-period and evidence-age checks don't need to fabricate real IBC
// consensus states. Returns the keeper, context, mock controller, mocks, the
// consumer id, and the validator's provider consensus address.
func setupDowntimeTest(
	t *testing.T,
	infractionParams types.InfractionParameters,
	spawnTime time.Time,
	windowEndTime time.Time,
) (providerkeeper.Keeper, sdk.Context, *gomock.Controller, testkeeper.MockedKeepers, uint64, types.ProviderConsAddress) {
	t.Helper()
	// A trusting period no test's challengeable interval comes near, so the
	// per-client acceptance bound stays out of the way unless a test sets
	// its own through setupDowntimeTestWithTrustingPeriod.
	return setupDowntimeTestWithTrustingPeriod(t, infractionParams, spawnTime, windowEndTime, 365*24*time.Hour)
}

// setupDowntimeTestWithTrustingPeriod is setupDowntimeTest with the consumer
// client's trusting period, which the acceptance path reads, under the
// test's control.
func setupDowntimeTestWithTrustingPeriod(
	t *testing.T,
	infractionParams types.InfractionParameters,
	spawnTime time.Time,
	windowEndTime time.Time,
	trustingPeriod time.Duration,
) (providerkeeper.Keeper, sdk.Context, *gomock.Controller, testkeeper.MockedKeepers, uint64, types.ProviderConsAddress) {
	t.Helper()
	keeperParams := testkeeper.NewInMemKeeperParams(t)
	providerKeeper, ctx, ctrl, mocks := testkeeper.GetProviderKeeperAndCtx(t, keeperParams)

	consumerId := uint64(0)
	providerKeeper.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_LAUNCHED)
	providerKeeper.SetConsumerChainId(ctx, consumerId, "consumer-chain")
	require.NoError(t, providerKeeper.SetConsumerGenesis(ctx, consumerId, launchedConsumerGenesis()))
	providerKeeper.SetConsumerClientId(ctx, consumerId, "07-tendermint-0")
	providerKeeper.SetEquivocationEvidenceMinHeight(ctx, consumerId, 1)
	providerKeeper.SetInfractionParams(ctx, infractionParams)
	require.NoError(t, providerKeeper.SetConsumerInitializationParameters(ctx, consumerId, types.ConsumerInitializationParameters{
		SpawnTime: spawnTime,
	}))

	pubKey, err := cryptocodec.FromCmtPubKeyInterface(tmtypes.NewMockPV().PrivKey.PubKey())
	require.NoError(t, err)
	validator, err := stakingtypes.NewValidator(
		sdk.ValAddress(pubKey.Address()).String(),
		pubKey,
		stakingtypes.NewDescription("", "", "", "", ""),
	)
	require.NoError(t, err)
	consAddr, err := validator.GetConsAddr()
	require.NoError(t, err)
	providerAddr := types.NewProviderConsAddress(consAddr)
	cmtPubKey, err := validator.CmtConsPublicKey()
	require.NoError(t, err)
	require.NoError(t, providerKeeper.SetConsumerValidator(ctx, consumerId, types.ConsensusValidator{
		ProviderConsAddr: consAddr,
		Power:            1000,
		PublicKey:        &cmtPubKey,
		JoinHeight:       1,
	}))

	providerKeeper.OverrideWindowEndTimestampForTest(func(_ sdk.Context, _ string, _ int64) (time.Time, error) {
		return windowEndTime, nil
	})
	mocks.MockClientKeeper.EXPECT().GetClientState(gomock.Any(), "07-tendermint-0").
		Return(&ibctmtypes.ClientState{TrustingPeriod: trustingPeriod}, true).AnyTimes()

	return providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr
}

// TestHandleConsumerDowntimeRejectsEvidenceTooOldToStayChallengeable: an
// accusation is accepted only if its whole challenge window fits inside the
// consumer client's trusting period, counted from the window's anchor (the
// shared stub anchors both window boundaries at the same time here), so the
// accused can still verify a challenge header at the end of it. The
// parameter-level bound uses the default trusting period; this is what
// protects a consumer whose client trusts for less.
func TestHandleConsumerDowntimeRejectsEvidenceTooOldToStayChallengeable(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	// max age 72h, challenge window 168h: the default 240h interval, against
	// a client trusting for only 200h.
	infractionParams := downtimeParams(8, "0.5", 0, 168*time.Hour, 72*time.Hour)
	const trustingPeriod = 200 * time.Hour

	evidenceFor := func(providerAddr types.ProviderConsAddress) vaastypes.EvidencePacketData {
		return vaastypes.NewEvidencePacketData(providerAddr.ToSdkConsAddr(), 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	}

	t.Run("40h old: 40h + 168h reaches past the 200h trusting period", func(t *testing.T) {
		providerKeeper, ctx, ctrl, _, consumerId, providerAddr := setupDowntimeTestWithTrustingPeriod(t, infractionParams, spawnTime, windowEndTime, trustingPeriod)
		defer ctrl.Finish()
		ctx = ctx.WithBlockTime(windowEndTime.Add(40 * time.Hour))

		err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidenceFor(providerAddr))
		require.ErrorContains(t, err, "too old to stay challengeable against client 07-tendermint-0")
		_, err = providerKeeper.PendingDowntimeSlashes.Get(ctx, collections.Join3(consumerId, providerAddr.ToSdkConsAddr().Bytes(), int64(100)))
		require.ErrorIs(t, err, collections.ErrNotFound, "nothing may be queued for a rejected accusation")
	})

	t.Run("30h old: 30h + 168h still fits, accepted and priced", func(t *testing.T) {
		providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTestWithTrustingPeriod(t, infractionParams, spawnTime, windowEndTime, trustingPeriod)
		defer ctrl.Finish()
		ctx = ctx.WithBlockTime(windowEndTime.Add(30 * time.Hour))
		providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
		mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil)

		require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidenceFor(providerAddr)))
		_, err := providerKeeper.PendingDowntimeSlashes.Get(ctx, collections.Join3(consumerId, providerAddr.ToSdkConsAddr().Bytes(), int64(100)))
		require.NoError(t, err)
	})
}

// TestHandleConsumerDowntimeChallengeabilityBoundAnchorsTheWindowStart: the
// challengeability bound is measured from the window start's anchor, the
// consensus state a challenge of the window's first height verifies against,
// which can be up to a whole window of consumer blocks older than the
// window-end anchor. Evidence whose window end is young enough is still
// rejected when its window start is not.
func TestHandleConsumerDowntimeChallengeabilityBoundAnchorsTheWindowStart(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	// max age 72h, challenge window 168h, against a client trusting for 200h;
	// the evidence is 20h old by its window end, so the end alone would
	// leave 12h to spare.
	infractionParams := downtimeParams(8, "0.5", 0, 168*time.Hour, 72*time.Hour)
	const trustingPeriod = 200 * time.Hour
	const windowStart, windowEnd = int64(93), int64(100)

	evidenceFor := func(providerAddr types.ProviderConsAddress) vaastypes.EvidencePacketData {
		return vaastypes.NewEvidencePacketData(providerAddr.ToSdkConsAddr(), windowStart, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	}
	anchorWindowStart := func(k *providerkeeper.Keeper, lag time.Duration) {
		k.OverrideWindowEndTimestampForTest(func(_ sdk.Context, _ string, height int64) (time.Time, error) {
			switch height {
			case windowEnd:
				return windowEndTime, nil
			case windowStart:
				return windowEndTime.Add(-lag), nil
			}
			return time.Time{}, fmt.Errorf("unexpected anchor height %d", height)
		})
	}

	t.Run("window start anchored 15h before the end: 20h + 15h + 168h reaches past 200h", func(t *testing.T) {
		providerKeeper, ctx, ctrl, _, consumerId, providerAddr := setupDowntimeTestWithTrustingPeriod(t, infractionParams, spawnTime, windowEndTime, trustingPeriod)
		defer ctrl.Finish()
		anchorWindowStart(&providerKeeper, 15*time.Hour)
		ctx = ctx.WithBlockTime(windowEndTime.Add(20 * time.Hour))

		err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidenceFor(providerAddr))
		require.ErrorContains(t, err, "window start anchored 35h0m0s ago")
		_, err = providerKeeper.PendingDowntimeSlashes.Get(ctx, collections.Join3(consumerId, providerAddr.ToSdkConsAddr().Bytes(), windowEnd))
		require.ErrorIs(t, err, collections.ErrNotFound, "nothing may be queued for a rejected accusation")
	})

	t.Run("window start anchored 5h before the end: 20h + 5h + 168h still fits", func(t *testing.T) {
		providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTestWithTrustingPeriod(t, infractionParams, spawnTime, windowEndTime, trustingPeriod)
		defer ctrl.Finish()
		anchorWindowStart(&providerKeeper, 5*time.Hour)
		ctx = ctx.WithBlockTime(windowEndTime.Add(20 * time.Hour))
		providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
		mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil)

		require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidenceFor(providerAddr)))
		_, err := providerKeeper.PendingDowntimeSlashes.Get(ctx, collections.Join3(consumerId, providerAddr.ToSdkConsAddr().Bytes(), windowEnd))
		require.NoError(t, err)
	})

	t.Run("a window start the client cannot anchor is rejected", func(t *testing.T) {
		providerKeeper, ctx, ctrl, _, consumerId, providerAddr := setupDowntimeTestWithTrustingPeriod(t, infractionParams, spawnTime, windowEndTime, trustingPeriod)
		defer ctrl.Finish()
		providerKeeper.OverrideWindowEndTimestampForTest(func(_ sdk.Context, _ string, height int64) (time.Time, error) {
			if height == windowEnd {
				return windowEndTime, nil
			}
			return time.Time{}, fmt.Errorf("no consensus state at or below %d", height)
		})
		ctx = ctx.WithBlockTime(windowEndTime.Add(20 * time.Hour))

		err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidenceFor(providerAddr))
		require.ErrorContains(t, err, "cannot anchor the downtime evidence window start")
	})
}

// downtimeParams returns InfractionParameters carrying only the fields
// HandleConsumerDowntime reads; DoubleSign/Downtime slash-jail params are
// left nil since the downtime path queues a PendingDowntimeSlash instead of
// slashing directly.
func downtimeParams(window int64, minSigned string, gracePeriod, challengeWindow, maxAge time.Duration) types.InfractionParameters { //nolint:unparam // every scenario passes the same value; the helper stays generic
	return types.InfractionParameters{
		SignedBlocksWindow:      window,
		MinSignedPerWindow:      math.LegacyMustNewDecFromStr(minSigned),
		DowntimeGracePeriod:     gracePeriod,
		DowntimeChallengeWindow: challengeWindow,
		DowntimeEvidenceMaxAge:  maxAge,
	}
}

func TestHandleConsumerDowntimeAcceptsAndQueuesPricedSlash(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	// P=1000uphoton, resolved from an epoch record covering this window; C=2.
	providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil)

	consAddr := providerAddr.ToSdkConsAddr()
	evidencePacket := vaastypes.NewEvidencePacketData(
		consAddr,
		93,
		[]byte{0x3F}, // 6 of 8 missed; maxMissed for window=8,minSigned=0.5 is 4
		8,
		8,
		math.LegacyMustNewDecFromStr("0.5"),
	)

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.NoError(t, err)

	// The window resolves to an already-recorded epoch distribution (the run
	// seeded above at windowEndTime), i.e. an epoch that already paid out, so
	// the validator is NOT fee-excluded -- excluding it would dock a later,
	// wrong epoch. The (challengeable) pending slash below is still queued.
	require.False(t, providerKeeper.IsEpochDowntime(ctx, consumerId, consAddr))

	// windowStart 93, span 8 => window end (WindowEndHeight) 100.
	pending, err := providerKeeper.PendingDowntimeSlashes.Get(ctx, collections.Join3(consumerId, consAddr.Bytes(), int64(100)))
	require.NoError(t, err)
	require.Equal(t, int64(93), pending.WindowStartHeight)
	require.Equal(t, int64(8), pending.Span)
	require.Equal(t, int64(6), pending.MissedCount)
	// M = 6/8 = 0.75; slashTokens = P*M/C = 1000*0.75/2 = 375
	require.True(t, math.NewInt(375).Equal(pending.SlashTokens), "expected 375, got %s", pending.SlashTokens)
	require.Equal(t, windowEndTime.Add(7*24*time.Hour), pending.MaturesAt)
}

// TestHandleConsumerDowntimeCurrentEpochIsFeeExcluded is the affirmative side
// of infraction-epoch fee exclusion: a window falling in the current,
// not-yet-distributed epoch (no recorded run at or after it) DOES exclude the
// validator from that epoch's distribution, pricing the slash live.
func TestHandleConsumerDowntimeCurrentEpochIsFeeExcluded(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	// No epoch-share record at or after the window end: the window is in the
	// current, not-yet-distributed epoch, so P prices live (one bonded
	// validator here) and the exclusion applies.
	pp := types.DefaultParams()
	pp.FeesPerBlockAmount = math.NewInt(10)
	providerKeeper.SetParams(ctx, pp)
	mocks.MockStakingKeeper.EXPECT().GetBondedValidatorsByPower(gomock.Any()).
		Return([]stakingtypes.Validator{{}}, nil)
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil)

	consAddr := providerAddr.ToSdkConsAddr()
	evidencePacket := vaastypes.NewEvidencePacketData(
		consAddr, 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"),
	)

	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket))
	require.True(t, providerKeeper.IsEpochDowntime(ctx, consumerId, consAddr),
		"a current-epoch infraction must be excluded from that epoch's distribution")
}

func TestHandleConsumerDowntimeRejectsBelowThreshold(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, _, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	evidencePacket := vaastypes.NewEvidencePacketData(
		providerAddr.ToSdkConsAddr(),
		93,
		[]byte{0x07}, // 3 of 8 missed; maxMissed is 4, so this does not qualify
		8,
		8,
		math.LegacyMustNewDecFromStr("0.5"),
	)

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "does not exceed the infraction threshold")
}

// TestHandleConsumerDowntimeRejectsExactlyAtThreshold pins the strictness of
// the infraction threshold comparison: a window missing exactly MaxMissed()
// blocks (4 of 8 with min-signed 0.5) does not qualify as downtime -- only
// exceeding the threshold does.
func TestHandleConsumerDowntimeRejectsExactlyAtThreshold(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, _, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	evidencePacket := vaastypes.NewEvidencePacketData(
		providerAddr.ToSdkConsAddr(),
		93,
		[]byte{0x0F}, // exactly 4 of 8 missed == maxMissed: at the threshold, not past it
		8,
		8,
		math.LegacyMustNewDecFromStr("0.5"),
	)

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "does not exceed the infraction threshold")
}

func TestHandleConsumerEvidencePacketRejectsSpanExceedingWindow(t *testing.T) {
	keeperParams := testkeeper.NewInMemKeeperParams(t)
	providerKeeper, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, keeperParams)
	defer ctrl.Finish()

	consumerId := uint64(0)
	providerKeeper.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_LAUNCHED)

	// Span (8) exceeds the echoed window (4); rejected by
	// EvidencePacketData.Validate() before HandleConsumerDowntime ever runs.
	evidencePacket := vaastypes.EvidencePacketData{
		ValidatorAddr:      sdk.ConsAddress([]byte("downtime-cons-addr-1")),
		WindowEndHeight:    107,
		Infraction:         stakingtypes.Infraction_INFRACTION_DOWNTIME,
		WindowStartHeight:  100,
		MissedBlocksBitmap: []byte{0xFF},
		SignedBlocksWindow: 4,
		MinSignedPerWindow: math.LegacyMustNewDecFromStr("0.5"),
	}

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "window span cannot exceed")
}

func TestHandleConsumerDowntimeRejectsUnacceptableParams(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, _, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	// Echoes a window (10) that matches neither the current params (8) nor
	// any recorded previous params.
	evidencePacket := vaastypes.NewEvidencePacketData(
		providerAddr.ToSdkConsAddr(),
		93,
		[]byte{0x3F},
		8,
		10,
		math.LegacyMustNewDecFromStr("0.5"),
	)

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unacceptable downtime params")
}

// TestHandleConsumerDowntimeAcceptsMultipleDisjointPendingWindows asserts the
// core multi-window behavior: a second, disjoint window for the same
// (consumer, validator) pair is accepted -- and priced independently -- while
// the first slash is still pending. Both entries coexist in
// PendingDowntimeSlashes, keyed by their own window-end height.
func TestHandleConsumerDowntimeAcceptsMultipleDisjointPendingWindows(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil).Times(2)

	consAddr := providerAddr.ToSdkConsAddr()
	// windowStart 93, span 8 => window end 100.
	firstPacket := vaastypes.NewEvidencePacketData(consAddr, 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, firstPacket))

	// windowStart 101 > 100: disjoint from the first, accepted while it is
	// still pending.
	secondPacket := vaastypes.NewEvidencePacketData(consAddr, 101, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, secondPacket))

	first, err := providerKeeper.PendingDowntimeSlashes.Get(ctx, collections.Join3(consumerId, consAddr.Bytes(), int64(100)))
	require.NoError(t, err, "first window must still be pending")
	require.Equal(t, int64(93), first.WindowStartHeight)

	second, err := providerKeeper.PendingDowntimeSlashes.Get(ctx, collections.Join3(consumerId, consAddr.Bytes(), int64(108)))
	require.NoError(t, err, "second, disjoint window must also be pending")
	require.Equal(t, int64(101), second.WindowStartHeight)
}

// TestHandleConsumerDowntimeAcceptsDisjointWindowsOutOfOrder asserts that
// acceptance is order-independent: the later window [101, 108] arriving
// before the earlier window [93, 100] does not void it -- both are accepted,
// each queues its own priced pending slash. In between, a window
// intersecting the already-accepted later window from below ([95, 102]) is
// rejected, covering the direction where the accepted record sits above the
// incoming window.
func TestHandleConsumerDowntimeAcceptsDisjointWindowsOutOfOrder(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil).Times(2)

	consAddr := providerAddr.ToSdkConsAddr()
	// The later window [101, 108] arrives first.
	laterPacket := vaastypes.NewEvidencePacketData(consAddr, 101, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, laterPacket))

	// A window [95, 102] intersecting the accepted [101, 108] from below is
	// rejected.
	intersecting := vaastypes.NewEvidencePacketData(consAddr, 95, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, intersecting)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already accepted")

	// The earlier, disjoint window [93, 100] is still accepted after the
	// later one.
	earlierPacket := vaastypes.NewEvidencePacketData(consAddr, 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, earlierPacket))

	later, err := providerKeeper.PendingDowntimeSlashes.Get(ctx, collections.Join3(consumerId, consAddr.Bytes(), int64(108)))
	require.NoError(t, err, "later window must be pending")
	require.Equal(t, int64(101), later.WindowStartHeight)
	require.True(t, later.SlashTokens.IsPositive(), "later window must be priced")

	earlier, err := providerKeeper.PendingDowntimeSlashes.Get(ctx, collections.Join3(consumerId, consAddr.Bytes(), int64(100)))
	require.NoError(t, err, "earlier window accepted after the later one must be pending")
	require.Equal(t, int64(93), earlier.WindowStartHeight)
	require.True(t, earlier.SlashTokens.IsPositive(), "earlier window must be priced")

	// Both accepted records are retained, each carrying its own window start.
	laterAccepted, err := providerKeeper.AcceptedDowntimeWindows.Get(ctx, collections.Join3(consumerId, consAddr.Bytes(), int64(108)))
	require.NoError(t, err)
	require.Equal(t, int64(101), laterAccepted.WindowStart)
	earlierAccepted, err := providerKeeper.AcceptedDowntimeWindows.Get(ctx, collections.Join3(consumerId, consAddr.Bytes(), int64(100)))
	require.NoError(t, err)
	require.Equal(t, int64(93), earlierAccepted.WindowStart)
}

// TestHandleConsumerDowntimeRejectsOverlappingWhilePending asserts that a
// window intersecting one still pending for the same (consumer, validator)
// pair is rejected via the AcceptedDowntimeWindows intersection check, the
// same guard that rejects intersection after the earlier slash has matured
// and executed.
func TestHandleConsumerDowntimeRejectsOverlappingWhilePending(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil)

	consAddr := providerAddr.ToSdkConsAddr()
	firstPacket := vaastypes.NewEvidencePacketData(consAddr, 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, firstPacket))

	// A second window overlapping the first (start 95 <= window end 100) is
	// rejected while the first slash is still pending; ConversionRate is not
	// called again (verified by the single EXPECT() above and ctrl.Finish()).
	secondPacket := vaastypes.NewEvidencePacketData(consAddr, 95, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, secondPacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already accepted")
}

func TestHandleConsumerDowntimeRejectsOverlappingAcceptedWindow(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil).Times(2)

	consAddr := providerAddr.ToSdkConsAddr()
	// windowStart 93, span 8 => WindowEndHeight (window end) 100.
	pendingKey := collections.Join3(consumerId, consAddr.Bytes(), int64(100))

	firstPacket := vaastypes.NewEvidencePacketData(consAddr, 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, firstPacket))

	// Simulate the pending slash maturing and executing: the BeginBlock sweep
	// removes the PendingDowntimeSlashes entry (see SweepPendingDowntimeSlashes),
	// but the AcceptedDowntimeWindows record must be retained so a
	// re-submission for the same or an intersecting window is still caught.
	require.NoError(t, providerKeeper.PendingDowntimeSlashes.Remove(ctx, pendingKey))

	// An exact duplicate of the accepted window (same window end 100) is
	// rejected even though nothing is pending anymore.
	duplicate := vaastypes.NewEvidencePacketData(consAddr, 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, duplicate)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already accepted")

	// A window [95, 102] starting inside the accepted [93, 100] and ending
	// beyond it is likewise rejected.
	overlapping := vaastypes.NewEvidencePacketData(consAddr, 95, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	err = providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, overlapping)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already accepted")

	// A later, disjoint window (start 101 > 100) is accepted.
	later := vaastypes.NewEvidencePacketData(consAddr, 101, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, later))
}

// TestHandleConsumerDowntimeRejectsWindowStartingAtAcceptedEnd pins the
// closed-interval boundary of the intersection check from below: with
// [93, 100] accepted, new evidence [100, 107] shares exactly the boundary
// height 100 (newStart == retainedEnd) and is rejected.
func TestHandleConsumerDowntimeRejectsWindowStartingAtAcceptedEnd(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil)

	consAddr := providerAddr.ToSdkConsAddr()
	// windowStart 93, span 8 => window end 100.
	accepted := vaastypes.NewEvidencePacketData(consAddr, 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, accepted))

	// [100, 107] intersects the accepted [93, 100] only at height 100.
	touching := vaastypes.NewEvidencePacketData(consAddr, 100, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, touching)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already accepted")
}

// TestHandleConsumerDowntimeRejectsWindowEndingAtAcceptedStart pins the
// closed-interval boundary of the intersection check from above: with
// [101, 108] accepted, new evidence [94, 101] shares exactly the boundary
// height 101 (retainedStart == newEnd) and is rejected.
func TestHandleConsumerDowntimeRejectsWindowEndingAtAcceptedStart(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil)

	consAddr := providerAddr.ToSdkConsAddr()
	// windowStart 101, span 8 => window end 108.
	accepted := vaastypes.NewEvidencePacketData(consAddr, 101, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, accepted))

	// [94, 101] intersects the accepted [101, 108] only at height 101.
	touching := vaastypes.NewEvidencePacketData(consAddr, 94, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))
	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, touching)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already accepted")
}

func TestHandleConsumerDowntimeRejectsStaleEvidence(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, time.Hour)

	providerKeeper, ctx, ctrl, _, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	// The evidence is submitted 2h after the window ended; max age is 1h.
	ctx = ctx.WithBlockTime(windowEndTime.Add(2 * time.Hour))

	evidencePacket := vaastypes.NewEvidencePacketData(providerAddr.ToSdkConsAddr(), 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "too old: window ended")
}

func TestHandleConsumerDowntimeRejectsDuringGracePeriod(t *testing.T) {
	spawnTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	gracePeriod := 24 * time.Hour
	windowEndTime := spawnTime.Add(12 * time.Hour) // still within grace period
	infractionParams := downtimeParams(8, "0.5", gracePeriod, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, _, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	evidencePacket := vaastypes.NewEvidencePacketData(providerAddr.ToSdkConsAddr(), 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "grace period")
}

func TestHandleConsumerDowntimeGracePeriodDisabledSkipsCheck(t *testing.T) {
	spawnTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	windowEndTime := spawnTime // would still be "in grace period" if the check ran
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)

	providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(ctx).Return(math.LegacyNewDec(2), nil)

	evidencePacket := vaastypes.NewEvidencePacketData(providerAddr.ToSdkConsAddr(), 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.NoError(t, err)
}

func TestHandleConsumerDowntimeRejectsUnanchorableWindow(t *testing.T) {
	spawnTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	infractionParams := downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour)

	providerKeeper, ctx, ctrl, _, consumerId, providerAddr := setupDowntimeTest(t, infractionParams, spawnTime, time.Time{})
	defer ctrl.Finish()

	providerKeeper.OverrideWindowEndTimestampForTest(func(_ sdk.Context, _ string, _ int64) (time.Time, error) {
		return time.Time{}, fmt.Errorf("cannot anchor evidence window time")
	})

	evidencePacket := vaastypes.NewEvidencePacketData(providerAddr.ToSdkConsAddr(), 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot anchor")
}

func TestHandleConsumerDowntimeRejectsTooOldEvidence(t *testing.T) {
	keeperParams := testkeeper.NewInMemKeeperParams(t)
	providerKeeper, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, keeperParams)
	defer ctrl.Finish()

	consumerId := uint64(0)
	providerKeeper.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_LAUNCHED)
	providerKeeper.SetConsumerChainId(ctx, consumerId, "consumer-chain")
	providerKeeper.SetEquivocationEvidenceMinHeight(ctx, consumerId, 200)
	providerKeeper.SetInfractionParams(ctx, downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour))

	evidencePacket := vaastypes.NewEvidencePacketData(
		sdk.ConsAddress([]byte("downtime-cons-addr-1")),
		93, // window end height 100, below min height of 200
		[]byte{0x3F},
		8,
		8,
		math.LegacyMustNewDecFromStr("0.5"),
	)

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "too old")
}

func TestHandleConsumerDowntimeRejectsNoClient(t *testing.T) {
	keeperParams := testkeeper.NewInMemKeeperParams(t)
	providerKeeper, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, keeperParams)
	defer ctrl.Finish()

	consumerId := uint64(0)
	providerKeeper.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_LAUNCHED)
	providerKeeper.SetConsumerChainId(ctx, consumerId, "consumer-chain")
	providerKeeper.SetEquivocationEvidenceMinHeight(ctx, consumerId, 1)
	providerKeeper.SetInfractionParams(ctx, downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour))

	pubKey, _ := cryptocodec.FromCmtPubKeyInterface(tmtypes.NewMockPV().PrivKey.PubKey())
	validator, err := stakingtypes.NewValidator(sdk.ValAddress(pubKey.Address()).String(), pubKey, stakingtypes.NewDescription("", "", "", "", ""))
	require.NoError(t, err)
	consAddr, _ := validator.GetConsAddr()
	cmtPubKey, _ := validator.CmtConsPublicKey()
	require.NoError(t, providerKeeper.SetConsumerValidator(ctx, consumerId, types.ConsensusValidator{
		ProviderConsAddr: consAddr,
		Power:            1000,
		PublicKey:        &cmtPubKey,
		JoinHeight:       1,
	}))

	// No client id is registered for this consumer.
	evidencePacket := vaastypes.NewEvidencePacketData(sdk.ConsAddress(consAddr), 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))

	err = providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no IBC client found")
}

func TestHandleConsumerDowntimeRejectsValidatorNotInSet(t *testing.T) {
	keeperParams := testkeeper.NewInMemKeeperParams(t)
	providerKeeper, ctx, ctrl, mocks := testkeeper.GetProviderKeeperAndCtx(t, keeperParams)
	defer ctrl.Finish()

	consumerId := uint64(0)
	providerKeeper.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_LAUNCHED)
	providerKeeper.SetConsumerChainId(ctx, consumerId, "consumer-chain")
	providerKeeper.SetConsumerClientId(ctx, consumerId, "07-tendermint-0")
	providerKeeper.SetEquivocationEvidenceMinHeight(ctx, consumerId, 1)
	providerKeeper.SetInfractionParams(ctx, downtimeParams(8, "0.5", 0, 7*24*time.Hour, 72*time.Hour))

	// An address the accused could have rotated away from is looked up in
	// x/staking, which here knows no validator for it -- so the rotation
	// resolution cannot turn this into a member of the set.
	mocks.MockStakingKeeper.EXPECT().GetValidatorByConsAddr(gomock.Any(), gomock.Any()).
		Return(stakingtypes.Validator{}, stakingtypes.ErrNoValidatorFound).AnyTimes()

	// The reporting validator is never registered in the consumer's
	// validator set.
	evidencePacket := vaastypes.NewEvidencePacketData(sdk.ConsAddress([]byte("downtime-cons-addr-1")), 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"))

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not in the validator set")
}

func TestHandleConsumerEvidencePacketRejectsDoubleSign(t *testing.T) {
	keeperParams := testkeeper.NewInMemKeeperParams(t)
	providerKeeper, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, keeperParams)
	defer ctrl.Finish()

	consumerId := uint64(0)
	providerKeeper.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_LAUNCHED)

	evidencePacket := vaastypes.EvidencePacketData{
		ValidatorAddr:      sdk.ConsAddress([]byte("downtime-cons-addr-1")),
		WindowEndHeight:    100,
		Infraction:         stakingtypes.Infraction_INFRACTION_DOUBLE_SIGN,
		WindowStartHeight:  100,
		MissedBlocksBitmap: []byte{0x01},
		SignedBlocksWindow: 600,
		MinSignedPerWindow: math.LegacyMustNewDecFromStr("0.5"),
	}

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
}

func TestHandleConsumerEvidencePacketRejectsNonLaunchedConsumer(t *testing.T) {
	keeperParams := testkeeper.NewInMemKeeperParams(t)
	providerKeeper, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, keeperParams)
	defer ctrl.Finish()

	consumerId := uint64(0)
	providerKeeper.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_REGISTERED)

	evidencePacket := vaastypes.NewEvidencePacketData(
		sdk.ConsAddress([]byte("downtime-cons-addr-1")),
		100,
		[]byte{0x01},
		1,
		600,
		math.LegacyMustNewDecFromStr("0.5"),
	)

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
}

// TestHandleConsumerEvidencePacketRejectsPausedConsumer verifies that a paused
// consumer's evidence packets are rejected just like any other non-launched
// phase: while a consumer is paused there is no active downtime challenge
// window to accept new evidence into.
func TestHandleConsumerEvidencePacketRejectsPausedConsumer(t *testing.T) {
	keeperParams := testkeeper.NewInMemKeeperParams(t)
	providerKeeper, ctx, ctrl, _ := testkeeper.GetProviderKeeperAndCtx(t, keeperParams)
	defer ctrl.Finish()

	consumerId := uint64(0)
	providerKeeper.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_PAUSED)

	evidencePacket := vaastypes.NewEvidencePacketData(
		sdk.ConsAddress([]byte("downtime-cons-addr-1")),
		100,
		[]byte{0x01},
		1,
		600,
		math.LegacyMustNewDecFromStr("0.5"),
	)

	err := providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, evidencePacket)
	require.Error(t, err)
}

// TestHandleConsumerDowntimeAcrossGovernanceSLAChange exercises the
// change-tolerance machinery end to end from the governance path: after
// A MsgUpdateParams diff redefines the downtime SLA, evidence still in
// flight -- computed and echoed under the superseded window -- keeps being
// accepted and is judged against the threshold it was computed under, evidence
// under the new window is accepted too, and once the tolerance horizon elapses
// the superseded window is refused.
func TestHandleConsumerDowntimeAcrossGovernanceSLAChange(t *testing.T) {
	windowEndTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	spawnTime := windowEndTime.Add(-30 * 24 * time.Hour)

	oldSLA := types.DefaultInfractionParameters()
	oldSLA.SignedBlocksWindow = 8
	oldSLA.MinSignedPerWindow = math.LegacyMustNewDecFromStr("0.5")
	oldSLA.DowntimeGracePeriod = 0

	providerKeeper, ctx, ctrl, mocks, consumerId, providerAddr := setupDowntimeTest(t, oldSLA, spawnTime, windowEndTime)
	defer ctrl.Finish()
	ctx = ctx.WithBlockTime(windowEndTime)
	consAddr := providerAddr.ToSdkConsAddr()

	// Pricing inputs for every accepted window below.
	providerKeeper.SetEpochShareRecord(ctx, consumerId, windowEndTime, math.NewInt(1000))
	mocks.MockPhotonKeeper.EXPECT().ConversionRate(gomock.Any()).Return(math.LegacyNewDec(2), nil).AnyTimes()

	// Governance doubles the SLA window, which also doubles the tolerated
	// misses: maxMissed goes from 8 - ceil(0.5*8) = 4 to 16 - ceil(0.5*16) = 8.
	newWindow := int64(16)
	msgSrv := providerkeeper.NewMsgServerImpl(&providerKeeper)
	_, err := msgSrv.UpdateParams(ctx, &types.MsgUpdateParams{
		Authority:            providerKeeper.GetAuthority(),
		InfractionParameters: &types.InfractionParametersUpdate{SignedBlocksWindow: &newWindow},
	})
	require.NoError(t, err)

	// A window computed under the superseded SLA is still accepted, and is
	// judged by the threshold it echoes: 6 missed of 8 exceeds the superseded
	// maxMissed of 4, while the live maxMissed of 8 would have rejected it. So
	// this asserts both halves -- acceptance of the superseded params, and that
	// the packet's own echoed values drive the threshold.
	inFlight := vaastypes.NewEvidencePacketData(
		consAddr, 93, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"),
	)
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, inFlight))
	has, err := providerKeeper.PendingDowntimeSlashes.Has(ctx, collections.Join3(consumerId, consAddr.Bytes(), inFlight.WindowEndHeight))
	require.NoError(t, err)
	require.True(t, has, "evidence echoing the superseded SLA must still queue a slash")

	// A disjoint window computed under the new SLA is accepted as well: 9
	// missed of 16 exceeds the new maxMissed of 8.
	underNewSLA := vaastypes.NewEvidencePacketData(
		consAddr, 201, []byte{0xFF, 0x01}, 16, 16, math.LegacyMustNewDecFromStr("0.5"),
	)
	require.NoError(t, providerKeeper.HandleConsumerEvidencePacket(ctx, consumerId, underNewSLA))
	has, err = providerKeeper.PendingDowntimeSlashes.Has(ctx, collections.Join3(consumerId, consAddr.Bytes(), underNewSLA.WindowEndHeight))
	require.NoError(t, err)
	require.True(t, has, "evidence echoing the live SLA must queue a slash")

	// Once the tolerance horizon has elapsed the superseded SLA is no longer
	// accepted: nothing computed under it can still be inside its challenge
	// window, so a consumer echoing it is stating something impossible.
	horizon := oldSLA.DowntimeEvidenceMaxAge + oldSLA.DowntimeChallengeWindow
	stale := ctx.WithBlockTime(ctx.BlockTime().Add(horizon + time.Second))
	late := vaastypes.NewEvidencePacketData(
		consAddr, 301, []byte{0x3F}, 8, 8, math.LegacyMustNewDecFromStr("0.5"),
	)
	err = providerKeeper.HandleConsumerEvidencePacket(stale, consumerId, late)
	require.ErrorContains(t, err, "unacceptable downtime params")
}

func TestEvidencePacketDataJSONRoundTrip(t *testing.T) {
	addr := sdk.ConsAddress([]byte{0x01, 0x02, 0x03, 0x04, 0x05})
	packet := vaastypes.NewEvidencePacketData(addr, 42, []byte{0x01}, 1, 600, math.LegacyMustNewDecFromStr("0.5"))

	bz := packet.GetBytes()

	var decoded vaastypes.EvidencePacketData
	err := json.Unmarshal(bz, &decoded)
	require.NoError(t, err)
	require.Equal(t, packet.ValidatorAddr, decoded.ValidatorAddr)
	require.Equal(t, packet.WindowEndHeight, decoded.WindowEndHeight)
	require.Equal(t, packet.Infraction, decoded.Infraction)
}
