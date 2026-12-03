package ante

import (
	"context"
	"math"
	"strings"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	errorsmod "cosmossdk.io/errors"
	sdkmath "cosmossdk.io/math"

	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authante "github.com/cosmos/cosmos-sdk/x/auth/ante"

	consumertypes "github.com/allinbits/vaas/x/vaas/consumer/types"
)

// FeeExemptionKeeper is what the fee gates read to decide whether a
// transaction is exempt (see feeExemptTx): whether a routable provider client
// is pinned, and which client that is.
type FeeExemptionKeeper interface {
	GetProviderClientID(ctx context.Context) (string, bool)
	HasRoutableProviderClient(ctx context.Context) bool
}

// feeExemptTx reports whether the fee gates, the photon policy and the node
// fee floor alike, let the transaction through whatever it pays. Two kinds of
// transaction are exempt, one per phase:
//
//   - while no routable provider client is pinned, bootstrap infrastructure
//     traffic (isBootstrapInfrastructureTx): a chain that starts with no
//     token at all can have its clients created, its counterparties
//     registered, its first vouchers delivered and its provider client
//     pinned, at mempools that already run a floor;
//   - once one is pinned, the relayer's work on that client
//     (isPinnedClientRelayTx): deliveries, acknowledgements and timeouts,
//     with the updates of that client that carry them. The relayer never
//     needs to hold the fee token, so packets, the photon transfers that
//     bring the fee token included, always arrive.
//
// Everything else pays: after the pin, creating a client, updating any client
// on its own, registering a counterparty and governance included. A standing
// exemption for every IBC core message let anyone grow the chain's state for
// free, at a cost no node setting could put back. A delivery is no such
// lever: it carries a proof of a packet the provider committed, and the
// redundant-relay decorator refuses a transaction that only repeats
// deliveries already made.
func feeExemptTx(ctx context.Context, k FeeExemptionKeeper, msgs []sdk.Msg) bool {
	if !k.HasRoutableProviderClient(ctx) {
		return isBootstrapInfrastructureTx(msgs)
	}
	clientID, ok := k.GetProviderClientID(ctx)
	return ok && isPinnedClientRelayTx(msgs, clientID)
}

// NewFeeExemptTxFeeChecker returns the consumer's TxFeeChecker for
// ante.NewDeductFeeDecorator. It mirrors atomone-sdk's default checker (the
// node's minimum-gas-prices floor enforced at CheckTx, priority derived from
// the gas price) with one exception: a transaction feeExemptTx exempts skips
// the floor, bootstrap traffic before the pin and the relayer's deliveries on
// the pinned client after it, the same transactions the photon policy
// exempts.
//
// Floors on a photon-only chain belong in the voucher denom, or at zero: a
// native-denom floor would reject the photon fees user transactions must pay.
func NewFeeExemptTxFeeChecker(k FeeExemptionKeeper) authante.TxFeeChecker {
	return func(ctx sdk.Context, tx sdk.Tx) (sdk.Coins, int64, error) {
		feeTx, ok := tx.(sdk.FeeTx)
		if !ok {
			return nil, 0, errorsmod.Wrap(sdkerrors.ErrTxDecode, "Tx must be a FeeTx")
		}

		feeCoins := feeTx.GetFee()
		gas := feeTx.GetGas()

		// The floor is local mempool policy, so it only runs on CheckTx; the
		// exemption applies here and nowhere else. The floor itself matches
		// atomone-sdk's default checker.
		if ctx.IsCheckTx() && !feeExemptTx(ctx, k, tx.GetMsgs()) {
			minGasPrices := ctx.MinGasPrices()
			if !minGasPrices.IsZero() {
				requiredFees := make(sdk.Coins, len(minGasPrices))

				// fee = ceil(minGasPrice * gasLimit), per required denom.
				glDec := sdkmath.LegacyNewDec(int64(gas))
				for i, gp := range minGasPrices {
					fee := gp.Amount.Mul(glDec)
					requiredFees[i] = sdk.NewCoin(gp.Denom, fee.Ceil().RoundInt())
				}

				if !feeCoins.IsAnyGTE(requiredFees) {
					return nil, 0, errorsmod.Wrapf(sdkerrors.ErrInsufficientFee,
						"insufficient fees; got: %s required: %s", feeCoins, requiredFees)
				}
			}
		}

		return feeCoins, txPriority(feeCoins, int64(gas)), nil
	}
}

// isBootstrapInfrastructureTx reports whether every message in the tx is
// what the bootstrap itself sends: IBC core messages (clients, counterparties
// and packet deliveries) minus the user-originated raw send, the pin, and
// governance. Narrower than the admission filter's pre-pin allowance, which
// also lets the transfer application's own messages through: those are user
// traffic and pay the floor from the first block.
func isBootstrapInfrastructureTx(msgs []sdk.Msg) bool {
	if len(msgs) == 0 {
		return false
	}
	sendPacketURL := sdk.MsgTypeURL(&channeltypesv2.MsgSendPacket{})
	pinURL := sdk.MsgTypeURL(&consumertypes.MsgSetProviderClient{})
	for _, msg := range msgs {
		url := sdk.MsgTypeURL(msg)
		switch {
		case url == sendPacketURL:
			return false
		case url == pinURL:
		case strings.HasPrefix(url, "/ibc.core."), strings.HasPrefix(url, "/cosmos.gov."):
		default:
			return false
		}
	}
	return true
}

// isPinnedClientRelayTx reports whether the tx is relayer work on the pinned
// provider client and nothing else: every message is an IBC v2 delivery to
// it, an acknowledgement or timeout of a packet sent over it, or an update of
// it, and at least one is not an update. A standalone client update is not
// relaying, it only stores a consensus state.
func isPinnedClientRelayTx(msgs []sdk.Msg, pinnedClientID string) bool {
	if pinnedClientID == "" {
		return false
	}
	relayed := false
	for _, msg := range msgs {
		switch m := msg.(type) {
		case *channeltypesv2.MsgRecvPacket:
			if m.Packet.DestinationClient != pinnedClientID {
				return false
			}
			relayed = true
		case *channeltypesv2.MsgAcknowledgement:
			if m.Packet.SourceClient != pinnedClientID {
				return false
			}
			relayed = true
		case *channeltypesv2.MsgTimeout:
			if m.Packet.SourceClient != pinnedClientID {
				return false
			}
			relayed = true
		case *clienttypes.MsgUpdateClient:
			if m.ClientId != pinnedClientID {
				return false
			}
		default:
			return false
		}
	}
	return relayed
}

// txPriority is atomone-sdk's default naive priority (getTxPriority): the
// smallest per-denom gas price across the fee coins, capped at math.MaxInt64
// for a price beyond int64. The one difference is a zero-gas transaction,
// which gets priority zero here rather than dividing by zero.
func txPriority(fee sdk.Coins, gas int64) int64 {
	if gas == 0 {
		return 0
	}
	var priority int64
	for _, c := range fee {
		p := int64(math.MaxInt64)
		gasPrice := c.Amount.QuoRaw(gas)
		if gasPrice.IsInt64() {
			p = gasPrice.Int64()
		}
		if priority == 0 || p < priority {
			priority = p
		}
	}
	return priority
}
