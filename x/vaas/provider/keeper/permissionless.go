package keeper

import (
	"context"
	"fmt"

	errorsmod "cosmossdk.io/errors"

	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"

	"github.com/allinbits/vaas/x/vaas/provider/types"
)

// GetConsumerId returns the next to-be-assigned consumer id
// Returns (0, false) if the sequence has never been used (no consumers created yet)
func (k Keeper) GetConsumerId(ctx context.Context) (uint64, bool) {
	consumerId, err := k.ConsumerId.Peek(ctx)
	if err != nil {
		return 0, false
	}
	// If consumerId is 0, it means no consumer has been created yet
	// (Next() hasn't been called, so the sequence is at its initial state)
	if consumerId == 0 {
		return 0, false
	}
	return consumerId, true
}

// ChargeConsumerRegistrationFee collects the consumer registration fee
// (Params.ConsumerRegistrationFee) from submitter and burns it, so that
// creating a consumer, which adds an id the provider keeps for good, costs
// more than the gas of the message. A zero fee charges nothing and does not
// read the submitter. The module's authority is not charged: a consumer it
// creates comes through a governance proposal, priced by the proposal's
// deposit, and the gov module account it signs as holds every pending
// proposal's deposit, which the fee would otherwise burn.
func (k Keeper) ChargeConsumerRegistrationFee(ctx sdk.Context, submitter string) error {
	fee := k.GetParams(ctx).ConsumerRegistrationFee
	if !fee.IsPositive() || submitter == k.GetAuthority() {
		return nil
	}
	submitterAddr, err := sdk.AccAddressFromBech32(submitter)
	if err != nil {
		return errorsmod.Wrapf(sdkerrors.ErrInvalidAddress, "submitter: %s", err)
	}
	coins := sdk.NewCoins(fee)
	if err := k.bankKeeper.SendCoinsFromAccountToModule(ctx, submitterAddr, types.ModuleName, coins); err != nil {
		return errorsmod.Wrapf(err, "collecting the consumer registration fee of %s", fee)
	}
	if err := k.bankKeeper.BurnCoins(ctx, types.ModuleName, coins); err != nil {
		return errorsmod.Wrapf(err, "burning the consumer registration fee of %s", fee)
	}
	return nil
}

// FetchAndIncrementConsumerId fetches the first consumer id that can be used and increments the
// underlying consumer id
func (k Keeper) FetchAndIncrementConsumerId(ctx context.Context) uint64 {
	consumerId, err := k.ConsumerId.Next(ctx)
	if err != nil {
		panic(fmt.Errorf("failed to get next consumer id: %w", err))
	}
	return consumerId
}

// GetConsumerChainId returns the chain id associated with this consumer id
func (k Keeper) GetConsumerChainId(ctx context.Context, consumerId uint64) (string, error) {
	chainId, err := k.ConsumerChainId.Get(ctx, consumerId)
	if err != nil {
		return "", fmt.Errorf("failed to retrieve chain id for consumer id (%d): %w", consumerId, err)
	}
	return chainId, nil
}

// ChainIdInUse verifies if a consumer chainId exists
func (k Keeper) ChainIdInUse(ctx context.Context, chainId string) (bool, error) {
	iter, err := k.ConsumerChainId.Iterate(ctx, nil)
	if err != nil {
		return false, err
	}
	defer iter.Close()

	for ; iter.Valid(); iter.Next() {
		chainIdinner, err := iter.Value()
		if err != nil {
			continue
		}
		if chainIdinner == chainId {
			return true, nil
		}
	}
	return false, nil
}

// SetConsumerChainId sets the chain id associated with this consumer id
func (k Keeper) SetConsumerChainId(ctx context.Context, consumerId uint64, chainId string) {
	if err := k.ConsumerChainId.Set(ctx, consumerId, chainId); err != nil {
		panic(fmt.Errorf("failed to set chain id for consumer id (%d): %w", consumerId, err))
	}
}

// DeleteConsumerChainId deletes the chain id associated with this consumer id
func (k Keeper) DeleteConsumerChainId(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerChainId.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete chain id for consumer id (%d): %w", consumerId, err))
	}
}

// GetConsumerOwnerAddress returns the owner address associated with this consumer id
func (k Keeper) GetConsumerOwnerAddress(ctx context.Context, consumerId uint64) (string, error) {
	owner, err := k.ConsumerOwnerAddress.Get(ctx, consumerId)
	if err != nil {
		return "", fmt.Errorf("failed to retrieve owner address for consumer id (%d): %w", consumerId, err)
	}
	return owner, nil
}

// SetConsumerOwnerAddress sets the owner address associated with this consumer id
func (k Keeper) SetConsumerOwnerAddress(ctx context.Context, consumerId uint64, owner string) {
	if err := k.ConsumerOwnerAddress.Set(ctx, consumerId, owner); err != nil {
		panic(fmt.Errorf("failed to set owner address for consumer id (%d): %w", consumerId, err))
	}
}

// DeleteConsumerOwnerAddress deletes the owner address associated with this consumer id
func (k Keeper) DeleteConsumerOwnerAddress(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerOwnerAddress.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete owner address for consumer id (%d): %w", consumerId, err))
	}
}

// GetConsumerMetadata returns the registration record associated with this consumer id
func (k Keeper) GetConsumerMetadata(ctx context.Context, consumerId uint64) (types.ConsumerMetadata, error) {
	metadata, err := k.ConsumerMetadata.Get(ctx, consumerId)
	if err != nil {
		return types.ConsumerMetadata{}, fmt.Errorf("failed to retrieve metadata for consumer id (%d): %w", consumerId, err)
	}
	return metadata, nil
}

// SetConsumerMetadata sets the registration record associated with this consumer id
func (k Keeper) SetConsumerMetadata(ctx context.Context, consumerId uint64, metadata types.ConsumerMetadata) error {
	if err := k.ConsumerMetadata.Set(ctx, consumerId, metadata); err != nil {
		return fmt.Errorf("failed to set metadata for consumer id (%d): %w", consumerId, err)
	}
	return nil
}

// DeleteConsumerMetadata deletes the metadata associated with this consumer id
func (k Keeper) DeleteConsumerMetadata(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerMetadata.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete metadata for consumer id (%d): %w", consumerId, err))
	}
}

// GetConsumerInitializationParameters returns the initialization parameters associated with this consumer id
func (k Keeper) GetConsumerInitializationParameters(ctx context.Context, consumerId uint64) (types.ConsumerInitializationParameters, error) {
	params, err := k.ConsumerInitParams.Get(ctx, consumerId)
	if err != nil {
		return types.ConsumerInitializationParameters{}, fmt.Errorf("failed to retrieve initialization parameters for consumer id (%d): %w", consumerId, err)
	}
	return params, nil
}

// SetConsumerInitializationParameters sets the initialization parameters associated with this consumer id.
//
// The initial height is cross-checked against the chain id's revision, except
// for a deleted consumer, which no longer has a chain id to check against: its
// teardown released it (see DeleteConsumerChain). Only genesis import writes
// parameters for a deleted consumer, since deletion keeps them for explorer UX.
func (k Keeper) SetConsumerInitializationParameters(ctx context.Context, consumerId uint64, parameters types.ConsumerInitializationParameters) error {
	if k.GetConsumerPhase(ctx, consumerId) != types.CONSUMER_PHASE_DELETED {
		chainId, err := k.GetConsumerChainId(ctx, consumerId)
		if err != nil {
			return fmt.Errorf("failed to get consumer chain ID for consumer id (%d): %w", consumerId, err)
		}
		// validate that the initial height matches the chain ID
		if err := types.ValidateInitialHeight(parameters.InitialHeight, chainId); err != nil {
			return fmt.Errorf("invalid initial height for consumer id (%d): %w", consumerId, err)
		}
	}

	if err := k.ConsumerInitParams.Set(ctx, consumerId, parameters); err != nil {
		return fmt.Errorf("failed to set initialization parameters for consumer id (%d): %w", consumerId, err)
	}
	return nil
}

// validateExistingIBCLink validates that an existing IBC connection is fully functional.
// DeleteConsumerInitializationParameters deletes the initialization parameters associated with this consumer id
func (k Keeper) DeleteConsumerInitializationParameters(ctx context.Context, consumerId uint64) {
	if err := k.ConsumerInitParams.Remove(ctx, consumerId); err != nil {
		panic(fmt.Errorf("failed to delete initialization parameters for consumer id (%d): %w", consumerId, err))
	}
}

// GetConsumerPhase returns the phase associated with this consumer id
func (k Keeper) GetConsumerPhase(ctx context.Context, consumerId uint64) types.ConsumerPhase {
	phase, err := k.ConsumerPhase.Get(ctx, consumerId)
	if err != nil {
		return types.CONSUMER_PHASE_UNSPECIFIED
	}
	return types.ConsumerPhase(phase)
}

// SetConsumerPhase sets the phase associated with this consumer id and keeps
// LiveConsumerIds and LaunchedConsumerIds in step: the consumer is in the
// live set while its phase is a live one and leaves it when the phase becomes
// DELETED, and it is in the launched set exactly while its phase is LAUNCHED.
func (k Keeper) SetConsumerPhase(ctx context.Context, consumerId uint64, phase types.ConsumerPhase) {
	if err := k.ConsumerPhase.Set(ctx, consumerId, uint32(phase)); err != nil {
		panic(fmt.Errorf("failed to set consumer phase for consumer id (%d): %w", consumerId, err))
	}
	var err error
	switch phase {
	case types.CONSUMER_PHASE_UNSPECIFIED, types.CONSUMER_PHASE_DELETED:
		err = k.LiveConsumerIds.Remove(ctx, consumerId)
	default:
		err = k.LiveConsumerIds.Set(ctx, consumerId)
	}
	if err != nil {
		panic(fmt.Errorf("failed to update the live consumer ids for consumer id (%d): %w", consumerId, err))
	}
	if phase == types.CONSUMER_PHASE_LAUNCHED {
		err = k.LaunchedConsumerIds.Set(ctx, consumerId)
	} else {
		err = k.LaunchedConsumerIds.Remove(ctx, consumerId)
	}
	if err != nil {
		panic(fmt.Errorf("failed to update the launched consumer ids for consumer id (%d): %w", consumerId, err))
	}
}

// IsConsumerPrelaunched checks if a consumer chain is in its prelaunch phase
func (k Keeper) IsConsumerPrelaunched(ctx context.Context, consumerId uint64) bool {
	return k.GetConsumerPhase(ctx, consumerId).Prelaunched()
}

// IsConsumerActive reports whether a consumer chain is still live from the
// provider's point of view: registered, initialized, launched, or paused.
//
// PAUSED belongs here even though a paused consumer receives no VSC packets and
// is excluded from fee distribution and evidence handling. A pause is a
// temporary state that resolves back into LAUNCHED or on into STOPPED, and
// while it lasts the consumer keeps all of its state -- its key assignments in
// particular, which is what the resume snapshot is rebuilt from. Anything
// asking "does this consumer still exist and hold state" has to see it; only
// the phase-specific paths (QueueVSCPackets, fee distribution, evidence) filter
// down to LAUNCHED, and they do so by naming the phase rather than by asking
// this.
func (k Keeper) IsConsumerActive(ctx context.Context, consumerId uint64) bool {
	phase := k.GetConsumerPhase(ctx, consumerId)
	return phase == types.CONSUMER_PHASE_REGISTERED ||
		phase == types.CONSUMER_PHASE_INITIALIZED ||
		phase == types.CONSUMER_PHASE_LAUNCHED ||
		phase == types.CONSUMER_PHASE_PAUSED
}

// ValidateConsumerChainIdFree refuses a chain id a consumer cannot take: the
// provider's own, which would make the two chains indistinguishable to
// relayers and light clients, and one a registered consumer already holds.
func (k Keeper) ValidateConsumerChainIdFree(ctx sdk.Context, chainId string) error {
	if chainId == ctx.ChainID() {
		return errorsmod.Wrapf(types.ErrProviderChainId, "chain ID %s", chainId)
	}
	inUse, err := k.ChainIdInUse(ctx, chainId)
	if err != nil {
		return err
	}
	if inUse {
		return errorsmod.Wrapf(types.ErrDuplicateChainId, "chain ID %s is already registered", chainId)
	}
	return nil
}
