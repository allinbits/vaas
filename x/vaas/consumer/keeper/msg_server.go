package keeper

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	abci "github.com/cometbft/cometbft/abci/types"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"
	ibctmtypes "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"

	errorsmod "cosmossdk.io/errors"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/bech32"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"

	"github.com/allinbits/vaas/x/vaas/consumer/types"
	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

type msgServer struct {
	*Keeper
}

// NewMsgServerImpl returns an implementation of the bank MsgServer interface
// for the provided Keeper.
func NewMsgServerImpl(keeper *Keeper) types.MsgServer {
	return &msgServer{Keeper: keeper}
}

var _ types.MsgServer = msgServer{}

// UpdateParams updates the params.
func (k msgServer) UpdateParams(goCtx context.Context, msg *types.MsgUpdateParams) (*types.MsgUpdateParamsResponse, error) {
	if k.GetAuthority() != msg.Authority {
		return nil, errorsmod.Wrapf(govtypes.ErrInvalidSigner, "invalid authority; expected %s, got %s", k.authority, msg.Authority)
	}

	ctx := sdk.UnwrapSDKContext(goCtx)

	// SignedBlocksWindow/MinSignedPerWindow are provider-owned: distributed
	// via consumer genesis and VSC packets, not locally updatable through
	// this message. Preserve the stored values over whatever the message
	// carries, and validate the set that is stored, so a message that leaves
	// the two out is not refused for fields its author cannot set.
	current := k.Keeper.GetConsumerParams(ctx)
	params := msg.Params
	params.SignedBlocksWindow = current.SignedBlocksWindow
	params.MinSignedPerWindow = current.MinSignedPerWindow
	if err := params.Validate(); err != nil {
		return nil, err
	}
	k.Keeper.SetParams(ctx, params)

	return &types.MsgUpdateParamsResponse{}, nil
}

// SetProviderClient pins the IBC client the consumer treats as the provider,
// exactly once, at bootstrap.
//
// Nothing here is discovered or inferred: with no client created at genesis
// (a keeper-created client has no recorded creator, so its IBC v2
// counterparty could never be registered and no packet could ever reach it),
// the chain starts with no pin, every VSC packet is rejected, and the pin is
// an explicit statement by the owner the provider seeded into the consumer
// params -- or by the chain's authority. What is validated is coherence, not provenance:
// the client must exist, be a tendermint client tracking the provider chain
// id pinned at genesis, be Active, and have a registered IBC v2 counterparty.
//
// The pin is permanent. Client ids are identity here -- the photon fee denom
// derives from the pinned client, and the provider keys downtime state by its
// own client ids -- so a pin that died is recovered in place, under the same
// client id: by ibc-go's MsgRecoverClient where the app wires a governance
// authority that may submit it, and otherwise (the reference consumer, whose
// owner may not, see OwnerExec) by a coordinated hard fork. Authorization compares decoded address bytes rather than
// bech32 strings: the provider seeds the owner rendered under its own prefix,
// while the signer arrives rendered under the consumer's.
func (k msgServer) SetProviderClient(goCtx context.Context, msg *types.MsgSetProviderClient) (*types.MsgSetProviderClientResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	if !k.isProviderClientAuthority(ctx, msg.Signer) {
		return nil, errorsmod.Wrapf(types.ErrInvalidProviderClient,
			"signer %s is neither the consumer owner nor the chain's authority", msg.Signer)
	}

	if pinned, found := k.GetProviderClientID(ctx); found && pinned != "" {
		return nil, errorsmod.Wrapf(types.ErrInvalidProviderClient,
			"provider client already pinned to %s; the pin is permanent (a dead client is recovered in place, under the same id)", pinned)
	}

	providerChainID, found := k.GetProviderChainId(ctx)
	if !found {
		return nil, errorsmod.Wrap(types.ErrInvalidProviderClient,
			"no provider chain id pinned at genesis; cannot validate a provider client against it")
	}

	clientState, found := k.clientKeeper.GetClientState(ctx, msg.ClientId)
	if !found {
		return nil, errorsmod.Wrapf(types.ErrInvalidProviderClient, "client %s does not exist", msg.ClientId)
	}
	tmClientState, ok := clientState.(*ibctmtypes.ClientState)
	if !ok {
		return nil, errorsmod.Wrapf(types.ErrInvalidProviderClient, "client %s is not a tendermint client", msg.ClientId)
	}
	if tmClientState.ChainId != providerChainID {
		return nil, errorsmod.Wrapf(types.ErrInvalidProviderClient,
			"client %s tracks chain id %s, expected the provider chain id %s pinned at genesis",
			msg.ClientId, tmClientState.ChainId, providerChainID)
	}
	if status := k.clientKeeper.GetClientStatus(ctx, msg.ClientId); status != ibcexported.Active {
		return nil, errorsmod.Wrapf(types.ErrInvalidProviderClient,
			"client %s is %s, not %s", msg.ClientId, status, ibcexported.Active)
	}
	if cp, found := k.clientV2Keeper.GetClientCounterparty(ctx, msg.ClientId); !found || cp.ClientId == "" {
		return nil, errorsmod.Wrapf(types.ErrInvalidProviderClient,
			"client %s has no registered IBC v2 counterparty, so no packet can be routed over it", msg.ClientId)
	}

	k.SetProviderClientID(ctx, msg.ClientId)
	k.Logger(ctx).Info("provider client pinned", "clientID", msg.ClientId, "signer", msg.Signer)
	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			vaastypes.EventTypeClientEstablished,
			sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
			sdk.NewAttribute(vaastypes.AttributeClientId, msg.ClientId),
		),
	)

	return &types.MsgSetProviderClientResponse{}, nil
}

// isProviderClientAuthority reports whether signer may pin the provider
// client: the chain's authority, or the owner the provider seeded into the
// consumer params. Owner comparison decodes both sides to raw address bytes,
// since the provider renders the owner under its own bech32 prefix while the
// signer is rendered under the consumer's; the same key must match under
// either.
func (k msgServer) isProviderClientAuthority(ctx sdk.Context, signer string) bool {
	return signer == k.GetAuthority() || k.isConsumerOwner(ctx, signer)
}

// isConsumerOwner reports whether signer is the owner the provider seeded
// into the consumer params, comparing raw address bytes: the provider renders
// the owner under its own bech32 prefix, the signer arrives under the
// consumer's, and the same key must match under either. No seeded owner
// means no one is.
func (k msgServer) isConsumerOwner(ctx sdk.Context, signer string) bool {
	owner := k.GetConsumerParams(ctx).OwnerAddress
	if owner == "" {
		return false
	}
	_, ownerBytes, err := bech32.DecodeAndConvert(owner)
	if err != nil {
		return false
	}
	_, signerBytes, err := bech32.DecodeAndConvert(signer)
	if err != nil {
		return false
	}
	return bytes.Equal(ownerBytes, signerBytes)
}

// OwnerExec executes the messages the consumer's owner submits, in order, as
// the consumer module account (types.OwnerExecAuthority), through the app's
// message router. It is the authority of a consumer that has no governance
// of its own: whatever keepers the embedding app names the consumer module
// the authority of (the reference app: IBC, upgrades, consensus and every
// module's parameters, the consumer's included), the owner may act on, and
// nothing else, since every carried message must be signed by that account
// alone and no other module account can be impersonated. The owner is the
// one the provider seeded into the consumer params, matched on raw address
// bytes like the pin's; the message cannot nest. One message the module
// account signs is refused all the same: ibc-go's raw v2 MsgSendPacket on
// the consumer module's own port, since the packets that port carries are
// the downtime evidence this module authors in EndBlock (OnSendPacket admits
// the module account as the signer, and the owner may not send evidence
// through it).
//
// The owner never recovers a client (ibc-go's MsgRecoverClient). A recovery
// substitutes another client's state, and ibc-go does not compare the chain
// the substitute tracks: on the provider client, the owner could swap in a
// client of a chain it runs, which then signs the validator-set packets that
// set the consumer's validators and the transfers that mint photon vouchers.
// The consumer's security would rest on the owner's key instead of the
// provider's validators. An expired or frozen provider client is recovered
// by a coordinated hard fork of the consumer by its validators instead; a
// client that only lapses while its consumer is paused is avoided by
// updating it during the pause (docs/consumer-downtime.md).
//
// Nor does the owner hand the account on: an authz or feegrant message is
// refused, since an authz grant would let its grantee act as the consumer
// module account outside an owner exec and past its refusals, and a fee
// allowance would let another account pay its fees from it.
//
// Execution is all or nothing: the transaction fails on the first message
// that is refused or fails, and the events of the executed messages are
// emitted with the index of the message they came from.
func (k msgServer) OwnerExec(goCtx context.Context, msg *types.MsgOwnerExec) (*types.MsgOwnerExecResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	if !k.isConsumerOwner(ctx, msg.Signer) {
		return nil, errorsmod.Wrapf(types.ErrInvalidOwnerExec, "signer %s is not the consumer owner", msg.Signer)
	}
	if k.router == nil {
		return nil, errorsmod.Wrap(types.ErrInvalidOwnerExec, "the app wires no message router for the consumer module")
	}
	msgs, err := msg.GetMsgs()
	if err != nil {
		return nil, errorsmod.Wrap(types.ErrInvalidOwnerExec, err.Error())
	}
	if len(msgs) == 0 {
		return nil, errorsmod.Wrap(types.ErrInvalidOwnerExec, "no messages to execute")
	}

	for i, inner := range msgs {
		typeURL := sdk.MsgTypeURL(inner)
		switch inner.(type) {
		case *types.MsgOwnerExec:
			return nil, errorsmod.Wrapf(types.ErrInvalidOwnerExec, "message %d nests another owner exec", i)
		case *clienttypes.MsgRecoverClient:
			return nil, errorsmod.Wrapf(types.ErrInvalidOwnerExec,
				"message %d (%s): the owner cannot recover a client, which could substitute a client of another chain; a dead provider client takes a coordinated hard fork",
				i, typeURL)
		}
		if send, ok := inner.(*channeltypesv2.MsgSendPacket); ok && sendsOnConsumerPort(send) {
			return nil, errorsmod.Wrapf(types.ErrInvalidOwnerExec,
				"message %d sends a packet from the %s port, which carries only the evidence the consumer module sends itself", i, vaastypes.ConsumerAppID)
		}
		if carriesMessages(inner) {
			return nil, errorsmod.Wrapf(types.ErrInvalidOwnerExec,
				"message %d (%s) carries messages of its own; an owner exec executes its messages directly", i, typeURL)
		}
		if delegatesTheAuthority(typeURL) {
			return nil, errorsmod.Wrapf(types.ErrInvalidOwnerExec,
				"message %d (%s): the owner cannot grant the consumer module account's authority or a fee allowance from it", i, typeURL)
		}
	}

	// The stored provider chain id follows the pinned client before the
	// messages run (relay.go), so a pin that ibc-go's verified client upgrade
	// moved to the provider's new chain id does not read, at the end of the
	// exec, as a pin this exec left on another chain.
	k.followPinnedProviderChainID(ctx)

	authority := types.OwnerExecAuthority()
	for i, inner := range msgs {
		typeURL := sdk.MsgTypeURL(inner)
		signers, _, err := k.cdc.GetMsgV1Signers(inner)
		if err != nil {
			return nil, errorsmod.Wrapf(types.ErrInvalidOwnerExec, "message %d (%s): reading its signers: %s", i, typeURL, err)
		}
		if len(signers) != 1 || !bytes.Equal(signers[0], authority) {
			return nil, errorsmod.Wrapf(types.ErrInvalidOwnerExec,
				"message %d (%s) must be signed by the consumer module account %s alone", i, typeURL, authority.String())
		}
		if v, ok := inner.(sdk.HasValidateBasic); ok {
			if err := v.ValidateBasic(); err != nil {
				return nil, errorsmod.Wrapf(types.ErrInvalidOwnerExec, "message %d (%s): %s", i, typeURL, err)
			}
		}
		handler := k.router.Handler(inner)
		if handler == nil {
			return nil, errorsmod.Wrapf(sdkerrors.ErrUnknownRequest, "message %d: unrecognized message route %s", i, typeURL)
		}
		res, err := handler(ctx, inner)
		if err != nil {
			return nil, errorsmod.Wrapf(err, "executing message %d (%s)", i, typeURL)
		}
		ctx.EventManager().EmitEvents(ownerExecEvents(res.Events, i))
	}
	if err := k.providerClientCoherent(ctx); err != nil {
		return nil, err
	}
	if err := k.ownerUsable(ctx); err != nil {
		return nil, err
	}

	k.Logger(ctx).Info("owner exec", "signer", msg.Signer, "messages", len(msgs))
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		vaastypes.EventTypeOwnerExec,
		sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
		sdk.NewAttribute(vaastypes.AttributeOwner, msg.Signer),
		sdk.NewAttribute(vaastypes.AttributeNumMessages, fmt.Sprintf("%d", len(msgs))),
	))
	return &types.MsgOwnerExecResponse{}, nil
}

// carriesMessages reports whether msg dispatches messages of its own, as
// authz's MsgExec, a governance proposal or another owner exec does. An owner
// exec refuses such a message: the refusals above look at the messages it
// carries, and a wrapper the app happens to wire (an authz exec whose grantee
// is its own granter needs no grant) would carry a recovery past them.
func carriesMessages(msg sdk.Msg) bool {
	switch msg.(type) {
	case interface{ GetMsgs() ([]sdk.Msg, error) }:
		return true
	case interface{ GetMessages() ([]sdk.Msg, error) }:
		return true
	}
	return false
}

// delegatingModules are the type URL prefixes of the modules through which
// the consumer module account could hand its authority or its balance to
// another account.
var delegatingModules = []string{"/cosmos.authz.", "/cosmos.feegrant."}

// delegatesTheAuthority reports whether a message of typeURL belongs to one
// of the delegatingModules.
func delegatesTheAuthority(typeURL string) bool {
	for _, prefix := range delegatingModules {
		if strings.HasPrefix(typeURL, prefix) {
			return true
		}
	}
	return false
}

// sendsOnConsumerPort reports whether any payload of an ibc-go v2 send names
// the consumer module's application port as its source.
func sendsOnConsumerPort(send *channeltypesv2.MsgSendPacket) bool {
	for _, payload := range send.Payloads {
		if payload.SourcePort == vaastypes.ConsumerAppID {
			return true
		}
	}
	return false
}

// providerClientCoherent reports, as an error, that the pinned provider
// client tracks a chain id other than the stored provider chain id: the one
// state an owner exec may not leave behind, whatever it carried (a recovery,
// the one message that substitutes a client of any chain id, is refused
// before this). The stored id follows the pinned client (relay.go,
// authenticateProviderChainID) when a provider chain-id change reaches it
// through ibc-go's verified client upgrade, by anyone's hand and outside an
// exec; a pin an exec left on another chain would re-point the consumer at
// that chain by the owner's hand alone. Nothing is checked while no client is
// pinned, or while the pinned client has no state.
func (k Keeper) providerClientCoherent(ctx sdk.Context) error {
	clientID, found := k.GetProviderClientID(ctx)
	if !found || clientID == "" {
		return nil
	}
	providerChainID, found := k.GetProviderChainId(ctx)
	if !found {
		return nil
	}
	clientState, found := k.clientKeeper.GetClientState(ctx, clientID)
	if !found {
		return nil
	}
	tmClientState, ok := clientState.(*ibctmtypes.ClientState)
	if !ok {
		return errorsmod.Wrapf(types.ErrInvalidOwnerExec, "the pinned provider client %s is no tendermint client any more", clientID)
	}
	if tmClientState.ChainId != providerChainID {
		return errorsmod.Wrapf(types.ErrInvalidOwnerExec,
			"the pinned provider client %s tracks chain id %s, not the provider chain id %s",
			clientID, tmClientState.ChainId, providerChainID)
	}
	return nil
}

// ownerUsable reports, as an error, an owner_address an owner exec may not
// leave behind: empty, not a bech32 address, or the consumer module account
// itself. MsgUpdateParams replaces every consumer param but the two
// provider-owned ones, so an exec carrying it hands the chain to whatever
// owner_address it names; on a consumer whose authority is the consumer
// module account, an owner that is no account anyone holds would leave the
// chain with no authority for good, and nothing on the chain could restore
// one.
func (k Keeper) ownerUsable(ctx sdk.Context) error {
	owner := k.GetConsumerParams(ctx).OwnerAddress
	if owner == "" {
		return errorsmod.Wrap(types.ErrInvalidOwnerExec,
			"the exec leaves the consumer with no owner: a MsgUpdateParams carries the full params, owner_address included")
	}
	_, ownerBytes, err := bech32.DecodeAndConvert(owner)
	if err != nil {
		return errorsmod.Wrapf(types.ErrInvalidOwnerExec, "the exec leaves an owner_address that is not a bech32 address: %s", err)
	}
	if bytes.Equal(ownerBytes, types.OwnerExecAuthority()) {
		return errorsmod.Wrap(types.ErrInvalidOwnerExec,
			"the exec makes the consumer module account its own owner, which no one can sign for")
	}
	return nil
}

// ownerExecEvents returns the events an executed message produced, each
// tagged with the index of the message in the owner exec it came from: the
// router hands them back in the result rather than emitting them on the
// context.
func ownerExecEvents(events []abci.Event, index int) sdk.Events {
	out := make(sdk.Events, 0, len(events))
	for _, event := range events {
		event.Attributes = append(event.Attributes, abci.EventAttribute{Key: vaastypes.AttributeOwnerExecMsgIndex, Value: fmt.Sprintf("%d", index)})
		out = append(out, sdk.Event(event))
	}
	return out
}
