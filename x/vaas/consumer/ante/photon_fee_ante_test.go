package ante

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	protov2 "google.golang.org/protobuf/proto"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"

	errorsmod "cosmossdk.io/errors"

	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	consumertypes "github.com/allinbits/vaas/x/vaas/consumer/types"
)

// mockFeeTx is a minimal sdk.FeeTx for testing the photon fee decorator and
// the fee checker.
type mockFeeTx struct {
	fee  sdk.Coins
	msgs []sdk.Msg
	gas  uint64
}

func (m mockFeeTx) GetMsgs() []sdk.Msg                    { return m.msgs }
func (m mockFeeTx) GetMsgsV2() ([]protov2.Message, error) { return nil, nil }
func (m mockFeeTx) GetGas() uint64                        { return m.gas }
func (m mockFeeTx) GetFee() sdk.Coins                     { return m.fee }
func (m mockFeeTx) FeePayer() []byte                      { return nil }
func (m mockFeeTx) FeeGranter() []byte                    { return nil }

func runPhotonDecorator(t *testing.T, k mockConsumerKeeper, tx sdk.Tx, simulate bool) (bool, error) {
	t.Helper()
	decorator := NewPhotonFeeDecorator(k)
	nextCalled := false
	_, err := decorator.AnteHandle(sdk.Context{}, tx, simulate, func(ctx sdk.Context, tx sdk.Tx, simulate bool) (sdk.Context, error) {
		nextCalled = true
		return ctx, nil
	})
	return nextCalled, err
}

// TestPhotonFeeDecorator covers the param gate and both decorator phases. With
// photon_fees_enabled false the decorator is a full no-op whatever the fee and
// whatever the pin. With it true, bootstrap (no pin at all, or a pin without a
// registered counterparty -- the genesis client) is still a full no-op: no
// photon voucher can exist yet, and rejecting the fee-less relayer traffic of
// that phase would prevent the first VSC from ever arriving. Enforcing
// (routable pin) accepts exactly non-empty, voucher-denominated fees.
func TestPhotonFeeDecorator(t *testing.T) {
	photon := ExpectedPhotonDenom("07-tendermint-0")
	testCases := []struct {
		name           string
		photonFees     bool
		providerClient bool
		routableClient bool
		simulate       bool
		tx             sdk.Tx
		expectErr      bool
	}{
		{
			name:           "param off: non-photon fee passes over a routable pin",
			photonFees:     false,
			providerClient: true,
			routableClient: true,
			tx:             mockFeeTx{fee: sdk.NewCoins(sdk.NewInt64Coin("uatone", 100))},
		},
		{
			name:           "param off: empty fee passes over a routable pin",
			photonFees:     false,
			providerClient: true,
			routableClient: true,
			tx:             mockFeeTx{fee: sdk.NewCoins()},
		},
		{
			name:           "param off: non-photon fee passes during bootstrap",
			photonFees:     false,
			providerClient: false,
			tx:             mockFeeTx{fee: sdk.NewCoins(sdk.NewInt64Coin("uatone", 100))},
		},
		{
			name:           "no provider client pinned is a no-op, even for a non-photon fee",
			photonFees:     true,
			providerClient: false,
			tx:             mockFeeTx{fee: sdk.NewCoins(sdk.NewInt64Coin("uatone", 100))},
		},
		{
			name:           "no provider client pinned is a no-op for an empty fee",
			photonFees:     true,
			providerClient: false,
			tx:             mockFeeTx{fee: sdk.NewCoins()},
		},
		{
			name:           "unroutable pin (genesis client) is a no-op, even for a non-photon fee",
			photonFees:     true,
			providerClient: true,
			routableClient: false,
			tx:             mockFeeTx{fee: sdk.NewCoins(sdk.NewInt64Coin("uatone", 100))},
		},
		{
			name:           "unroutable pin (genesis client) is a no-op for an empty fee",
			photonFees:     true,
			providerClient: true,
			routableClient: false,
			tx:             mockFeeTx{fee: sdk.NewCoins()},
		},
		{
			name:           "enforcing: fee in the photon voucher denom passes",
			photonFees:     true,
			providerClient: true,
			routableClient: true,
			tx:             mockFeeTx{fee: sdk.NewCoins(sdk.NewInt64Coin(photon, 100))},
		},
		{
			name:           "enforcing: fee in any other denom is rejected",
			photonFees:     true,
			providerClient: true,
			routableClient: true,
			tx:             mockFeeTx{fee: sdk.NewCoins(sdk.NewInt64Coin("uatone", 100))},
			expectErr:      true,
		},
		{
			name:           "enforcing: multi-coin fee containing a non-photon denom is rejected",
			photonFees:     true,
			providerClient: true,
			routableClient: true,
			tx:             mockFeeTx{fee: sdk.NewCoins(sdk.NewInt64Coin(photon, 100), sdk.NewInt64Coin("uatone", 5))},
			expectErr:      true,
		},
		{
			name:           "enforcing: empty fee is rejected (paying nothing is not paying in photon)",
			photonFees:     true,
			providerClient: true,
			routableClient: true,
			tx:             mockFeeTx{fee: sdk.NewCoins()},
			expectErr:      true,
		},
		{
			name:           "enforcing: empty fee passes in simulation (gas estimation precedes fee computation)",
			photonFees:     true,
			providerClient: true,
			routableClient: true,
			simulate:       true,
			tx:             mockFeeTx{fee: sdk.NewCoins()},
		},
		{
			name:           "enforcing: wrong denom is rejected even in simulation",
			photonFees:     true,
			providerClient: true,
			routableClient: true,
			simulate:       true,
			tx:             mockFeeTx{fee: sdk.NewCoins(sdk.NewInt64Coin("uatone", 100))},
			expectErr:      true,
		},
		{
			name:           "enforcing: non-FeeTx passes (nothing to check)",
			photonFees:     true,
			providerClient: true,
			routableClient: true,
			tx:             mockTx{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			k := mockConsumerKeeper{
				providerClientFound: tc.providerClient,
				routableClient:      tc.routableClient,
				photonFees:          tc.photonFees,
			}
			nextCalled, err := runPhotonDecorator(t, k, tc.tx, tc.simulate)
			if tc.expectErr {
				require.Error(t, err)
				require.True(t, errorsmod.IsOf(err, consumertypes.ErrInvalidFeeDenom))
				require.False(t, nextCalled)
				return
			}
			require.NoError(t, err)
			require.True(t, nextCalled)
		})
	}
}

// TestPhotonFeeDecoratorExemptsOnlyRelayingOnThePinnedClient: with a
// routable pin, the relayer's work on the pinned client passes whatever it
// pays, so packets always arrive, the transfers that bring the voucher
// included, and the client stays fresh between them; every other
// transaction, other IBC core traffic and governance included, pays in the
// voucher. During bootstrap nothing is priced.
func TestPhotonFeeDecoratorExemptsOnlyRelayingOnThePinnedClient(t *testing.T) {
	photon := ExpectedPhotonDenom(pinned)
	uatone := sdk.NewCoins(sdk.NewInt64Coin("uatone", 100))
	inPhoton := sdk.NewCoins(sdk.NewInt64Coin(photon, 100))
	testCases := []struct {
		name      string
		bootstrap bool
		msgs      []sdk.Msg
		fee       sdk.Coins
		expectErr bool
	}{
		{name: "enforcing: a delivery on the pinned client with an empty fee passes", msgs: []sdk.Msg{updateOf(pinned), recvOn(pinned)}, fee: sdk.NewCoins()},
		{name: "enforcing: a delivery on the pinned client with a non-photon fee passes", msgs: []sdk.Msg{recvOn(pinned)}, fee: uatone},
		{name: "enforcing: an acknowledgement on the pinned client with an empty fee passes", msgs: []sdk.Msg{ackOn(pinned)}, fee: sdk.NewCoins()},
		{name: "enforcing: a delivery to another client with an empty fee is rejected", msgs: []sdk.Msg{recvOn("07-tendermint-1")}, fee: sdk.NewCoins(), expectErr: true},
		{name: "enforcing: an update of the pinned client to a newer height with an empty fee passes", msgs: []sdk.Msg{updateTo(pinned, latest+1)}, fee: sdk.NewCoins()},
		{name: "enforcing: an update of the pinned client that does not move it forward with an empty fee is rejected", msgs: []sdk.Msg{updateTo(pinned, latest)}, fee: sdk.NewCoins(), expectErr: true},
		{name: "enforcing: a newer update of another client with an empty fee is rejected", msgs: []sdk.Msg{updateTo("07-tendermint-1", latest+1)}, fee: sdk.NewCoins(), expectErr: true},
		{name: "enforcing: a delivery bundled with a user message pays", msgs: []sdk.Msg{recvOn(pinned), bankSendMsg()}, fee: uatone, expectErr: true},
		{name: "enforcing: creating a client with a non-photon fee is rejected", msgs: []sdk.Msg{&clienttypes.MsgCreateClient{}}, fee: uatone, expectErr: true},
		{name: "enforcing: governance with a non-photon fee is rejected", msgs: []sdk.Msg{&govtypes.MsgVote{}}, fee: uatone, expectErr: true},
		{name: "enforcing: creating a client paying photon passes", msgs: []sdk.Msg{&clienttypes.MsgCreateClient{}}, fee: inPhoton},
		{name: "bootstrap: a delivery with an empty fee passes", bootstrap: true, msgs: []sdk.Msg{recvOn(pinned)}, fee: sdk.NewCoins()},
		{name: "bootstrap: creating a client with a non-photon fee passes", bootstrap: true, msgs: []sdk.Msg{&clienttypes.MsgCreateClient{}}, fee: uatone},
		{name: "bootstrap: the owner recovering a client with an empty fee passes", bootstrap: true, msgs: []sdk.Msg{ownerExecCarrying(t, &clienttypes.MsgRecoverClient{})}, fee: sdk.NewCoins()},
		{name: "enforcing: the owner recovering a client with an empty fee is rejected", msgs: []sdk.Msg{ownerExecCarrying(t, &clienttypes.MsgRecoverClient{})}, fee: sdk.NewCoins(), expectErr: true},
		{name: "enforcing: an owner exec carrying a delivery is not relaying and pays", msgs: []sdk.Msg{ownerExecCarrying(t, recvOn(pinned))}, fee: sdk.NewCoins(), expectErr: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			keeper := mockConsumerKeeper{providerClientFound: true, routableClient: !tc.bootstrap, photonFees: true, latestHeight: latest}
			nextCalled, err := runPhotonDecorator(t, keeper, mockFeeTx{msgs: tc.msgs, fee: tc.fee, gas: 100000}, false)
			if tc.expectErr {
				require.ErrorIs(t, err, consumertypes.ErrInvalidFeeDenom)
				require.False(t, nextCalled)
				return
			}
			require.NoError(t, err)
			require.True(t, nextCalled)
		})
	}
}

// Wire-format pinning: ExpectedPhotonDenom must equal the ICS-20 denom
// ibc/UPPERHEX(SHA256("transfer/<clientID>/uphoton")), computed here from a raw
// literal independent of the transfertypes helper.
func TestExpectedPhotonDenomMatchesICS20Format(t *testing.T) {
	const clientID = "07-tendermint-0"
	sum := sha256.Sum256([]byte("transfer/" + clientID + "/uphoton"))
	want := "ibc/" + strings.ToUpper(hex.EncodeToString(sum[:]))
	require.Equal(t, want, ExpectedPhotonDenom(clientID))
}
