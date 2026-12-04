package types_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	tmtypes "github.com/cometbft/cometbft/types"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	commitmenttypes "github.com/cosmos/ibc-go/v10/modules/core/23-commitment/types"
	ibctmtypes "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"

	"cosmossdk.io/math"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/allinbits/vaas/testutil/crypto"
	"github.com/allinbits/vaas/x/vaas/consumer/types"
	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

const (
	chainID                      = "gaia"
	trustingPeriod time.Duration = time.Hour * 24 * 7 * 2
	ubdPeriod      time.Duration = time.Hour * 24 * 7 * 3
	maxClockDrift  time.Duration = time.Second * 10
)

var (
	height      = clienttypes.NewHeight(0, 4)
	upgradePath = []string{"upgrade", "upgradedIBCState"}
)

func TestValidateInitialGenesisState(t *testing.T) {
	cId := crypto.NewCryptoIdentityFromIntSeed(238934)
	pubKey := cId.TMCryptoPubKey()

	validator := tmtypes.NewValidator(pubKey, 1)
	valSet := tmtypes.NewValidatorSet([]*tmtypes.Validator{validator})
	valHash := valSet.Hash()
	valUpdates := tmtypes.TM2PB.ValidatorUpdates(valSet)

	cs := ibctmtypes.NewClientState(chainID, ibctmtypes.DefaultTrustLevel, trustingPeriod, ubdPeriod, maxClockDrift, height, commitmenttypes.GetSDKSpecs(), upgradePath)
	consensusState := ibctmtypes.NewConsensusState(time.Now(), commitmenttypes.NewMerkleRoot([]byte("apphash")), valHash)

	params := vaastypes.DefaultConsumerParams()

	cases := []struct {
		name     string
		gs       *types.GenesisState
		expError bool
	}{
		{
			"valid new consumer genesis state",
			types.NewInitialGenesisState(cs, consensusState, valUpdates, params),
			false,
		},
		{
			"invalid new consumer genesis state: nil client state",
			types.NewInitialGenesisState(nil, consensusState, valUpdates, params),
			true,
		},
		{
			"invalid new consumer genesis state: invalid client state",
			types.NewInitialGenesisState(&ibctmtypes.ClientState{ChainId: "badClientState"},
				consensusState, valUpdates, params),
			true,
		},
		{
			"invalid new consumer genesis state: nil consensus state",
			types.NewInitialGenesisState(cs, nil, valUpdates, params),
			true,
		},
		{
			"invalid new consumer genesis state: invalid consensus state",
			types.NewInitialGenesisState(cs, &ibctmtypes.ConsensusState{Timestamp: time.Now()},
				valUpdates, params),
			true,
		},
		{
			"invalid new consumer genesis state: provider client id not empty",
			&types.GenesisState{
				Params:   params,
				NewChain: true,
				Provider: vaastypes.ProviderInfo{
					ClientState:    cs,
					ConsensusState: consensusState,
					InitialValSet:  valUpdates,
				},
				ProviderClientId: "vaasclient",
			},
			true,
		},
		{
			"invalid new consumer genesis state: nil initial validator set",
			types.NewInitialGenesisState(cs, consensusState, nil, params),
			true,
		},
		{
			"invalid new consumer genesis state: invalid consensus state validator set hash",
			types.NewInitialGenesisState(
				cs, ibctmtypes.NewConsensusState(
					time.Now(), commitmenttypes.NewMerkleRoot([]byte("apphash")), []byte("wrong_length_hash")),
				valUpdates, params),
			true,
		},
		{
			"invalid new consumer genesis state: initial validator set does not match validator set hash",
			types.NewInitialGenesisState(
				cs, ibctmtypes.NewConsensusState(
					time.Now(), commitmenttypes.NewMerkleRoot([]byte("apphash")), []byte("9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08")),
				valUpdates, params),
			true,
		},
		{
			"invalid new consumer genesis state: initial validator set does not match validator set hash",
			types.NewInitialGenesisState(
				cs, ibctmtypes.NewConsensusState(
					time.Now(), commitmenttypes.NewMerkleRoot([]byte("apphash")), []byte("9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08")),
				valUpdates, params),
			true,
		},
		{
			"invalid new consumer genesis state: invalid params - vaasTimeoutPeriod",
			types.NewInitialGenesisState(cs, consensusState, valUpdates,
				vaastypes.NewConsumerParams(
					0,
					vaastypes.DefaultHistoricalEntries,
					vaastypes.DefaultConsumerUnbondingPeriod,
					vaastypes.DefaultSafeModeThreshold,
				)),
			true,
		},
	}

	for _, c := range cases {
		err := c.gs.Validate()
		if c.expError {
			require.Error(t, err, "%s did not return expected error", c.name)
		} else {
			require.NoError(t, err, "%s returned unexpected error", c.name)
		}
	}
}

// TestValidateMissedBlockBitmapLength verifies that GenesisState.Validate
// rejects an imported MissedBlockBitmapEntry whose bitmap length does not
// match ceil(params.SignedBlocksWindow/8). TrackMissedBlocks
// (x/vaas/consumer/keeper/downtime.go) indexes into this bitmap based on the
// current window; an unguarded mismatched length imported straight from
// genesis would otherwise only be caught at BeginBlock, potentially halting
// the chain.
func TestValidateMissedBlockBitmapLength(t *testing.T) {
	cId := crypto.NewCryptoIdentityFromIntSeed(238934)
	pubKey := cId.TMCryptoPubKey()

	validator := tmtypes.NewValidator(pubKey, 1)
	valSet := tmtypes.NewValidatorSet([]*tmtypes.Validator{validator})
	valUpdates := tmtypes.TM2PB.ValidatorUpdates(valSet)

	params := vaastypes.DefaultConsumerParams()
	wantLen := int((params.SignedBlocksWindow + 7) / 8)

	// A restart export is the genesis that carries a bitmap; a new chain
	// refuses one before its length is looked at.
	base := func() *types.GenesisState {
		return types.NewRestartGenesisState("07-tendermint-0", valUpdates, params)
	}

	t.Run("correct length is valid", func(t *testing.T) {
		gs := base()
		gs.MissedBlockBitmaps = []types.MissedBlockBitmapEntry{
			{Addr: []byte("validator-addr-one"), Bitmap: make([]byte, wantLen)},
		}
		require.NoError(t, gs.Validate())
	})

	t.Run("undersized bitmap is rejected", func(t *testing.T) {
		gs := base()
		gs.MissedBlockBitmaps = []types.MissedBlockBitmapEntry{
			{Addr: []byte("validator-addr-one"), Bitmap: make([]byte, wantLen-1)},
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "missed block bitmap")
	})

	t.Run("oversized bitmap is rejected", func(t *testing.T) {
		gs := base()
		gs.MissedBlockBitmaps = []types.MissedBlockBitmapEntry{
			{Addr: []byte("validator-addr-one"), Bitmap: make([]byte, wantLen+1)},
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "missed block bitmap")
	})

	t.Run("zero-length bitmap is rejected", func(t *testing.T) {
		gs := base()
		gs.MissedBlockBitmaps = []types.MissedBlockBitmapEntry{
			{Addr: []byte("validator-addr-one"), Bitmap: nil},
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "missed block bitmap")
	})
}

// TestValidateStagedDowntimeParams verifies that GenesisState.Validate
// rejects a StagedDowntimeParams entry that would otherwise bypass the
// keeper's validDowntimeParams filter (InitGenesis sets it directly into the
// collection) and later panic applyStagedDowntimeParams's
// minSigned.MulInt64 call at the next window close.
func TestValidateStagedDowntimeParams(t *testing.T) {
	cId := crypto.NewCryptoIdentityFromIntSeed(238934)
	pubKey := cId.TMCryptoPubKey()

	validator := tmtypes.NewValidator(pubKey, 1)
	valSet := tmtypes.NewValidatorSet([]*tmtypes.Validator{validator})
	valUpdates := tmtypes.TM2PB.ValidatorUpdates(valSet)

	params := vaastypes.DefaultConsumerParams()

	// A restart export is the genesis that carries staged params; a new
	// chain refuses them before their values are looked at.
	base := func() *types.GenesisState {
		return types.NewRestartGenesisState("07-tendermint-0", valUpdates, params)
	}

	t.Run("valid staged downtime params", func(t *testing.T) {
		gs := base()
		gs.StagedDowntimeParams = &vaastypes.DowntimeParams{
			SignedBlocksWindow: 200,
			MinSignedPerWindow: math.LegacyNewDecWithPrec(6, 1),
		}
		require.NoError(t, gs.Validate())
	})

	t.Run("nil MinSignedPerWindow is rejected", func(t *testing.T) {
		gs := base()
		gs.StagedDowntimeParams = &vaastypes.DowntimeParams{
			SignedBlocksWindow: 200,
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "staged downtime params")
	})

	t.Run("non-positive signed blocks window is rejected", func(t *testing.T) {
		gs := base()
		gs.StagedDowntimeParams = &vaastypes.DowntimeParams{
			SignedBlocksWindow: 0,
			MinSignedPerWindow: math.LegacyNewDecWithPrec(6, 1),
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "staged downtime params")
	})

	t.Run("min signed per window out of range is rejected", func(t *testing.T) {
		gs := base()
		gs.StagedDowntimeParams = &vaastypes.DowntimeParams{
			SignedBlocksWindow: 200,
			MinSignedPerWindow: math.LegacyOneDec(),
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "staged downtime params")
	})
}

func TestValidateRestartConsumerGenesisState(t *testing.T) {
	cId := crypto.NewCryptoIdentityFromIntSeed(234234)
	pubKey := cId.TMCryptoPubKey()

	validator := tmtypes.NewValidator(pubKey, 1)
	valSet := tmtypes.NewValidatorSet([]*tmtypes.Validator{validator})
	valHash := valSet.Hash()
	valUpdates := tmtypes.TM2PB.ValidatorUpdates(valSet)

	cs := ibctmtypes.NewClientState(chainID, ibctmtypes.DefaultTrustLevel, trustingPeriod, ubdPeriod, maxClockDrift, height, commitmenttypes.GetSDKSpecs(), upgradePath)
	consensusState := ibctmtypes.NewConsensusState(time.Now(), commitmenttypes.NewMerkleRoot([]byte("apphash")), valHash)

	params := vaastypes.DefaultConsumerParams()

	cases := []struct {
		name     string
		gs       *types.GenesisState
		expError bool
	}{
		{
			"valid restart consumer genesis state: provider client already pinned",
			types.NewRestartGenesisState("vaasclient", valUpdates, params),
			false,
		},
		{
			"valid restart consumer genesis state: not yet pinned (empty provider client id)",
			types.NewRestartGenesisState("", valUpdates, params),
			false,
		},
		{
			"invalid restart consumer genesis: client state defined",
			&types.GenesisState{
				Params:   params,
				NewChain: false,
				Provider: vaastypes.ProviderInfo{
					ClientState:    cs,
					ConsensusState: nil,
					InitialValSet:  valUpdates,
				},
				ProviderClientId: "vaasclient",
			},
			true,
		},
		{
			"invalid restart consumer genesis: consensus state defined",
			&types.GenesisState{
				Params:   params,
				NewChain: false,
				Provider: vaastypes.ProviderInfo{
					ClientState:    nil,
					ConsensusState: consensusState,
					InitialValSet:  valUpdates,
				},
				ProviderClientId: "vaasclient",
			},
			true,
		},
		{
			"invalid restart consumer genesis state: nil initial validator set",
			types.NewRestartGenesisState("vaasclient", nil, params),
			true,
		},
		{
			"invalid restart consumer genesis state: invalid params",
			types.NewRestartGenesisState("vaasclient", valUpdates,
				vaastypes.NewConsumerParams(
					0,
					vaastypes.DefaultHistoricalEntries,
					vaastypes.DefaultConsumerUnbondingPeriod,
					vaastypes.DefaultSafeModeThreshold,
				)),
			true,
		},
	}

	for _, c := range cases {
		err := c.gs.Validate()
		if c.expError {
			require.Error(t, err, "%s did not return expected error", c.name)
		} else {
			require.NoError(t, err, "%s returned unexpected error", c.name)
		}
	}
}

// TestValidatePendingEvidencePackets verifies that GenesisState.Validate
// rejects a PendingEvidencePacketEntry whose bytes would not survive the
// keeper: SendEvidencePackets silently drops any stored entry it cannot
// unmarshal, and the queue is the only remaining copy of the evidence once
// the source window closes.
func TestValidatePendingEvidencePackets(t *testing.T) {
	cId := crypto.NewCryptoIdentityFromIntSeed(238934)
	pubKey := cId.TMCryptoPubKey()

	validator := tmtypes.NewValidator(pubKey, 1)
	valSet := tmtypes.NewValidatorSet([]*tmtypes.Validator{validator})
	valUpdates := tmtypes.TM2PB.ValidatorUpdates(valSet)

	params := vaastypes.DefaultConsumerParams()

	addr := sdk.ConsAddress("validator-evidence-1")
	packet := vaastypes.NewEvidencePacketData(addr, 1, []byte{0xFF, 0x03}, 10, 100, math.LegacyNewDecWithPrec(5, 1))

	// A restart export is the genesis that carries a queued packet; a new
	// chain refuses one before its bytes are looked at.
	base := func() *types.GenesisState {
		return types.NewRestartGenesisState("07-tendermint-0", valUpdates, params)
	}

	t.Run("valid pending evidence packet", func(t *testing.T) {
		gs := base()
		gs.PendingEvidencePackets = []types.PendingEvidencePacketEntry{
			{Addr: addr, Packet: packet.GetBytes()},
		}
		require.NoError(t, gs.Validate())
	})

	t.Run("empty addr is rejected", func(t *testing.T) {
		gs := base()
		gs.PendingEvidencePackets = []types.PendingEvidencePacketEntry{
			{Addr: nil, Packet: packet.GetBytes()},
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "pending evidence packet")
	})

	t.Run("non-JSON packet bytes are rejected", func(t *testing.T) {
		gs := base()
		gs.PendingEvidencePackets = []types.PendingEvidencePacketEntry{
			{Addr: addr, Packet: []byte("{not json")},
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "pending evidence packet")
	})

	t.Run("packet failing EvidencePacketData.Validate is rejected", func(t *testing.T) {
		gs := base()
		bad := packet
		bad.WindowStartHeight = 0
		gs.PendingEvidencePackets = []types.PendingEvidencePacketEntry{
			{Addr: addr, Packet: bad.GetBytes()},
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "pending evidence packet")
	})

	t.Run("addr mismatching the packet's validator addr is rejected", func(t *testing.T) {
		gs := base()
		gs.PendingEvidencePackets = []types.PendingEvidencePacketEntry{
			{Addr: sdk.ConsAddress("validator-evidence-2"), Packet: packet.GetBytes()},
		}
		err := gs.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "does not match packet validator addr")
	})
}

// TestValidateNewChainRejectsConsumerInDebt: the debt flag is provider-relayed
// state, so a chain that never launched cannot carry it; a restart genesis
// legitimately can, preserving the debt gate until the next VSC re-asserts it.
func TestValidateNewChainRejectsConsumerInDebt(t *testing.T) {
	cId := crypto.NewCryptoIdentityFromIntSeed(882641)
	pubKey := cId.TMCryptoPubKey()
	validator := tmtypes.NewValidator(pubKey, 1)
	valSet := tmtypes.NewValidatorSet([]*tmtypes.Validator{validator})
	valUpdates := tmtypes.TM2PB.ValidatorUpdates(valSet)

	cs := ibctmtypes.NewClientState(chainID, ibctmtypes.DefaultTrustLevel, trustingPeriod, ubdPeriod, maxClockDrift, height, commitmenttypes.GetSDKSpecs(), upgradePath)
	consensusState := ibctmtypes.NewConsensusState(time.Now(), commitmenttypes.NewMerkleRoot([]byte("apphash")), valSet.Hash())
	params := vaastypes.DefaultConsumerParams()

	newChain := types.NewInitialGenesisState(cs, consensusState, valUpdates, params)
	newChain.ConsumerInDebt = true
	err := newChain.Validate()
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot start in debt")

	restart := types.NewRestartGenesisState("07-tendermint-0", valUpdates, params)
	restart.ConsumerInDebt = true
	require.NoError(t, restart.Validate(), "a restart genesis may carry the debt flag")
}

// TestValidateRejectsAnInitialValidatorWithoutPower: InitGenesis hands the
// initial set to CometBFT as is, and CometBFT refuses a validator set that
// carries a validator without voting power, so the entry is refused at
// validation rather than halting the node at start. The export of a running
// chain never writes one (the keeper stores no validator at power zero).
func TestValidateRejectsAnInitialValidatorWithoutPower(t *testing.T) {
	cId := crypto.NewCryptoIdentityFromIntSeed(770013)
	pubKey := cId.TMCryptoPubKey()
	validator := tmtypes.NewValidator(pubKey, 1)
	valSet := tmtypes.NewValidatorSet([]*tmtypes.Validator{validator})

	cs := ibctmtypes.NewClientState(chainID, ibctmtypes.DefaultTrustLevel, trustingPeriod, ubdPeriod, maxClockDrift, height, commitmenttypes.GetSDKSpecs(), upgradePath)
	consensusState := ibctmtypes.NewConsensusState(time.Now(), commitmenttypes.NewMerkleRoot([]byte("apphash")), valSet.Hash())
	params := vaastypes.DefaultConsumerParams()

	for _, power := range []int64{0, -1} {
		valUpdates := tmtypes.TM2PB.ValidatorUpdates(valSet)
		valUpdates[0].Power = power

		err := types.NewInitialGenesisState(cs, consensusState, valUpdates, params).Validate()
		require.Error(t, err, "new chain, power %d", power)
		require.Contains(t, err.Error(), "want positive")

		err = types.NewRestartGenesisState("07-tendermint-0", valUpdates, params).Validate()
		require.Error(t, err, "restart, power %d", power)
		require.Contains(t, err.Error(), "want positive")
	}
}

// TestValidateNewChainRejectsRestartOnlyState: the fields keeper.ExportGenesis
// writes for a restart are refused on a new chain, where a provider-authored
// genesis never sets them: a watermark would drop the first VSC ids, a
// staleness clock would start the chain already stale, and the downtime
// window, the evidence queue and the staged params belong to a chain that has
// run. A restart genesis carries every one of them.
func TestValidateNewChainRejectsRestartOnlyState(t *testing.T) {
	cId := crypto.NewCryptoIdentityFromIntSeed(770014)
	pubKey := cId.TMCryptoPubKey()
	validator := tmtypes.NewValidator(pubKey, 1)
	valSet := tmtypes.NewValidatorSet([]*tmtypes.Validator{validator})
	valUpdates := tmtypes.TM2PB.ValidatorUpdates(valSet)

	cs := ibctmtypes.NewClientState(chainID, ibctmtypes.DefaultTrustLevel, trustingPeriod, ubdPeriod, maxClockDrift, height, commitmenttypes.GetSDKSpecs(), upgradePath)
	consensusState := ibctmtypes.NewConsensusState(time.Now(), commitmenttypes.NewMerkleRoot([]byte("apphash")), valSet.Hash())
	params := vaastypes.DefaultConsumerParams()

	now := time.Now().UTC()
	addr := sdk.ConsAddress("restart-only-valaddr") // 20 bytes, the consensus address width
	packet := vaastypes.NewEvidencePacketData(addr, 1, []byte{0xFF, 0x03}, 10, 100, math.LegacyNewDecWithPrec(5, 1))
	bitmap := make([]byte, (params.SignedBlocksWindow+7)/8)

	cases := map[string]func(gs *types.GenesisState){
		"highest_valset_update_id": func(gs *types.GenesisState) { gs.HighestValsetUpdateId = 7 },
		"last_vsc_recv_time":       func(gs *types.GenesisState) { gs.LastVscRecvTime = &now },
		"missed_block_bitmaps": func(gs *types.GenesisState) {
			gs.MissedBlockBitmaps = []types.MissedBlockBitmapEntry{{Addr: addr, Bitmap: bitmap}}
		},
		"first_tracked_heights": func(gs *types.GenesisState) {
			gs.FirstTrackedHeights = []types.FirstTrackedHeightEntry{{Addr: addr, Height: 3}}
		},
		"pending_evidence_packets": func(gs *types.GenesisState) {
			gs.PendingEvidencePackets = []types.PendingEvidencePacketEntry{{Addr: addr, Packet: packet.GetBytes()}}
		},
		"staged_downtime_params": func(gs *types.GenesisState) {
			gs.StagedDowntimeParams = &vaastypes.DowntimeParams{SignedBlocksWindow: 50, MinSignedPerWindow: math.LegacyNewDecWithPrec(5, 1)}
		},
	}
	for field, set := range cases {
		newChain := types.NewInitialGenesisState(cs, consensusState, valUpdates, params)
		set(newChain)
		err := newChain.Validate()
		require.Error(t, err, field)
		require.Contains(t, err.Error(), field+" cannot be set for a new chain")

		restart := types.NewRestartGenesisState("07-tendermint-0", valUpdates, params)
		set(restart)
		require.NoError(t, restart.Validate(), "a restart genesis carries %s", field)
	}
}
