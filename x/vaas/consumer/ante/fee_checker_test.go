package ante

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"

	transfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"
	ibctm "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"

	sdkmath "cosmossdk.io/math"

	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	consumertypes "github.com/allinbits/vaas/x/vaas/consumer/types"
)

// pinned is the client id mockConsumerKeeper reports as pinned, and latest
// the height the tests set as its latest.
const (
	pinned = "07-tendermint-0"
	latest = 10
)

func recvOn(clientID string) *channeltypesv2.MsgRecvPacket {
	return &channeltypesv2.MsgRecvPacket{Packet: channeltypesv2.Packet{DestinationClient: clientID}}
}

func ackOn(clientID string) *channeltypesv2.MsgAcknowledgement {
	return &channeltypesv2.MsgAcknowledgement{Packet: channeltypesv2.Packet{SourceClient: clientID}}
}

func timeoutOn(clientID string) *channeltypesv2.MsgTimeout {
	return &channeltypesv2.MsgTimeout{Packet: channeltypesv2.Packet{SourceClient: clientID}}
}

func updateOf(clientID string) *clienttypes.MsgUpdateClient {
	return &clienttypes.MsgUpdateClient{ClientId: clientID}
}

func providerHeader(height int64) *ibctm.Header {
	return &ibctm.Header{SignedHeader: &cmtproto.SignedHeader{Header: &cmtproto.Header{ChainID: "provider", Height: height}}}
}

func mustUpdate(clientID string, clientMsg ibcexported.ClientMessage) *clienttypes.MsgUpdateClient {
	msg, err := clienttypes.NewMsgUpdateClient(clientID, clientMsg, "")
	if err != nil {
		panic(err)
	}
	return msg
}

// updateTo is an update of the client carrying a provider header at height.
func updateTo(clientID string, height int64) *clienttypes.MsgUpdateClient {
	return mustUpdate(clientID, providerHeader(height))
}

func misbehaviourOf(clientID string) *clienttypes.MsgUpdateClient {
	return mustUpdate(clientID, &ibctm.Misbehaviour{Header1: providerHeader(latest + 1), Header2: providerHeader(latest + 1)})
}

func latestAt(height uint64) func() ibcexported.Height {
	return func() ibcexported.Height { return clienttypes.NewHeight(0, height) }
}

// TestIsPinnedClientRelayTx: only deliveries to, and acknowledgements and
// timeouts of packets sent over, the pinned client, with updates of that
// client, are the relayer's work on it, and so are updates of it on their own
// that each move it past its latest height; an update that moves nothing
// forward is not, and one message about anything else disqualifies the
// transaction.
func TestIsPinnedClientRelayTx(t *testing.T) {
	const other = "07-tendermint-1"
	testCases := []struct {
		name string
		msgs []sdk.Msg
		want bool
	}{
		{name: "a delivery", msgs: []sdk.Msg{recvOn(pinned)}, want: true},
		{name: "an acknowledgement", msgs: []sdk.Msg{ackOn(pinned)}, want: true},
		{name: "a timeout", msgs: []sdk.Msg{timeoutOn(pinned)}, want: true},
		{name: "an update with deliveries", msgs: []sdk.Msg{updateOf(pinned), recvOn(pinned), ackOn(pinned)}, want: true},
		{name: "an update to an older height with deliveries", msgs: []sdk.Msg{updateTo(pinned, latest-1), recvOn(pinned)}, want: true},
		{name: "a standalone update to a newer height", msgs: []sdk.Msg{updateTo(pinned, latest+1)}, want: true},
		{name: "standalone updates all to newer heights", msgs: []sdk.Msg{updateTo(pinned, latest+1), updateTo(pinned, latest+2)}, want: true},
		{name: "no messages", msgs: nil},
		{name: "a standalone update at the latest height", msgs: []sdk.Msg{updateTo(pinned, latest)}},
		{name: "a standalone update to an older height", msgs: []sdk.Msg{updateTo(pinned, latest-1)}},
		{name: "standalone updates, one to an older height", msgs: []sdk.Msg{updateTo(pinned, latest+1), updateTo(pinned, latest-1)}},
		{name: "standalone updates, the second backfilling below the first", msgs: []sdk.Msg{updateTo(pinned, latest+5), updateTo(pinned, latest+2)}},
		{name: "standalone updates to the same newer height", msgs: []sdk.Msg{updateTo(pinned, latest+1), updateTo(pinned, latest+1)}},
		{name: "a standalone update with no header", msgs: []sdk.Msg{updateOf(pinned)}},
		{name: "a standalone misbehaviour", msgs: []sdk.Msg{misbehaviourOf(pinned)}},
		{name: "a newer update of another client", msgs: []sdk.Msg{updateTo(other, latest+1)}},
		{name: "a newer update with a user message", msgs: []sdk.Msg{updateTo(pinned, latest+1), bankSendMsg()}},
		{name: "a delivery to another client", msgs: []sdk.Msg{recvOn(other)}},
		{name: "an acknowledgement over another client", msgs: []sdk.Msg{ackOn(other)}},
		{name: "a timeout over another client", msgs: []sdk.Msg{timeoutOn(other)}},
		{name: "a delivery with an update of another client", msgs: []sdk.Msg{updateOf(other), recvOn(pinned)}},
		{name: "a delivery with a user message", msgs: []sdk.Msg{recvOn(pinned), bankSendMsg()}},
		{name: "a delivery with a raw send", msgs: []sdk.Msg{recvOn(pinned), &channeltypesv2.MsgSendPacket{}}},
		{name: "creating a client", msgs: []sdk.Msg{&clienttypes.MsgCreateClient{}}},
		{name: "governance", msgs: []sdk.Msg{&govtypes.MsgVote{}}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isPinnedClientRelayTx(tc.msgs, pinned, latestAt(latest)))
		})
	}
	require.False(t, isPinnedClientRelayTx([]sdk.Msg{recvOn("")}, "", latestAt(latest)), "no pin, no relay exemption")
}

// TestIsPinnedClientRelayTxReadsTheHeightOnlyForUpdatesOnTheirOwn: the
// client's latest height is read for a transaction made only of updates of
// the pinned client, and for nothing else.
func TestIsPinnedClientRelayTxReadsTheHeightOnlyForUpdatesOnTheirOwn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		msgs  []sdk.Msg
		reads int
	}{
		{name: "a delivery", msgs: []sdk.Msg{updateTo(pinned, latest+1), recvOn(pinned)}},
		{name: "a user message", msgs: []sdk.Msg{bankSendMsg()}},
		{name: "a delivery to another client", msgs: []sdk.Msg{updateTo(pinned, latest+1), recvOn("07-tendermint-1")}},
		{name: "updates on their own", msgs: []sdk.Msg{updateTo(pinned, latest+1), updateTo(pinned, latest+2)}, reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			isPinnedClientRelayTx(tc.msgs, pinned, func() ibcexported.Height {
				reads++
				return clienttypes.NewHeight(0, latest)
			})
			require.Equal(t, tc.reads, reads)
		})
	}
}

// TestFeeExemptTxFeeChecker: the node fee floor is waived for bootstrap
// traffic while no routable provider client is pinned, and for the relayer's
// work on the pinned client once one is, updates that move it forward on
// their own included; everything else pays it.
func TestFeeExemptTxFeeChecker(t *testing.T) {
	minPrices := sdk.NewDecCoins(sdk.NewDecCoinFromDec("uatone", sdkmath.LegacyMustNewDecFromStr("0.01")))
	checkCtx := sdk.Context{}.WithIsCheckTx(true).WithMinGasPrices(minPrices)
	deliverCtx := sdk.Context{}.WithMinGasPrices(minPrices)

	delivery := []sdk.Msg{updateOf(pinned), recvOn(pinned)}
	createClient := []sdk.Msg{&clienttypes.MsgCreateClient{}}
	staleUpdate := []sdk.Msg{updateTo(pinned, latest)}
	newerUpdate := []sdk.Msg{updateTo(pinned, latest+1)}
	pin := []sdk.Msg{&consumertypes.MsgSetProviderClient{}}
	gov := []sdk.Msg{&govtypes.MsgVote{}}
	user := []sdk.Msg{bankSendMsg()}
	ownerIBC := []sdk.Msg{ownerExecCarrying(t, &clienttypes.MsgUpdateClient{})}
	ownerParams := []sdk.Msg{ownerExecCarrying(t, &consumertypes.MsgUpdateParams{})}
	noFee := sdk.NewCoins()
	atFloor := sdk.NewCoins(sdk.NewInt64Coin("uatone", 1000))

	testCases := []struct {
		name      string
		bootstrap bool
		ctx       sdk.Context
		tx        mockFeeTx
		expectErr bool
		expectFee sdk.Coins
	}{
		{name: "bootstrap: a delivery with no fee passes the floor", bootstrap: true, ctx: checkCtx, tx: mockFeeTx{msgs: delivery, fee: noFee, gas: 100000}},
		{name: "bootstrap: creating a client with no fee passes the floor", bootstrap: true, ctx: checkCtx, tx: mockFeeTx{msgs: createClient, fee: noFee, gas: 100000}},
		{name: "bootstrap: the pin with no fee passes the floor", bootstrap: true, ctx: checkCtx, tx: mockFeeTx{msgs: pin, fee: noFee, gas: 100000}},
		{name: "bootstrap: governance with no fee passes the floor", bootstrap: true, ctx: checkCtx, tx: mockFeeTx{msgs: gov, fee: noFee, gas: 100000}},
		{name: "bootstrap: a user tx below the floor is rejected", bootstrap: true, ctx: checkCtx, tx: mockFeeTx{msgs: user, fee: noFee, gas: 100000}, expectErr: true},
		{name: "bootstrap: a raw ICS-20 v2 send below the floor is rejected", bootstrap: true, ctx: checkCtx, tx: mockFeeTx{msgs: []sdk.Msg{&channeltypesv2.MsgSendPacket{}}, fee: noFee, gas: 100000}, expectErr: true},
		{name: "bootstrap: a transfer application message below the floor is rejected", bootstrap: true, ctx: checkCtx, tx: mockFeeTx{msgs: []sdk.Msg{&transfertypes.MsgTransfer{}}, fee: noFee, gas: 100000}, expectErr: true},
		{name: "bootstrap: an owner exec carrying IBC traffic below the floor is rejected", bootstrap: true, ctx: checkCtx, tx: mockFeeTx{msgs: ownerIBC, fee: noFee, gas: 100000}, expectErr: true},
		{name: "bootstrap: the owner updating params below the floor is rejected", bootstrap: true, ctx: checkCtx, tx: mockFeeTx{msgs: ownerParams, fee: noFee, gas: 100000}, expectErr: true},
		{name: "pinned: an owner exec carrying IBC traffic with no fee is rejected", ctx: checkCtx, tx: mockFeeTx{msgs: ownerIBC, fee: noFee, gas: 100000}, expectErr: true},
		{name: "pinned: a delivery on the pinned client with no fee passes the floor", ctx: checkCtx, tx: mockFeeTx{msgs: delivery, fee: noFee, gas: 100000}},
		{name: "pinned: an acknowledgement and a timeout with no fee pass the floor", ctx: checkCtx, tx: mockFeeTx{msgs: []sdk.Msg{ackOn(pinned), timeoutOn(pinned)}, fee: noFee, gas: 100000}},
		{name: "pinned: a delivery to another client with no fee is rejected", ctx: checkCtx, tx: mockFeeTx{msgs: []sdk.Msg{recvOn("07-tendermint-1")}, fee: noFee, gas: 100000}, expectErr: true},
		{name: "pinned: an update of the pinned client to a newer height with no fee passes the floor", ctx: checkCtx, tx: mockFeeTx{msgs: newerUpdate, fee: noFee, gas: 100000}},
		{name: "pinned: an update of the pinned client that does not move it forward with no fee is rejected", ctx: checkCtx, tx: mockFeeTx{msgs: staleUpdate, fee: noFee, gas: 100000}, expectErr: true},
		{name: "pinned: creating a client with no fee is rejected", ctx: checkCtx, tx: mockFeeTx{msgs: createClient, fee: noFee, gas: 100000}, expectErr: true},
		{name: "pinned: governance with no fee is rejected", ctx: checkCtx, tx: mockFeeTx{msgs: gov, fee: noFee, gas: 100000}, expectErr: true},
		{name: "pinned: a user tx meeting the floor passes", ctx: checkCtx, tx: mockFeeTx{msgs: user, fee: atFloor, gas: 100000}, expectFee: atFloor},
		{name: "pinned: an attached fee on an exempt delivery is kept for deduction", ctx: checkCtx, tx: mockFeeTx{msgs: delivery, fee: sdk.NewCoins(sdk.NewInt64Coin("uatone", 500)), gas: 100000}, expectFee: sdk.NewCoins(sdk.NewInt64Coin("uatone", 500))},
		{name: "no floor outside CheckTx, for anyone", ctx: deliverCtx, tx: mockFeeTx{msgs: user, fee: noFee, gas: 100000}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			checker := NewFeeExemptTxFeeChecker(mockConsumerKeeper{
				providerClientFound: !tc.bootstrap,
				routableClient:      !tc.bootstrap,
				latestHeight:        latest,
			})
			fee, _, err := checker(tc.ctx, tc.tx)
			if tc.expectErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.expectFee != nil {
				require.Equal(t, tc.expectFee, fee)
			}
		})
	}
}

// TestTxPriority: the priority is the smallest per-denom gas price, capped at
// math.MaxInt64 for a price beyond int64 instead of panicking, and zero for
// a zero-gas transaction.
func TestTxPriority(t *testing.T) {
	huge, ok := sdkmath.NewIntFromString("100000000000000000000000")
	require.True(t, ok)

	require.Equal(t, int64(0), txPriority(sdk.NewCoins(sdk.NewInt64Coin("uatone", 1000)), 0))
	require.Equal(t, int64(0), txPriority(sdk.NewCoins(), 1000))
	require.Equal(t, int64(10), txPriority(sdk.NewCoins(sdk.NewInt64Coin("uatone", 10000)), 1000))
	require.Equal(t, int64(2), txPriority(sdk.NewCoins(sdk.NewInt64Coin("uatone", 10000), sdk.NewInt64Coin("uphoton", 2000)), 1000))
	require.Equal(t, int64(math.MaxInt64), txPriority(sdk.NewCoins(sdk.NewCoin("uatone", huge)), 1000))
	require.Equal(t, int64(10), txPriority(sdk.NewCoins(sdk.NewCoin("uatone", huge), sdk.NewInt64Coin("uphoton", 10000)), 1000))

	// The checker hands the capped priority back rather than failing.
	checker := NewFeeExemptTxFeeChecker(mockConsumerKeeper{providerClientFound: true, routableClient: true})
	_, priority, err := checker(sdk.Context{}, mockFeeTx{msgs: []sdk.Msg{bankSendMsg()}, fee: sdk.NewCoins(sdk.NewCoin("uatone", huge)), gas: 1000})
	require.NoError(t, err)
	require.Equal(t, int64(math.MaxInt64), priority)
}

// ownerExecCarrying packs msgs into an owner exec, as the owner's
// transactions carry them.
func ownerExecCarrying(t *testing.T, msgs ...sdk.Msg) *consumertypes.MsgOwnerExec {
	t.Helper()
	exec, err := consumertypes.NewMsgOwnerExec(testAccAddress(9).String(), msgs)
	require.NoError(t, err)
	return exec
}
