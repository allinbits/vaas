package ante

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	protov2 "google.golang.org/protobuf/proto"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	clientv2types "github.com/cosmos/ibc-go/v10/modules/core/02-client/v2/types"
	connectiontypes "github.com/cosmos/ibc-go/v10/modules/core/03-connection/types"
	channeltypes "github.com/cosmos/ibc-go/v10/modules/core/04-channel/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	errorsmod "cosmossdk.io/errors"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"

	consumertypes "github.com/allinbits/vaas/x/vaas/consumer/types"
)

type mockConsumerKeeper struct {
	providerClientFound bool
	inDebt              bool
	vscStale            bool
	routableClient      bool
	photonFees          bool
	latestHeight        uint64
}

func (m mockConsumerKeeper) GetProviderClientID(context.Context) (string, bool) {
	return "07-tendermint-0", m.providerClientFound
}

func (m mockConsumerKeeper) PhotonFeesEnabled(context.Context) bool {
	return m.photonFees
}

func (m mockConsumerKeeper) IsConsumerInDebt(context.Context) bool {
	return m.inDebt
}

func (m mockConsumerKeeper) IsVSCStale(context.Context) bool {
	return m.vscStale
}

func (m mockConsumerKeeper) HasRoutableProviderClient(context.Context) bool {
	return m.providerClientFound && m.routableClient
}

func (m mockConsumerKeeper) ProviderClientLatestHeight(context.Context) clienttypes.Height {
	return clienttypes.NewHeight(0, m.latestHeight)
}

type mockTx struct {
	msgs []sdk.Msg
}

func (m mockTx) GetMsgs() []sdk.Msg {
	return m.msgs
}

func (m mockTx) GetMsgsV2() ([]protov2.Message, error) {
	return nil, nil
}

func runDecorator(t *testing.T, k mockConsumerKeeper, msgs []sdk.Msg) (bool, error) {
	t.Helper()
	decorator := NewMsgFilterDecorator(k)
	nextCalled := false
	_, err := decorator.AnteHandle(sdk.Context{}, mockTx{msgs: msgs}, false, func(ctx sdk.Context, tx sdk.Tx, simulate bool) (sdk.Context, error) {
		nextCalled = true
		return ctx, nil
	})
	return nextCalled, err
}

func bankSendMsg() sdk.Msg {
	return &banktypes.MsgSend{
		FromAddress: testAccAddress(1).String(),
		ToAddress:   testAccAddress(2).String(),
		Amount:      sdk.NewCoins(sdk.NewInt64Coin("uatone", 10)),
	}
}

// Bootstrap: /ibc.* messages are accepted so the IBC stack can be set up.
func TestMsgFilterDecoratorBootstrapAllowsIBCMsgs(t *testing.T) {
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: false},
		[]sdk.Msg{&channeltypes.MsgRecvPacket{}},
	)
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// Bootstrap: any non-/ibc.* message is rejected.
func TestMsgFilterDecoratorBootstrapRejectsNonIBCMsgs(t *testing.T) {
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: false},
		[]sdk.Msg{bankSendMsg()},
	)
	require.Error(t, err)
	require.False(t, nextCalled)
}

// Provider client established, not in debt: everything passes.
func TestMsgFilterDecoratorAllowsNonIBCTxWhenNotInDebt(t *testing.T) {
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: false},
		[]sdk.Msg{bankSendMsg()},
	)
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// Provider client established, in debt: non-IBC, non-gov msgs are rejected with ErrConsumerInDebt.
func TestMsgFilterDecoratorBlocksNonIBCTxWhenInDebt(t *testing.T) {
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: true},
		[]sdk.Msg{bankSendMsg()},
	)
	require.Error(t, err)
	require.True(t, errorsmod.IsOf(err, consumertypes.ErrConsumerInDebt))
	require.False(t, nextCalled)
}

// Provider client established, in debt: /ibc.core.* msgs pass to keep VAAS liveness.
func TestMsgFilterDecoratorAllowsIBCCoreTxWhenInDebt(t *testing.T) {
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: true},
		[]sdk.Msg{&channeltypes.MsgRecvPacket{}},
	)
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// Provider client established, in debt: a tx mixing /ibc.core.* with anything else is rejected.
func TestMsgFilterDecoratorBlocksMixedIBCCoreAndNonIBCMessagesWhenInDebt(t *testing.T) {
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: true},
		[]sdk.Msg{&channeltypes.MsgRecvPacket{}, bankSendMsg()},
	)
	require.Error(t, err)
	require.True(t, errorsmod.IsOf(err, consumertypes.ErrConsumerInDebt))
	require.False(t, nextCalled)
}

// A wired governance module's own traffic, a vote here, passes during debt.
func TestMsgFilterDecoratorAllowsGovTxWhenInDebt(t *testing.T) {
	msg := &govtypes.MsgVote{
		ProposalId: 1,
		Voter:      testAccAddress(1).String(),
		Option:     govtypes.OptionYes,
	}
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: true},
		[]sdk.Msg{msg},
	)
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// In restricted mode a gov v1 proposal is judged by the messages it carries,
// with the same rules and the same owner-exec flattening as a direct
// transaction; a legacy content proposal is refused outright, since its
// content cannot be judged. Votes and deposits stay admitted.
func TestMsgFilterDecoratorJudgesProposalsByTheirMessagesWhenInDebt(t *testing.T) {
	gov := testAccAddress(7).String()
	proposal := func(msgs ...sdk.Msg) sdk.Msg {
		t.Helper()
		p, err := govtypes.NewMsgSubmitProposal(msgs, sdk.NewCoins(), testAccAddress(1).String(), "", "title", "summary")
		require.NoError(t, err)
		return p
	}
	legacyContent, err := govv1beta1.NewMsgSubmitProposal(govv1beta1.NewTextProposal("title", "description"), sdk.NewCoins(), testAccAddress(1))
	require.NoError(t, err)

	testCases := []struct {
		name  string
		msg   sdk.Msg
		admit bool
	}{
		{name: "a proposal recovering a client", msg: proposal(&clienttypes.MsgRecoverClient{Signer: gov}), admit: true},
		{name: "a proposal carrying an owner exec that recovers a client", msg: proposal(ownerExecCarrying(t, &clienttypes.MsgRecoverClient{}))},
		{name: "a proposal with no messages", msg: proposal(), admit: true},
		{name: "a proposal updating the consumer params", msg: proposal(&consumertypes.MsgUpdateParams{Authority: gov})},
		{name: "a proposal carrying an owner exec that updates params", msg: proposal(ownerExecCarrying(t, &consumertypes.MsgUpdateParams{}))},
		{name: "a proposal carrying a raw send packet", msg: proposal(&channeltypesv2.MsgSendPacket{})},
		{name: "a proposal carrying a recovery and a bank send", msg: proposal(&clienttypes.MsgRecoverClient{Signer: gov}, bankSendMsg())},
		{name: "a proposal carrying a proposal that updates params", msg: proposal(proposal(&consumertypes.MsgUpdateParams{Authority: gov}))},
		{name: "a proposal executing legacy content", msg: proposal(govtypes.NewMsgExecLegacyContent(nil, gov))},
		{name: "a legacy content proposal", msg: legacyContent},
		{name: "a deposit", msg: &govtypes.MsgDeposit{ProposalId: 1, Depositor: testAccAddress(1).String()}, admit: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nextCalled, err := runDecorator(t, mockConsumerKeeper{providerClientFound: true, inDebt: true}, []sdk.Msg{tc.msg})
			if tc.admit {
				require.NoError(t, err)
				require.True(t, nextCalled)
				return
			}
			require.True(t, errorsmod.IsOf(err, consumertypes.ErrConsumerInDebt))
			require.False(t, nextCalled)
		})
	}
}

// Restricted mode admits IBC core relayer and client-recovery traffic, the
// reset of a client's allowed-relayers list included, by an explicit list,
// not by the /ibc.core. prefix: ibc-go's software upgrade and parameter
// updates, a v1 channel close initiated here and the raw v2 send are refused,
// bare, inside an owner exec and inside a gov proposal.
func TestMsgFilterDecoratorAdmitsOnlyIBCRelayerAndRecoveryTrafficWhenInDebt(t *testing.T) {
	authority := consumertypes.OwnerExecAuthority().String()
	proposal := func(msgs ...sdk.Msg) sdk.Msg {
		t.Helper()
		p, err := govtypes.NewMsgSubmitProposal(msgs, sdk.NewCoins(), testAccAddress(1).String(), "", "title", "summary")
		require.NoError(t, err)
		return p
	}

	admitted := []sdk.Msg{
		&clienttypes.MsgCreateClient{},
		&clienttypes.MsgUpdateClient{},
		&clienttypes.MsgUpgradeClient{},
		&clienttypes.MsgRecoverClient{Signer: authority},
		&connectiontypes.MsgConnectionOpenInit{},
		&connectiontypes.MsgConnectionOpenTry{},
		&connectiontypes.MsgConnectionOpenAck{},
		&connectiontypes.MsgConnectionOpenConfirm{},
		&channeltypes.MsgChannelOpenInit{},
		&channeltypes.MsgChannelOpenTry{},
		&channeltypes.MsgChannelOpenAck{},
		&channeltypes.MsgChannelOpenConfirm{},
		&channeltypes.MsgChannelCloseConfirm{},
		&channeltypes.MsgRecvPacket{},
		&channeltypes.MsgAcknowledgement{},
		&channeltypes.MsgTimeout{},
		&channeltypes.MsgTimeoutOnClose{},
		&clientv2types.MsgRegisterCounterparty{},
		&clientv2types.MsgUpdateClientConfig{Signer: authority},
		&channeltypesv2.MsgRecvPacket{},
		&channeltypesv2.MsgAcknowledgement{},
		&channeltypesv2.MsgTimeout{},
	}
	inDebt := mockConsumerKeeper{providerClientFound: true, inDebt: true}
	for _, msg := range admitted {
		nextCalled, err := runDecorator(t, inDebt, []sdk.Msg{msg})
		require.NoError(t, err, sdk.MsgTypeURL(msg))
		require.True(t, nextCalled)
	}

	refused := []sdk.Msg{
		&clienttypes.MsgIBCSoftwareUpgrade{Signer: authority},
		&clienttypes.MsgUpdateParams{Signer: authority},
		&connectiontypes.MsgUpdateParams{Signer: authority},
		&channeltypes.MsgChannelCloseInit{},
		&channeltypesv2.MsgSendPacket{},
		&govtypes.MsgUpdateParams{Authority: authority},
	}
	for _, msg := range refused {
		for name, wrapped := range map[string]sdk.Msg{
			"bare":                 msg,
			"inside an owner exec": ownerExecCarrying(t, msg),
			"inside a proposal":    proposal(msg),
		} {
			nextCalled, err := runDecorator(t, inDebt, []sdk.Msg{wrapped})
			require.True(t, errorsmod.IsOf(err, consumertypes.ErrConsumerInDebt), "%s %s", sdk.MsgTypeURL(msg), name)
			require.False(t, nextCalled)
		}
	}
}

// A relayer that created the pinned client can lock it to itself and stop
// relaying, which puts the consumer in restricted mode; the owner can then
// still reset the pinned client's allowed relayers, and nothing else: not
// another client's, and not next to any other message.
func TestMsgFilterDecoratorAdmitsTheOwnersPinnedClientConfigResetWhenRestricted(t *testing.T) {
	authority := consumertypes.OwnerExecAuthority().String()
	const pinned = "07-tendermint-0" // mockConsumerKeeper's pinned client
	reset := func(clientID string) sdk.Msg {
		return &clientv2types.MsgUpdateClientConfig{ClientId: clientID, Signer: authority}
	}

	for _, k := range []mockConsumerKeeper{
		{providerClientFound: true, inDebt: true},
		{providerClientFound: true, vscStale: true},
	} {
		nextCalled, err := runDecorator(t, k, []sdk.Msg{ownerExecCarrying(t, reset(pinned))})
		require.NoError(t, err)
		require.True(t, nextCalled)

		nextCalled, err = runDecorator(t, k, []sdk.Msg{ownerExecCarrying(t, reset(pinned), reset(pinned))})
		require.NoError(t, err)
		require.True(t, nextCalled)

		for name, exec := range map[string]sdk.Msg{
			"another client":          ownerExecCarrying(t, reset("07-tendermint-7")),
			"next to a client update": ownerExecCarrying(t, reset(pinned), &clienttypes.MsgUpdateClient{ClientId: pinned}),
			"next to a params update": ownerExecCarrying(t, reset(pinned), &consumertypes.MsgUpdateParams{}),
		} {
			nextCalled, err := runDecorator(t, k, []sdk.Msg{exec})
			require.True(t, errorsmod.IsOf(err, consumertypes.ErrConsumerInDebt), name)
			require.False(t, nextCalled)
		}
	}

	// Before the pin there is no pinned client to reset.
	nextCalled, err := runDecorator(t, mockConsumerKeeper{providerClientFound: false}, []sdk.Msg{ownerExecCarrying(t, reset(pinned))})
	require.Error(t, err)
	require.False(t, nextCalled)
}

// Authz-wrapped IBC core txs are treated as non-IBC and rejected while the
// consumer is in debt. Real relayers sign /ibc.core.* messages directly with
// their own keys, so this path is not needed for VAAS liveness.
func TestMsgFilterDecoratorRejectsAuthzWrappedIBCCoreTxWhenInDebt(t *testing.T) {
	msgExec := authz.NewMsgExec(testAccAddress(3), []sdk.Msg{&channeltypes.MsgRecvPacket{}})
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: true},
		[]sdk.Msg{&msgExec},
	)
	require.Error(t, err)
	require.True(t, errorsmod.IsOf(err, consumertypes.ErrConsumerInDebt))
	require.False(t, nextCalled)
}

// Safe mode (stale VSC): non-IBC, non-gov msgs are rejected with ErrConsumerInDebt.
func TestSafeModeRejectsAppMsgWhenStale(t *testing.T) {
	// provider client established, not in debt, but VSC stale
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: false, vscStale: true},
		[]sdk.Msg{bankSendMsg()},
	)
	require.Error(t, err)
	require.True(t, errorsmod.IsOf(err, consumertypes.ErrConsumerInDebt))
	require.False(t, nextCalled)

	// /ibc.core.* message must pass (recovery path stays open)
	nextCalled, err = runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: false, vscStale: true},
		[]sdk.Msg{&channeltypes.MsgRecvPacket{}},
	)
	require.NoError(t, err)
	require.True(t, nextCalled)
}

func testAccAddress(seed byte) sdk.AccAddress {
	return sdk.AccAddress(bytes.Repeat([]byte{seed}, 20))
}

// TestSafeModeAllowsGovWhenStale verifies that when the consumer has an
// established provider client, is not in debt, but has a stale validator set,
// governance messages still pass (restricted mode allows /cosmos.gov.*).
func TestSafeModeAllowsGovWhenStale(t *testing.T) {
	msg := &govtypes.MsgVote{
		ProposalId: 1,
		Voter:      testAccAddress(1).String(),
		Option:     govtypes.OptionYes,
	}
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: false, vscStale: true},
		[]sdk.Msg{msg},
	)
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// TestRestrictedWhenBothDebtAndStale verifies that when the consumer is both
// in debt and has a stale validator set, app messages (e.g. bank) are rejected.
// The combined condition still routes to restricted mode.
func TestRestrictedWhenBothDebtAndStale(t *testing.T) {
	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: true, vscStale: true},
		[]sdk.Msg{bankSendMsg()},
	)
	require.Error(t, err)
	require.True(t, errorsmod.IsOf(err, consumertypes.ErrConsumerInDebt))
	require.False(t, nextCalled)
}

// Pre-pin, the message that establishes the pin must itself pass the filter:
// a new chain starts with no provider client (genesis creates none) and stays
// that way until the owner submits MsgSetProviderClient -- a filter admitting
// only /ibc.* would deadlock the bootstrap, unpinned because unpinned.
func TestMsgFilterDecoratorPrePinAllowsSetProviderClient(t *testing.T) {
	k := mockConsumerKeeper{providerClientFound: false}
	nextCalled, err := runDecorator(t, k, []sdk.Msg{&consumertypes.MsgSetProviderClient{
		Signer:   testAccAddress(1).String(),
		ClientId: "07-tendermint-0",
	}})
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// Pre-pin, governance must also work: the pin is otherwise gated on one owner
// account, and a lost or hostile owner would leave governance unable to act.
func TestMsgFilterDecoratorPrePinAllowsGov(t *testing.T) {
	k := mockConsumerKeeper{providerClientFound: false}
	nextCalled, err := runDecorator(t, k, []sdk.Msg{&govtypes.MsgVote{}})
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// An owner exec carries the chain's authority, never infrastructure traffic:
// it is refused before the pin and in restricted mode whatever it carries,
// IBC messages included, and passes only in normal mode. The one exception,
// a reset of the pinned client's allowed relayers, is tested below.
func TestMsgFilterDecoratorAdmitsOwnerExecOnlyInNormalMode(t *testing.T) {
	ibcUpdate := ownerExecCarrying(t, &clienttypes.MsgUpdateClient{})
	params := ownerExecCarrying(t, &consumertypes.MsgUpdateParams{})

	for _, k := range []mockConsumerKeeper{
		{providerClientFound: false},
		{providerClientFound: true, inDebt: true},
		{providerClientFound: true, vscStale: true},
	} {
		for _, exec := range []sdk.Msg{ibcUpdate, params} {
			nextCalled, err := runDecorator(t, k, []sdk.Msg{exec})
			require.Error(t, err)
			require.False(t, nextCalled)
		}
	}

	nextCalled, err := runDecorator(t, mockConsumerKeeper{providerClientFound: true}, []sdk.Msg{params})
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// The disabled modules stay disabled inside an owner exec.
func TestDisabledModulesDecoratorLooksIntoOwnerExec(t *testing.T) {
	decorator := NewDisabledModulesDecorator("/cosmos.slashing")
	nextCalled := false
	next := func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) {
		nextCalled = true
		return ctx, nil
	}

	_, err := decorator.AnteHandle(sdk.Context{}, mockTx{msgs: []sdk.Msg{ownerExecCarrying(t, &slashingtypes.MsgUpdateParams{})}}, false, next)
	require.Error(t, err)
	require.False(t, nextCalled)

	_, err = decorator.AnteHandle(sdk.Context{}, mockTx{msgs: []sdk.Msg{ownerExecCarrying(t, &consumertypes.MsgUpdateParams{})}}, false, next)
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// The disabled modules stay disabled whichever way the owner's exec and
// authz's exec wrap each other, at any depth.
func TestDisabledModulesDecoratorLooksThroughAuthzAndOwnerExecs(t *testing.T) {
	decorator := NewDisabledModulesDecorator("/cosmos.slashing")
	next := func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { return ctx, nil }
	authzExec := func(msgs ...sdk.Msg) sdk.Msg {
		exec := authz.NewMsgExec(testAccAddress(8), msgs)
		return &exec
	}
	disabled := &slashingtypes.MsgUpdateParams{}

	for name, msg := range map[string]sdk.Msg{
		"an authz exec of an owner exec":             authzExec(ownerExecCarrying(t, disabled)),
		"an owner exec of an authz exec":             ownerExecCarrying(t, authzExec(disabled)),
		"an authz exec of an owner exec of an authz": authzExec(ownerExecCarrying(t, authzExec(disabled))),
	} {
		_, err := decorator.AnteHandle(sdk.Context{}, mockTx{msgs: []sdk.Msg{msg}}, false, next)
		require.Error(t, err, name)
	}

	_, err := decorator.AnteHandle(sdk.Context{}, mockTx{msgs: []sdk.Msg{authzExec(ownerExecCarrying(t, &consumertypes.MsgUpdateParams{}))}}, false, next)
	require.NoError(t, err)
}

// Pre-pin, everything else stays rejected: the chain has no synced validator
// set yet, so value-bearing transactions must not execute.
func TestMsgFilterDecoratorPrePinStillRejectsOtherMsgs(t *testing.T) {
	k := mockConsumerKeeper{providerClientFound: false}
	nextCalled, err := runDecorator(t, k, []sdk.Msg{bankSendMsg()})
	require.Error(t, err)
	require.False(t, nextCalled)
}

// Provider client established, in debt: a raw ICS-20 v2 send (the one
// /ibc.core.* message a user originates) is rejected like MsgTransfer is, so
// value stays in while the chain recovers; a relayer delivery still passes.
func TestMsgFilterDecoratorBlocksRawSendPacketWhenInDebt(t *testing.T) {
	_, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: true},
		[]sdk.Msg{&channeltypesv2.MsgSendPacket{}},
	)
	require.ErrorIs(t, err, consumertypes.ErrConsumerInDebt)

	nextCalled, err := runDecorator(t,
		mockConsumerKeeper{providerClientFound: true, inDebt: true},
		[]sdk.Msg{&channeltypesv2.MsgRecvPacket{}},
	)
	require.NoError(t, err)
	require.True(t, nextCalled)
}

// Provider client established, in debt: a bank send is refused whatever it
// moves, the photon voucher included. The relayer needs no voucher to
// deliver (see isPinnedClientRelayTx), so restricted mode has no refill to
// let through.
func TestMsgFilterDecoratorRefusesVoucherSendsWhenInDebt(t *testing.T) {
	voucher := ExpectedPhotonDenom("07-tendermint-0")
	keeper := mockConsumerKeeper{providerClientFound: true, inDebt: true}

	_, err := runDecorator(t, keeper, []sdk.Msg{&banktypes.MsgSend{Amount: sdk.NewCoins(sdk.NewInt64Coin(voucher, 100))}})
	require.ErrorIs(t, err, consumertypes.ErrConsumerInDebt)
}
