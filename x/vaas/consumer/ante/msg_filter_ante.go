package ante

import (
	"context"
	"fmt"
	"strings"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	errorsmod "cosmossdk.io/errors"

	sdk "github.com/cosmos/cosmos-sdk/types"

	consumertypes "github.com/allinbits/vaas/x/vaas/consumer/types"
)

type (
	// ConsumerKeeper defines the interface required by the consumer-side
	// admission gate.
	ConsumerKeeper interface {
		GetProviderClientID(ctx context.Context) (string, bool)
		IsConsumerInDebt(ctx context.Context) bool
		IsVSCStale(ctx context.Context) bool
	}

	// MsgFilterDecorator is the consumer-side tx admission gate. It runs in
	// four modes driven by consumer state:
	//
	//   bootstrap  : no provider client pinned yet -> only /ibc.* messages,
	//               /cosmos.gov.* and the pin itself (MsgSetProviderClient)
	//               are accepted, so the chain can stand up its IBC stack
	//               and declare the client.
	//   normal     : provider client established, consumer is paying its fees
	//               and has a fresh validator set -> everything passes.
	//   in debt    : provider client established, consumer has fallen behind on
	//               per-block fees -> restricted mode (see below).
	//   stale VSC  : provider client established, no VSC packet received within
	//               the safe-mode threshold -> restricted mode (see below).
	//
	// Restricted mode: only /ibc.core.* (minus the user-originated
	// MsgSendPacket) and /cosmos.gov.* messages pass, keeping VAAS liveness
	// and governance available so the chain can recover without off-chain
	// coordination, and value in.
	MsgFilterDecorator struct {
		ConsumerKeeper ConsumerKeeper
	}
)

func NewMsgFilterDecorator(k ConsumerKeeper) MsgFilterDecorator {
	return MsgFilterDecorator{
		ConsumerKeeper: k,
	}
}

// ownerExecFlattened returns msgs with every MsgOwnerExec replaced by the
// messages it carries, so the admission and fee rules judge the owner's
// transactions by what they execute (a recovery of the provider client is
// IBC core traffic whoever submits it; a parameter change is not). An owner
// exec whose messages cannot be unpacked is kept as is, and no rule admits
// it; the handler refuses a nested one, which stays an owner exec here for
// the same reason.
func ownerExecFlattened(msgs []sdk.Msg) []sdk.Msg {
	out := make([]sdk.Msg, 0, len(msgs))
	for _, msg := range msgs {
		exec, ok := msg.(*consumertypes.MsgOwnerExec)
		if !ok {
			out = append(out, msg)
			continue
		}
		inner, err := exec.GetMsgs()
		if err != nil || len(inner) == 0 {
			out = append(out, msg)
			continue
		}
		out = append(out, inner...)
	}
	return out
}

// isAllowedBootstrapTx reports whether every message in the tx is allowed
// while no provider client is pinned: IBC messages, the pin message itself,
// and governance. An owner exec counts as the messages it carries
// (ownerExecFlattened).
func isAllowedBootstrapTx(msgs []sdk.Msg) bool {
	for _, msg := range ownerExecFlattened(msgs) {
		msgType := sdk.MsgTypeURL(msg)
		switch {
		case strings.HasPrefix(msgType, "/ibc."):
		case strings.HasPrefix(msgType, "/cosmos.gov."):
		case msgType == sdk.MsgTypeURL(&consumertypes.MsgSetProviderClient{}):
		default:
			return false
		}
	}
	return true
}

func (mfd MsgFilterDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (newCtx sdk.Context, err error) {
	if _, ok := mfd.ConsumerKeeper.GetProviderClientID(ctx); !ok {
		// Pre-pin: the chain has no synced validator set, so only what the
		// bootstrap itself needs may pass. That is /ibc.* (the relayer setting
		// up clients and counterparties; all IBC message types share the
		// canonical /ibc. prefix), the pin message itself
		// (MsgSetProviderClient -- a filter without it would deadlock the
		// bootstrap, unpinned because unpinned), and /cosmos.gov.* so
		// governance, where the embedding app wires it, can pin when the
		// seeded owner cannot or will not.
		if !isAllowedBootstrapTx(tx.GetMsgs()) {
			return ctx, fmt.Errorf("tx contains unsupported message types at height %d", ctx.BlockHeight())
		}
		return next(ctx, tx, simulate)
	}

	// Restricted mode: in debt, or no fresh VSC (validator set may be stale).
	//
	// Only /ibc.core.* messages (minus the raw MsgSendPacket) and
	// /cosmos.gov.* messages pass:
	//
	// /ibc.core.* preserves VAAS liveness and keeps all IBC apps working.
	// The prefix covers both IBC v1 and v2 channel/connection/client
	// messages, since the consumer chain may have v1 apps (ICS-20 v1) wired
	// in addition to VAAS itself (which uses v2). The one /ibc.core.*
	// message a user originates, /ibc.core.channel.v2.MsgSendPacket (a raw
	// ICS-20 v2 transfer), is carved out like ICS-20 v1's MsgTransfer:
	// restricted mode is for recovery, and value does not leave a chain
	// whose validator set may be stale or whose fees are unpaid. Relayers
	// sign their messages directly with their own keys; authz wrapping is
	// not part of any realistic relayer flow and is therefore treated as
	// non-ibc.core and rejected here.
	//
	// /cosmos.gov.* keeps governance alive so the community can vote on
	// recovery (e.g. emergency funding, param changes) without requiring
	// off-chain coordination. That presumes the embedding app wires a
	// governance module; the reference consumer app wires none, so there
	// the allowance is inert.
	if mfd.ConsumerKeeper.IsConsumerInDebt(ctx) || mfd.ConsumerKeeper.IsVSCStale(ctx) {
		if isAllowedRestrictedTx(tx.GetMsgs()) {
			return next(ctx, tx, simulate)
		}
		return ctx, errorsmod.Wrap(
			consumertypes.ErrConsumerInDebt,
			"consumer is in debt or has a stale validator set; only ibc.core messages other than a raw send packet and cosmos.gov messages are temporarily allowed",
		)
	}
	return next(ctx, tx, simulate)
}

// isAllowedRestrictedTx reports whether every message in the tx may pass
// restricted mode: IBC core messages minus the user-originated raw send, and
// governance. An owner exec counts as the messages it carries
// (ownerExecFlattened).
func isAllowedRestrictedTx(msgs []sdk.Msg) bool {
	sendPacketURL := sdk.MsgTypeURL(&channeltypesv2.MsgSendPacket{})
	for _, msg := range ownerExecFlattened(msgs) {
		url := sdk.MsgTypeURL(msg)
		switch {
		case url == sendPacketURL:
			return false
		case strings.HasPrefix(url, "/ibc.core."), strings.HasPrefix(url, "/cosmos.gov."):
		default:
			return false
		}
	}
	return true
}
