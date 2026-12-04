package keeper

import (
	"strconv"

	abci "github.com/cometbft/cometbft/abci/types"

	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"
	ibctmtypes "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"

	errorsmod "cosmossdk.io/errors"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/allinbits/vaas/x/vaas/consumer/types"
	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

// OnRecvVSCPacketV2 handles a validator-set-change packet from the provider.
// consumerClientID is the consumer's own IBC v2 client that received this
// packet (i.e. packet.DestinationClient, guaranteed by ibc-go's RecvPacket to
// have a registered counterparty before our callback ever runs) -- the value
// SendEvidencePackets later needs to address packets back to the provider.
func (k Keeper) OnRecvVSCPacketV2(ctx sdk.Context, consumerClientID string, newChanges vaastypes.ValidatorSetChangePacketData) error {
	if err := newChanges.Validate(); err != nil {
		return errorsmod.Wrapf(err, "error validating VSCPacket data")
	}

	// Authenticate the packet's source before touching any state: a client
	// tracking an unexpected chain id (the pinned provider client excepted,
	// whose chain id the stored one follows), or a client other than the
	// pinned provider client, is rejected outright -- before the dedup check
	// below and every state mutation that follows it (SetLastVSCRecvTime,
	// param staging, valset apply). Anyone can permissionlessly create an IBC
	// v2 client, so DestinationClient alone does not prove the packet came
	// from the provider; the chain-id gate and the client pin close that gap
	// in layers.
	if err := k.authenticateProviderChainID(ctx, consumerClientID); err != nil {
		return err
	}
	if err := k.enforcePinnedProviderClient(ctx, consumerClientID); err != nil {
		return err
	}

	highestID, found, err := k.GetHighestValsetUpdateID(ctx)
	if err != nil {
		return errorsmod.Wrapf(err, "error getting highest valset update ID")
	}

	if found && newChanges.ValsetUpdateId <= highestID {
		k.Logger(ctx).Info("skipping out-of-order VSCPacket",
			"packetVscID", newChanges.ValsetUpdateId,
			"highestVscID", highestID,
			"consumerClientID", consumerClientID,
		)
		return nil
	}

	// Refuse -- before any state change, so the error acknowledgement leaves
	// the consumer exactly as it was -- a packet whose application would leave
	// the consumer with zero validators: CometBFT rejects an EndBlock that
	// empties the validator set, halting the chain irrecoverably. A working
	// provider never emits such a packet (it always has a live validator set
	// of its own), so dropping it with an error ack loses nothing: the next
	// epoch's VSC can still be applied on top of the untouched state.
	if k.wouldEmptyValidatorSet(ctx, newChanges) {
		return errorsmod.Wrapf(types.ErrEmptyValidatorSet,
			"rejecting VSC packet %d: applying it would leave the consumer with no validators", newChanges.ValsetUpdateId)
	}

	k.SetLastVSCRecvTime(ctx, ctx.BlockTime())

	if newChanges.DowntimeParams != nil {
		k.StageDowntimeParams(ctx, *newChanges.DowntimeParams)
	}

	k.SetConsumerInDebt(ctx, newChanges.ConsumerInDebt)

	// Set pending changes: snapshot packets replace the set; diff packets accumulate.
	var pendingChanges []abci.ValidatorUpdate
	if newChanges.IsSnapshot {
		pendingChanges = k.computeReplaceUpdates(ctx, newChanges.ValidatorUpdates)
		// Surface snapshot resyncs (not ordinary diffs) so operators -- and the
		// e2e -- can observe that a behind consumer was healed by a full-set
		// replacement rather than an accumulated diff. Emitted both as an event
		// (structured/queryable) and a log line (the e2e asserts on the log).
		ctx.EventManager().EmitEvent(
			sdk.NewEvent(
				vaastypes.EventTypeSnapshotResync,
				sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
				sdk.NewAttribute(vaastypes.AttributeValSetUpdateID, strconv.FormatUint(newChanges.ValsetUpdateId, 10)),
				sdk.NewAttribute(vaastypes.AttributeNumValidators, strconv.Itoa(len(newChanges.ValidatorUpdates))),
			),
		)
		k.Logger(ctx).Info("applied snapshot resync",
			"vscID", newChanges.ValsetUpdateId,
			"numValidators", len(newChanges.ValidatorUpdates),
		)
	} else {
		currentValUpdates := []abci.ValidatorUpdate{}
		if currentChanges, exists := k.GetPendingChanges(ctx); exists {
			currentValUpdates = currentChanges.ValidatorUpdates
		}
		pendingChanges = vaastypes.AccumulateChanges(currentValUpdates, newChanges.ValidatorUpdates)
	}

	k.SetPendingChanges(ctx, vaastypes.ValidatorSetChangePacketData{
		ValidatorUpdates: pendingChanges,
	})

	if err := k.SetHighestValsetUpdateID(ctx, newChanges.ValsetUpdateId); err != nil {
		return errorsmod.Wrapf(err, "error setting highest valset update ID")
	}

	k.Logger(ctx).Info("finished receiving/handling VSCPacket",
		"vscID", newChanges.ValsetUpdateId,
		"len updates", len(newChanges.ValidatorUpdates),
		"consumerClientID", consumerClientID,
	)
	return nil
}

// wouldEmptyValidatorSet reports whether applying the packet would leave the
// consumer with no validator of positive power -- the state in which the next
// EndBlock flush halts the chain.
//
// For a snapshot the answer is a property of the packet alone: the packet's
// positive-power updates ARE the target set (computeReplaceUpdates turns them
// into the target plus removals, so nothing outside the packet survives). For
// a diff the answer depends on state: the set EndBlock will apply is the
// current cross-chain set overlaid with the already-accumulated pending
// changes and then with this packet's updates, latest write per key winning --
// the same per-pubkey overwrite AccumulateChanges and ApplyVaasValidatorChanges
// perform. Both checks reuse the existing helpers and cost one walk of the
// current set, so the diff case (a diff removing every validator is exactly as
// fatal as an empty snapshot) is guarded rather than only the snapshot resync
// path. An empty-update heartbeat diff over a live set stays accepted: it
// leaves the set as it was, which is non-empty.
func (k Keeper) wouldEmptyValidatorSet(ctx sdk.Context, newChanges vaastypes.ValidatorSetChangePacketData) bool {
	if newChanges.IsSnapshot {
		return !hasPositivePower(newChanges.ValidatorUpdates)
	}

	resulting := k.MustGetCurrentValidatorsAsABCIUpdates(ctx)
	if pending, ok := k.GetPendingChanges(ctx); ok {
		resulting = vaastypes.AccumulateChanges(resulting, pending.ValidatorUpdates)
	}
	resulting = vaastypes.AccumulateChanges(resulting, newChanges.ValidatorUpdates)
	return !hasPositivePower(resulting)
}

// hasPositivePower reports whether any update carries positive voting power.
func hasPositivePower(updates []abci.ValidatorUpdate) bool {
	for _, u := range updates {
		if u.Power > 0 {
			return true
		}
	}
	return false
}

// authenticateProviderChainID holds the consumer's inbound VSC traffic to a
// single provider chain id. Anyone can permissionlessly create an IBC v2
// client and get a relayer to route packets through it, so the fact that
// consumerClientID is a registered, counterparty-linked client is not by
// itself proof the packets originate from the real provider chain -- it only
// proves *some* chain is on the other end. The chain id is normally pinned at
// genesis from the provider-authored client state (a restart restores the
// exported pin). Every packet must arrive over a client tracking that chain
// id, or it is rejected before any state changes (see the call site in
// OnRecvVSCPacketV2); the first-packet fallback below only matters for state
// predating the genesis seed.
//
// The pinned provider client is the one client whose chain id the stored id
// follows instead of refusing. A tendermint client's chain id changes only
// through ibc-go's verified client upgrade (MsgUpgradeClient adopts the chain
// id of the upgraded client state the old chain committed under its upgrade
// path, which proves the provider itself committed the new id) or through a
// recovery by the chain's authority where governance holds it; an owner exec
// refuses a recovery outright and may not leave the pinned client on another
// chain id (providerClientCoherent). So a packet over
// the pinned client, held Active by ibc-go, that tracks another chain id
// re-pins the stored id to it and proceeds (followProviderChainID); a
// provider chain-id change needs nothing from the consumer's owner. A packet
// over any other client tracking another chain id is refused.
//
// Residual trust boundary: this only pins the chain-id *string*, so on its
// own it does not distinguish the real provider from a chain that reuses the
// same chain-id (a fork, or a chain deliberately renamed to collide). The
// client pin (see enforcePinnedProviderClient) closes most of that gap by
// refusing to follow inbound traffic to another client at all; what remains
// -- fraudulent history on the one pinned client -- is the job of the
// misbehaviour/light-client-fraud machinery, not this check.
func (k Keeper) authenticateProviderChainID(ctx sdk.Context, consumerClientID string) error {
	clientState, found := k.clientKeeper.GetClientState(ctx, consumerClientID)
	if !found {
		return errorsmod.Wrapf(types.ErrInvalidProviderClient, "no client state found for client %s", consumerClientID)
	}
	tmClientState, ok := clientState.(*ibctmtypes.ClientState)
	if !ok {
		return errorsmod.Wrapf(types.ErrInvalidProviderClient, "client %s is not a tendermint client", consumerClientID)
	}

	pinned, found := k.GetProviderChainId(ctx)
	if !found {
		k.SetProviderChainId(ctx, tmClientState.ChainId)
		return nil
	}
	if pinned == tmClientState.ChainId {
		return nil
	}
	if !k.isActivePinnedProviderClient(ctx, consumerClientID) {
		return errorsmod.Wrapf(types.ErrInvalidProviderClient,
			"client %s tracks chain id %s, expected pinned provider chain id %s",
			consumerClientID, tmClientState.ChainId, pinned)
	}
	k.followProviderChainID(ctx, consumerClientID, pinned, tmClientState.ChainId)
	return nil
}

// isActivePinnedProviderClient reports whether clientID is the pinned
// provider client and ibc-go holds it Active: the one client whose chain id
// the stored provider chain id follows. ibc-go verifies a packet's proof only
// against an Active client and upgrades only an Active client, so a frozen or
// expired pin never moves the stored id.
func (k Keeper) isActivePinnedProviderClient(ctx sdk.Context, clientID string) bool {
	pinned, found := k.GetProviderClientID(ctx)
	if !found || pinned == "" || pinned != clientID {
		return false
	}
	return k.clientKeeper.GetClientStatus(ctx, clientID) == ibcexported.Active
}

// followPinnedProviderChainID re-pins the stored provider chain id to the
// chain id the pinned provider client tracks, under the rule
// authenticateProviderChainID applies to a packet: the two differ and ibc-go
// holds the pinned client Active. An owner exec runs it before its messages,
// so that its closing coherence check (providerClientCoherent) compares the
// pinned client against a stored id that has followed a verified client
// upgrade. Nothing happens while no client is pinned, no chain id is stored,
// or the pinned client has no tendermint client state.
func (k Keeper) followPinnedProviderChainID(ctx sdk.Context) {
	clientID, found := k.GetProviderClientID(ctx)
	if !found || clientID == "" {
		return
	}
	pinned, found := k.GetProviderChainId(ctx)
	if !found {
		return
	}
	clientState, found := k.clientKeeper.GetClientState(ctx, clientID)
	if !found {
		return
	}
	tmClientState, ok := clientState.(*ibctmtypes.ClientState)
	if !ok || tmClientState.ChainId == pinned {
		return
	}
	if !k.isActivePinnedProviderClient(ctx, clientID) {
		return
	}
	k.followProviderChainID(ctx, clientID, pinned, tmClientState.ChainId)
}

// followProviderChainID re-pins the stored provider chain id from previous to
// chainID, the chain id the pinned provider client clientID tracks, and emits
// EventTypeProviderChainIdFollowed with the client id and both chain ids.
func (k Keeper) followProviderChainID(ctx sdk.Context, clientID, previous, chainID string) {
	k.SetProviderChainId(ctx, chainID)
	k.Logger(ctx).Info("provider chain id followed the pinned provider client",
		"clientID", clientID,
		"previousChainID", previous,
		"chainID", chainID,
	)
	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			vaastypes.EventTypeProviderChainIdFollowed,
			sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
			sdk.NewAttribute(vaastypes.AttributeClientId, clientID),
			sdk.NewAttribute(vaastypes.AttributePreviousProviderChainId, previous),
			sdk.NewAttribute(vaastypes.AttributeProviderChainId, chainID),
		),
	)
}

// enforcePinnedProviderClient rejects a VSC packet unless it arrived over the
// consumer's pinned provider client.
//
// The pin is never established here. A new chain starts with no pin at all --
// no client is created at genesis -- and rejects every VSC packet until the
// owner seeded into the consumer params (or the chain's authority) pins the
// relayer-created client explicitly via MsgSetProviderClient; a restart
// restores the exported pin. Letting the first delivered packet establish or
// move the pin is exactly the front-runnable bootstrap this replaced: anyone
// can permissionlessly create a client of a look-alike chain reusing the
// provider's chain id and race the relayer's first delivery.
//
// From the moment it is set the pin is permanent. If the pinned client dies
// (expires, is frozen), packet flow halts until it is revived in place, under
// the SAME client id -- by ibc-go's MsgRecoverClient where a governance
// authority may submit it, by a coordinated hard fork on the reference
// consumer, whose owner may not (see OwnerExec) -- and the pin survives the
// recovery unchanged.
func (k Keeper) enforcePinnedProviderClient(ctx sdk.Context, consumerClientID string) error {
	pinned, found := k.GetProviderClientID(ctx)
	if !found || pinned == "" {
		return errorsmod.Wrapf(types.ErrInvalidProviderClient,
			"no provider client pinned; rejecting VSC packet over client %s until MsgSetProviderClient pins one", consumerClientID)
	}
	if pinned != consumerClientID {
		return errorsmod.Wrapf(types.ErrInvalidProviderClient,
			"VSC packet arrived over client %s, but the provider client is pinned to %s",
			consumerClientID, pinned)
	}
	return nil
}
