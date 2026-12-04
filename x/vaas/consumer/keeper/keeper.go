package keeper

import (
	"context"
	"errors"
	"fmt"
	"time"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	host "github.com/cosmos/ibc-go/v10/modules/core/24-host"

	"cosmossdk.io/collections"
	addresscodec "cosmossdk.io/core/address"
	corestoretypes "cosmossdk.io/core/store"
	"cosmossdk.io/log"

	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/allinbits/vaas/x/vaas/consumer/types"
	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

// Keeper defines the Cross-Chain Validation Consumer Keeper
type Keeper struct {
	// the address capable of executing a MsgUpdateParams message: the chain's
	// authority, the consumer module account on the reference consumer app
	// (which the owner acts as through MsgOwnerExec), or the x/gov module
	// account on a consumer that wires governance.
	authority string

	storeService     corestoretypes.KVStoreService
	cdc              codec.Codec
	clientKeeper     vaastypes.ClientKeeper
	clientV2Keeper   vaastypes.ClientV2Keeper
	channelKeeperV2  vaastypes.ChannelV2Keeper
	slashingKeeper   vaastypes.SlashingKeeper
	hooks            vaastypes.ConsumerHooks
	bankKeeper       vaastypes.BankKeeper
	authKeeper       vaastypes.AccountKeeper
	feeCollectorName string

	validatorAddressCodec addresscodec.Codec
	consensusAddressCodec addresscodec.Codec

	// router executes the messages the consumer's owner submits through
	// MsgOwnerExec (SetMessageRouter); without one the message is refused.
	router baseapp.MessageRouter

	// Collections schema
	Schema collections.Schema

	// State collections
	ProviderClientID       collections.Item[string]
	PendingChanges         collections.Item[vaastypes.ValidatorSetChangePacketData]
	InitGenesisHeight      collections.Item[uint64]
	Params                 collections.Item[vaastypes.ConsumerParams]
	ConsumerInDebt         collections.Item[bool]
	VaasValidators         collections.Map[[]byte, types.VaasValidator]
	HistoricalInfos        collections.Map[int64, stakingtypes.HistoricalInfo]
	HighestValsetUpdateID  collections.Item[uint64]
	PendingEvidencePackets collections.Map[collections.Pair[[]byte, int64], []byte]
	LastVSCRecvTime        collections.Item[[]byte]
	MissedBlockBitmaps     collections.Map[[]byte, []byte]
	FirstTrackedHeights    collections.Map[[]byte, int64]
	StagedDowntimeParams   collections.Item[vaastypes.DowntimeParams]
	// ProviderChainId is the chain id the consumer holds as the provider's:
	// seeded at genesis from the provider-authored client state (or from the
	// destination client of the first accepted VSC packet when absent), and
	// following the pinned provider client's chain id across ibc-go's
	// verified client upgrades; see authenticateProviderChainID in relay.go
	// for how it is used and its residual trust boundary.
	ProviderChainId collections.Item[string]
}

// NewKeeper creates a new Consumer Keeper instance
// NOTE: the feeCollectorName is in reference to the consumer-chain fee
// collector (and not the provider chain)
func NewKeeper(
	cdc codec.Codec, storeService corestoretypes.KVStoreService,
	clientKeeper vaastypes.ClientKeeper,
	clientV2Keeper vaastypes.ClientV2Keeper,
	channelKeeperV2 vaastypes.ChannelV2Keeper,
	slashingKeeper vaastypes.SlashingKeeper, bankKeeper vaastypes.BankKeeper, accountKeeper vaastypes.AccountKeeper,
	feeCollectorName, authority string, validatorAddressCodec,
	consensusAddressCodec addresscodec.Codec,
) Keeper {
	sb := collections.NewSchemaBuilder(storeService)

	k := Keeper{
		authority:             authority,
		storeService:          storeService,
		cdc:                   cdc,
		clientKeeper:          clientKeeper,
		clientV2Keeper:        clientV2Keeper,
		channelKeeperV2:       channelKeeperV2,
		slashingKeeper:        slashingKeeper,
		bankKeeper:            bankKeeper,
		authKeeper:            accountKeeper,
		feeCollectorName:      feeCollectorName,
		validatorAddressCodec: validatorAddressCodec,
		consensusAddressCodec: consensusAddressCodec,

		// Initialize collections
		ProviderClientID:       collections.NewItem(sb, types.ProviderClientIDPrefix, "provider_client_id", collections.StringValue),
		PendingChanges:         collections.NewItem(sb, types.PendingChangesPrefix, "pending_changes", codec.CollValue[vaastypes.ValidatorSetChangePacketData](cdc)),
		InitGenesisHeight:      collections.NewItem(sb, types.InitGenesisHeightPrefix, "init_genesis_height", collections.Uint64Value),
		Params:                 collections.NewItem(sb, types.ParametersPrefix, "params", codec.CollValue[vaastypes.ConsumerParams](cdc)),
		ConsumerInDebt:         collections.NewItem(sb, types.ConsumerDebtPrefix, "consumer_in_debt", collections.BoolValue),
		VaasValidators:         collections.NewMap(sb, types.VaasValidatorPrefix, "vaas_validators", collections.BytesKey, codec.CollValue[types.VaasValidator](cdc)),
		HistoricalInfos:        collections.NewMap(sb, types.HistoricalInfoPrefix, "historical_infos", collections.Int64Key, codec.CollValue[stakingtypes.HistoricalInfo](cdc)),
		HighestValsetUpdateID:  collections.NewItem(sb, types.HighestValsetUpdateIDPrefix, "highest_valset_update_id", collections.Uint64Value),
		PendingEvidencePackets: collections.NewMap(sb, types.PendingEvidencePacketsPrefix, "pending_evidence_packets", collections.PairKeyCodec(collections.BytesKey, collections.Int64Key), collections.BytesValue),
		LastVSCRecvTime:        collections.NewItem(sb, types.LastVSCRecvTimePrefix, "last_vsc_recv_time", collections.BytesValue),
		MissedBlockBitmaps:     collections.NewMap(sb, types.MissedBlockBitmapsPrefix, "missed_block_bitmaps", collections.BytesKey, collections.BytesValue),
		FirstTrackedHeights:    collections.NewMap(sb, types.FirstTrackedHeightsPrefix, "first_tracked_heights", collections.BytesKey, collections.Int64Value),
		StagedDowntimeParams:   collections.NewItem(sb, types.StagedDowntimeParamsPrefix, "staged_downtime_params", codec.CollValue[vaastypes.DowntimeParams](cdc)),
		ProviderChainId:        collections.NewItem(sb, types.ProviderChainIdPrefix, "provider_chain_id", collections.StringValue),
	}

	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema

	return k
}

// GetAuthority returns the consumer module's authority.
func (k Keeper) GetAuthority() string {
	return k.authority
}

// SetMessageRouter wires the app's message router, through which OwnerExec
// executes the owner's messages as the consumer module account. Set once at
// app construction; the router is the app's own, so there is nothing to
// return.
func (k *Keeper) SetMessageRouter(router baseapp.MessageRouter) {
	if k.router != nil {
		panic("cannot set message router twice")
	}
	k.router = router
}

// Returns a keeper with cdc and storeService set it does not raise any panics during registration (eg with IBCKeeper).
// Used only in testing.
func NewNonZeroKeeper(cdc codec.Codec, storeService corestoretypes.KVStoreService) Keeper {
	sb := collections.NewSchemaBuilder(storeService)

	k := Keeper{
		storeService: storeService,
		cdc:          cdc,

		// Initialize collections with minimal setup for testing
		ProviderClientID:       collections.NewItem(sb, types.ProviderClientIDPrefix, "provider_client_id", collections.StringValue),
		PendingChanges:         collections.NewItem(sb, types.PendingChangesPrefix, "pending_changes", codec.CollValue[vaastypes.ValidatorSetChangePacketData](cdc)),
		InitGenesisHeight:      collections.NewItem(sb, types.InitGenesisHeightPrefix, "init_genesis_height", collections.Uint64Value),
		Params:                 collections.NewItem(sb, types.ParametersPrefix, "params", codec.CollValue[vaastypes.ConsumerParams](cdc)),
		ConsumerInDebt:         collections.NewItem(sb, types.ConsumerDebtPrefix, "consumer_in_debt", collections.BoolValue),
		VaasValidators:         collections.NewMap(sb, types.VaasValidatorPrefix, "vaas_validators", collections.BytesKey, codec.CollValue[types.VaasValidator](cdc)),
		HistoricalInfos:        collections.NewMap(sb, types.HistoricalInfoPrefix, "historical_infos", collections.Int64Key, codec.CollValue[stakingtypes.HistoricalInfo](cdc)),
		HighestValsetUpdateID:  collections.NewItem(sb, types.HighestValsetUpdateIDPrefix, "highest_valset_update_id", collections.Uint64Value),
		PendingEvidencePackets: collections.NewMap(sb, types.PendingEvidencePacketsPrefix, "pending_evidence_packets", collections.PairKeyCodec(collections.BytesKey, collections.Int64Key), collections.BytesValue),
		LastVSCRecvTime:        collections.NewItem(sb, types.LastVSCRecvTimePrefix, "last_vsc_recv_time", collections.BytesValue),
		MissedBlockBitmaps:     collections.NewMap(sb, types.MissedBlockBitmapsPrefix, "missed_block_bitmaps", collections.BytesKey, collections.BytesValue),
		FirstTrackedHeights:    collections.NewMap(sb, types.FirstTrackedHeightsPrefix, "first_tracked_heights", collections.BytesKey, collections.Int64Value),
		StagedDowntimeParams:   collections.NewItem(sb, types.StagedDowntimeParamsPrefix, "staged_downtime_params", codec.CollValue[vaastypes.DowntimeParams](cdc)),
		ProviderChainId:        collections.NewItem(sb, types.ProviderChainIdPrefix, "provider_chain_id", collections.StringValue),
	}

	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema

	return k
}

// ValidatorAddressCodec returns the app validator address codec.
func (k Keeper) ValidatorAddressCodec() addresscodec.Codec {
	return k.validatorAddressCodec
}

// ConsensusAddressCodec returns the app consensus address codec.
func (k Keeper) ConsensusAddressCodec() addresscodec.Codec {
	return k.consensusAddressCodec
}

// Logger returns a module-specific logger.
func (k Keeper) Logger(ctx sdk.Context) log.Logger {
	return ctx.Logger().With("module", "x/"+host.SubModuleName+"-"+types.ModuleName)
}

func (k *Keeper) SetHooks(sh vaastypes.ConsumerHooks) *Keeper {
	if k.hooks != nil {
		// This should never happen as SetHooks is expected
		// to be called only once in app.go
		panic("cannot set validator hooks twice")
	}

	k.hooks = sh

	return k
}

// SetProviderClientID sets the clientID for the client to the provider.
// Written by MsgSetProviderClient, the owner's (or the chain's authority's) one-time
// explicit pin of the relayer-created client, and at InitGenesis on a
// restart, which restores the exported pin. A new chain starts with none;
// enforcePinnedProviderClient (relay.go) documents why the pin never moves
// once set.
func (k Keeper) SetProviderClientID(ctx context.Context, clientID string) {
	if err := k.ProviderClientID.Set(ctx, clientID); err != nil {
		panic(fmt.Errorf("failed to set provider client ID: %w", err))
	}
}

// GetProviderClientID gets the clientID for the client to the provider.
func (k Keeper) GetProviderClientID(ctx context.Context) (string, bool) {
	clientID, err := k.ProviderClientID.Get(ctx)
	if err != nil {
		return "", false
	}
	return clientID, true
}

// HasRoutableProviderClient reports whether the pinned provider client has a
// registered IBC v2 counterparty, i.e. whether packets can actually be routed
// over it. False while no pin exists. MsgSetProviderClient refuses a client
// without a counterparty, so a pin set through it is routable from the start
// and stays so: ibc-go registers a counterparty once and never removes it,
// and MsgRecoverClient keeps the client id. What the check still guards is a
// restart genesis whose IBC fragment carries the pinned client but not its
// counterparty. Because ICS-20 vouchers can only arrive over a routable
// client, a true answer also marks the earliest point at which a voucher
// denominated over the provider client can exist on this chain.
func (k Keeper) HasRoutableProviderClient(ctx context.Context) bool {
	pinned, found := k.GetProviderClientID(ctx)
	if !found {
		return false
	}
	_, found = k.clientV2Keeper.GetClientCounterparty(sdk.UnwrapSDKContext(ctx), pinned)
	return found
}

// ProviderClientLatestHeight returns the latest height of the pinned provider
// client, or a zero height while none is pinned.
func (k Keeper) ProviderClientLatestHeight(ctx context.Context) clienttypes.Height {
	pinned, found := k.GetProviderClientID(ctx)
	if !found {
		return clienttypes.ZeroHeight()
	}
	return k.clientKeeper.GetClientLatestHeight(sdk.UnwrapSDKContext(ctx), pinned)
}

// SetProviderChainId pins the chain id the consumer treats as belonging to
// the provider. See authenticateProviderChainID in relay.go.
func (k Keeper) SetProviderChainId(ctx context.Context, chainID string) {
	if err := k.ProviderChainId.Set(ctx, chainID); err != nil {
		panic(fmt.Errorf("failed to set provider chain id: %w", err))
	}
}

// GetProviderChainId gets the pinned provider chain id, if one has been set.
func (k Keeper) GetProviderChainId(ctx context.Context) (string, bool) {
	chainID, err := k.ProviderChainId.Get(ctx)
	if err != nil {
		return "", false
	}
	return chainID, true
}

// SetPendingChanges sets the pending validator set change packet that haven't been flushed to ABCI
func (k Keeper) SetPendingChanges(ctx context.Context, updates vaastypes.ValidatorSetChangePacketData) {
	if err := k.PendingChanges.Set(ctx, updates); err != nil {
		panic(fmt.Errorf("failed to set pending changes: %w", err))
	}
}

// GetPendingChanges gets the pending changes that haven't been flushed over ABCI
func (k Keeper) GetPendingChanges(ctx context.Context) (*vaastypes.ValidatorSetChangePacketData, bool) {
	data, err := k.PendingChanges.Get(ctx)
	if err != nil {
		return nil, false
	}
	return &data, true
}

// DeletePendingChanges deletes the pending changes after they've been flushed to ABCI
func (k Keeper) DeletePendingChanges(ctx context.Context) {
	if err := k.PendingChanges.Remove(ctx); err != nil {
		panic(fmt.Errorf("failed to delete pending changes: %w", err))
	}
}

func (k Keeper) GetInitGenesisHeight(ctx context.Context) int64 {
	height, err := k.InitGenesisHeight.Get(ctx)
	if err != nil {
		panic("last standalone height not set")
	}
	return int64(height)
}

func (k Keeper) SetInitGenesisHeight(ctx context.Context, height int64) {
	if err := k.InitGenesisHeight.Set(ctx, uint64(height)); err != nil {
		panic(fmt.Errorf("failed to set init genesis height: %w", err))
	}
}

// SetVaasValidator sets a VAAS validator under its validator address
func (k Keeper) SetVaasValidator(ctx context.Context, v types.VaasValidator) {
	if err := k.VaasValidators.Set(ctx, v.Address, v); err != nil {
		panic(fmt.Errorf("failed to set VAAS validator: %w", err))
	}
}

// GetVaasValidator returns a VAAS validator for a given address
func (k Keeper) GetVaasValidator(ctx context.Context, addr []byte) (validator types.VaasValidator, found bool) {
	val, err := k.VaasValidators.Get(ctx, addr)
	if err != nil {
		return types.VaasValidator{}, false
	}
	return val, true
}

// DeleteVaasValidator deletes a VAAS validator for a given address
func (k Keeper) DeleteVaasValidator(ctx context.Context, addr []byte) {
	if err := k.VaasValidators.Remove(ctx, addr); err != nil {
		panic(fmt.Errorf("failed to delete VAAS validator: %w", err))
	}
}

// GetAllVaasValidator returns all VAAS validators
//
// Note that the VAAS validators are stored under keys with the following format:
// VaasValidatorPrefix | address
// Thus, the returned array is in ascending order of addresses.
func (k Keeper) GetAllVaasValidator(ctx context.Context) (validators []types.VaasValidator) {
	iter, err := k.VaasValidators.Iterate(ctx, nil)
	if err != nil {
		return validators
	}
	defer iter.Close()

	for ; iter.Valid(); iter.Next() {
		val, err := iter.Value()
		if err != nil {
			continue
		}
		validators = append(validators, val)
	}

	return validators
}

// SetHighestValsetUpdateID sets the highest valset update ID that has been processed.
// Used for IBC v2 out-of-order packet handling - packets with lower IDs are ignored.
func (k Keeper) SetHighestValsetUpdateID(ctx context.Context, id uint64) error {
	if err := k.HighestValsetUpdateID.Set(ctx, id); err != nil {
		return fmt.Errorf("failed to set highest valset update ID: %w", err)
	}

	return nil
}

// GetHighestValsetUpdateID gets the highest valset update ID that has been processed.
// Returns (0, false) if not set, indicating no packets have been processed yet.
func (k Keeper) GetHighestValsetUpdateID(ctx context.Context) (uint64, bool, error) {
	val, err := k.HighestValsetUpdateID.Get(ctx)
	if err != nil {
		if errors.Is(err, collections.ErrNotFound) {
			return 0, false, nil
		}
		return 0, false, err
	}

	return val, true, nil
}

// SetLastVSCRecvTime records the block time at which a VSC packet was last processed.
func (k Keeper) SetLastVSCRecvTime(ctx context.Context, t time.Time) {
	buf, err := t.MarshalBinary()
	if err != nil {
		panic(err)
	}
	if err := k.LastVSCRecvTime.Set(ctx, buf); err != nil {
		panic(err)
	}
}

// GetLastVSCRecvTime returns the block time of the last processed VSC packet.
// The clock is armed by ArmVSCStalenessClock at the first block after genesis
// and re-armed by every accepted VSC packet, so on a launched consumer it is
// always set. When it is absent anyway (the genesis block itself) fall back
// to the current block time, i.e. never stale until something arms it.
func (k Keeper) GetLastVSCRecvTime(ctx context.Context) time.Time {
	buf, err := k.LastVSCRecvTime.Get(ctx)
	if err != nil {
		return sdk.UnwrapSDKContext(ctx).BlockTime()
	}
	var t time.Time
	if err := t.UnmarshalBinary(buf); err != nil {
		return sdk.UnwrapSDKContext(ctx).BlockTime()
	}
	return t
}

// ArmVSCStalenessClock arms the VSC staleness clock (see IsVSCStale) at the
// first block that carries wall-clock time, so a consumer that never receives
// a single VSC packet accrues staleness from launch and crosses the safe-mode
// threshold instead of running on its genesis validator set unrestricted
// forever. It runs every BeginBlock and is a no-op once the clock is set
// (by a restart genesis, a received VSC, or an earlier arming) and at the
// genesis block itself: under
// BFT time that block's timestamp is the genesis file's genesis_time, which
// may predate launch by however long the genesis ceremony took, and arming
// with it would burn safe-mode budget before the chain produced a block.
func (k Keeper) ArmVSCStalenessClock(ctx sdk.Context) {
	if ctx.BlockHeight() <= k.GetInitGenesisHeight(ctx) {
		return
	}
	if has, err := k.LastVSCRecvTime.Has(ctx); err != nil || has {
		return
	}
	k.SetLastVSCRecvTime(ctx, ctx.BlockTime())
}

// IsVSCStale reports whether the consumer has not received a VSC packet within
// the safe-mode threshold.
func (k Keeper) IsVSCStale(ctx context.Context) bool {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	return sdkCtx.BlockTime().Sub(k.GetLastVSCRecvTime(ctx)) > k.GetConsumerParams(ctx).SafeModeThreshold
}
