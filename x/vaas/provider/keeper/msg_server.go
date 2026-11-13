package keeper

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	tmtypes "github.com/cometbft/cometbft/types"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"

	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	disttypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/allinbits/vaas/x/vaas/provider/types"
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

	// The message is a diff: the fields it sets land on the stored parameters,
	// and the merged set is validated as a whole, cross-parameter constraints
	// included, so a change to one half cannot strand the other (the
	// challengeable interval against the trusting period fraction, say).
	current := k.GetParams(ctx)
	merged := msg.ApplyTo(current)
	if err := merged.Validate(); err != nil {
		return nil, errorsmod.Wrap(sdkerrors.ErrInvalidRequest, err.Error())
	}

	k.Keeper.SetParams(ctx, merged)

	// Per-consumer fees_per_block overrides must stay strictly above the global
	// default. Only a higher floor can leave an existing override underwater; an
	// unchanged or lower floor keeps every override valid, so skip the walk.
	if merged.FeesPerBlockAmount.GT(current.FeesPerBlockAmount) {
		if err := k.reconcileFeesPerBlockOverrides(ctx, merged.FeesPerBlockAmount); err != nil {
			return nil, err
		}
	}

	return &types.MsgUpdateParamsResponse{}, nil
}

// AssignConsumerKey defines a method to assign a consensus key on a consumer chain
// for a given validator on the provider
func (k msgServer) AssignConsumerKey(goCtx context.Context, msg *types.MsgAssignConsumerKey) (*types.MsgAssignConsumerKeyResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	providerValidatorAddr, err := sdk.ValAddressFromBech32(msg.ProviderAddr)
	if err != nil {
		return nil, err
	}

	// validator must already be registered
	validator, err := k.stakingKeeper.GetValidator(ctx, providerValidatorAddr)
	if err != nil && err == stakingtypes.ErrNoValidatorFound {
		return nil, stakingtypes.ErrNoValidatorFound
	} else if err != nil {
		return nil, err
	}

	consumerTMPublicKey, err := k.ParseConsumerKey(msg.ConsumerKey)
	if err != nil {
		return nil, err
	}

	if err := k.Keeper.AssignConsumerKey(ctx, msg.ConsumerId, validator, consumerTMPublicKey); err != nil {
		return nil, err
	}

	chainId, err := k.GetConsumerChainId(ctx, msg.ConsumerId)
	if err != nil {
		return nil, errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState, "cannot get consumer chain ID: %s", err.Error())
	}

	k.Logger(ctx).Info("validator assigned consumer key",
		"consumerId", msg.ConsumerId,
		"chainId", chainId,
		"validator operator addr", msg.ProviderAddr,
		"consumer public key", msg.ConsumerKey,
	)

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeAssignConsumerKey,
			sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
			sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(msg.ConsumerId, 10)),
			sdk.NewAttribute(types.AttributeConsumerChainId, chainId),
			sdk.NewAttribute(types.AttributeProviderValidatorAddress, msg.ProviderAddr),
			sdk.NewAttribute(types.AttributeConsumerConsensusPubKey, msg.ConsumerKey),
			sdk.NewAttribute(types.AttributeSubmitterAddress, msg.Signer),
		),
	)

	return &types.MsgAssignConsumerKeyResponse{}, nil
}

func (k msgServer) SubmitConsumerMisbehaviour(goCtx context.Context, msg *types.MsgSubmitConsumerMisbehaviour) (*types.MsgSubmitConsumerMisbehaviourResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	byzantineValidators, err := k.Keeper.HandleConsumerMisbehaviour(ctx, msg.ConsumerId, *msg.Misbehaviour)
	if err != nil {
		return nil, err
	}

	byzantineAddrs := make([]string, len(byzantineValidators))
	for i, addr := range byzantineValidators {
		byzantineAddrs[i] = addr.String()
	}

	chainID := msg.Misbehaviour.Header1.SignedHeader.Header.ChainID
	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			vaastypes.EventTypeSubmitConsumerMisbehaviour,
			sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
			sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(msg.ConsumerId, 10)),
			sdk.NewAttribute(types.AttributeConsumerChainId, chainID),
			sdk.NewAttribute(vaastypes.AttributeConsumerMisbehaviour, msg.Misbehaviour.String()),
			sdk.NewAttribute(vaastypes.AttributeMisbehaviourClientId, msg.Misbehaviour.ClientId),
			sdk.NewAttribute(vaastypes.AttributeMisbehaviourHeight1, msg.Misbehaviour.Header1.GetHeight().String()),
			sdk.NewAttribute(vaastypes.AttributeMisbehaviourHeight2, msg.Misbehaviour.Header2.GetHeight().String()),
			sdk.NewAttribute(vaastypes.AttributeByzantineValidators, strings.Join(byzantineAddrs, ",")),
			sdk.NewAttribute(types.AttributeSubmitterAddress, msg.Submitter),
		),
	)

	return &types.MsgSubmitConsumerMisbehaviourResponse{}, nil
}

func (k msgServer) SubmitConsumerDoubleVoting(goCtx context.Context, msg *types.MsgSubmitConsumerDoubleVoting) (*types.MsgSubmitConsumerDoubleVotingResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	if err := k.checkDoubleVotingConsumerPhase(ctx, msg.ConsumerId); err != nil {
		return nil, err
	}
	// The consumer's chain id, or one it carried before a governance rename
	// for a block at or below the rename (EvidenceChainIdFor): the votes are
	// verified over it.
	chainId, err := k.EvidenceChainIdFor(ctx, msg.ConsumerId,
		msg.InfractionBlockHeader.SignedHeader.Header.ChainID, msg.InfractionBlockHeader.SignedHeader.Header.Height)
	if err != nil {
		return nil, err
	}

	evidence, err := tmtypes.DuplicateVoteEvidenceFromProto(msg.DuplicateVoteEvidence)
	if err != nil {
		return nil, err
	}

	// parse the validator set of the infraction block header in order
	// to find the public key of the validator who double voted

	// get validator set
	valset, err := tmtypes.ValidatorSetFromProto(msg.InfractionBlockHeader.ValidatorSet)
	if err != nil {
		return nil, err
	}

	// look for the malicious validator in the validator set
	_, validator := valset.GetByAddress(evidence.VoteA.ValidatorAddress)
	if validator == nil {
		return nil, errorsmod.Wrapf(
			vaastypes.ErrInvalidDoubleVotingEvidence,
			"misbehaving validator %s cannot be found in the infraction block header validator set",
			evidence.VoteA.ValidatorAddress)
	}

	pubkey, err := cryptocodec.FromCmtPubKeyInterface(validator.PubKey)
	if err != nil {
		return nil, err
	}

	// handle the double voting evidence using the malicious validator's public key
	consumerId := msg.ConsumerId
	if err := k.Keeper.HandleConsumerDoubleVotingOver(ctx, consumerId, chainId, evidence, pubkey); err != nil {
		return nil, err
	}

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			vaastypes.EventTypeSubmitConsumerDoubleVoting,
			sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
			sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(msg.ConsumerId, 10)),
			sdk.NewAttribute(types.AttributeConsumerChainId, chainId),
			sdk.NewAttribute(vaastypes.AttributeConsumerDoubleVoting, msg.DuplicateVoteEvidence.String()),
			sdk.NewAttribute(types.AttributeSubmitterAddress, msg.Submitter),
		),
	)

	return &types.MsgSubmitConsumerDoubleVotingResponse{}, nil
}

// validateConsumerInitParams enforces the bounds on a consumer's
// initialization parameters that can only be checked against provider state
// (positivity and format are already checked by ValidateInitializationParameters).
// They are cross-chain settings the provider holds at create/update time, so it
// can validate them here against its own state -- it reads its unbonding once
// and derives the grace from it:
//
//   - UnbondingPeriod must not exceed the provider's unbonding, so the consumer
//     cannot outlive the provider's slashable window.
//   - UnbondingPeriod * TrustingPeriodFraction must exceed the downtime
//     challenge horizon (DowntimeEvidenceMaxAge + DowntimeChallengeWindow), or
//     no client of the consumer could ever be declared (see SetConsumerClient).
//     With the defaults that is an unbonding period above about 15.2 days.
//   - SafeModeThreshold must be strictly shorter than the provider's liveness
//     grace (unbonding * LivenessGraceFraction), so a lagging consumer enters
//     safe mode -- and stops value-bearing work under a possibly-stale set --
//     before the provider's sweep removes it.
func (k Keeper) validateConsumerInitParams(ctx sdk.Context, p types.ConsumerInitializationParameters) error {
	providerUnbonding, err := k.stakingKeeper.UnbondingTime(ctx)
	if err != nil {
		return err
	}
	if p.UnbondingPeriod > providerUnbonding {
		return errorsmod.Wrapf(types.ErrInvalidConsumerInitializationParameters,
			"unbonding period %s must not exceed provider unbonding %s", p.UnbondingPeriod, providerUnbonding)
	}
	// A light client's trusting period is a fraction of its chain's unbonding
	// period (TrustingPeriodFraction here, two thirds for the relayers), and
	// the declared consumer client's trusting period must exceed the downtime
	// challenge horizon (see SetConsumerClient) so accepted accusations stay
	// disprovable. An unbonding period whose trusting period at that fraction
	// does not clear the horizon admits no declarable client: reject the
	// consumer at registration instead of letting every later declaration fail.
	trusting, err := vaastypes.CalculateTrustPeriod(p.UnbondingPeriod, k.GetParams(ctx).TrustingPeriodFraction)
	if err != nil {
		return err
	}
	if horizon := k.GetInfractionParams(ctx).ChallengeableInterval(); trusting <= horizon {
		return errorsmod.Wrapf(types.ErrInvalidConsumerInitializationParameters,
			"unbonding period %s gives a client trusting period of %s at fraction %s, which must exceed the downtime challenge horizon %s (evidence max age + challenge window): no IBC client of this consumer could otherwise keep challenge headers verifiable",
			p.UnbondingPeriod, trusting, k.GetParams(ctx).TrustingPeriodFraction, horizon)
	}
	grace, err := vaastypes.CalculateTrustPeriod(providerUnbonding, k.GetParams(ctx).LivenessGraceFraction)
	if err != nil {
		return err
	}
	if p.SafeModeThreshold >= grace {
		return errorsmod.Wrapf(types.ErrInvalidConsumerInitializationParameters,
			"safe mode threshold %s must be less than the provider liveness grace period %s", p.SafeModeThreshold, grace)
	}
	return nil
}

// CreateConsumer creates a consumer chain
func (k msgServer) CreateConsumer(goCtx context.Context, msg *types.MsgCreateConsumer) (*types.MsgCreateConsumerResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)
	resp := types.MsgCreateConsumerResponse{}

	// initialize an empty slice to store event attributes
	eventAttributes := []sdk.Attribute{}

	consumerId := k.Keeper.FetchAndIncrementConsumerId(ctx)

	k.Keeper.SetConsumerOwnerAddress(ctx, consumerId, msg.Submitter)
	if err := k.Keeper.ValidateConsumerChainIdFree(ctx, msg.ChainId); err != nil {
		return nil, err
	}
	k.Keeper.SetConsumerChainId(ctx, consumerId, msg.ChainId)
	k.Keeper.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_REGISTERED)

	if err := k.Keeper.SetConsumerMetadata(ctx, consumerId, msg.Metadata); err != nil {
		return &resp, errorsmod.Wrapf(types.ErrInvalidConsumerMetadata,
			"cannot set consumer metadata: %s", err.Error())
	}

	// add event attributes
	eventAttributes = append(eventAttributes, []sdk.Attribute{
		sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
		sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(consumerId, 10)),
		sdk.NewAttribute(types.AttributeConsumerChainId, msg.ChainId),
		sdk.NewAttribute(types.AttributeConsumerName, msg.Metadata.Name),
		sdk.NewAttribute(types.AttributeSubmitterAddress, msg.Submitter),
		sdk.NewAttribute(types.AttributeConsumerOwner, msg.Submitter),
	}...)

	// initialization parameters are optional and hence could be nil;
	// in that case, set the default
	initializationParameters := types.DefaultConsumerInitializationParameters() // default params
	if msg.InitializationParameters != nil {
		initializationParameters = *msg.InitializationParameters
	}
	if err := k.Keeper.validateConsumerInitParams(ctx, initializationParameters); err != nil {
		return &resp, err
	}
	if err := k.Keeper.SetConsumerInitializationParameters(ctx, consumerId, initializationParameters); err != nil {
		return &resp, errorsmod.Wrapf(types.ErrInvalidConsumerInitializationParameters,
			"cannot set consumer initialization parameters: %s", err.Error())
	}

	// add init params event attributes for validator discovery
	if !initializationParameters.SpawnTime.IsZero() {
		eventAttributes = append(eventAttributes,
			sdk.NewAttribute(types.AttributeConsumerSpawnTime, initializationParameters.SpawnTime.String()))
	}
	if len(initializationParameters.BinaryHash) > 0 {
		eventAttributes = append(eventAttributes,
			sdk.NewAttribute(types.AttributeConsumerBinaryHash, string(initializationParameters.BinaryHash)))
	}
	if len(initializationParameters.GenesisHash) > 0 {
		eventAttributes = append(eventAttributes,
			sdk.NewAttribute(types.AttributeConsumerGenesisHash, string(initializationParameters.GenesisHash)))
	}

	// All validators validate all consumers with the default provider parameters.

	if spawnTime, initialized := k.Keeper.InitializeConsumer(ctx, consumerId); initialized {
		if err := k.Keeper.PrepareConsumerForLaunch(ctx, consumerId, time.Time{}, spawnTime); err != nil {
			return &resp, errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState,
				"prepare consumer for launch, consumerId(%d), spawnTime(%s): %s", consumerId, spawnTime, err.Error())
		}
	}

	// add Phase event attribute
	phase := k.GetConsumerPhase(ctx, consumerId)
	eventAttributes = append(eventAttributes, sdk.NewAttribute(types.AttributeConsumerPhase, phase.String()))

	k.Logger(ctx).Info("created consumer",
		"consumerId", consumerId,
		"chainId", msg.ChainId,
		"owner", msg.Submitter,
		"phase", phase,
		"spawn time", initializationParameters.SpawnTime,
	)

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeCreateConsumer,
			eventAttributes...,
		),
	)

	resp.ConsumerId = consumerId

	if err := k.FeePoolAddressToConsumerId.Set(ctx,
		k.GetConsumerFeePoolAddress(consumerId), consumerId,
	); err != nil {
		return &resp, err
	}

	return &resp, nil
}

// UpdateConsumer updates the metadata or initialization parameters of a consumer chain
func (k msgServer) UpdateConsumer(goCtx context.Context, msg *types.MsgUpdateConsumer) (*types.MsgUpdateConsumerResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)
	resp := types.MsgUpdateConsumerResponse{}

	// initialize an empty slice to store event attributes
	eventAttributes := []sdk.Attribute{}

	consumerId := msg.ConsumerId

	// The governance authority may update a consumer too: it is the one
	// signer that may rename a consumer that has launched, to the chain id
	// its declared client tracks (RenameLaunchedConsumer).
	isGov := msg.Owner == k.GetAuthority()

	// The updatable phases are named here instead of asking IsConsumerActive.
	// A paused consumer is updatable like a launched one: its metadata, its
	// ownership and its client declaration change, its initialization
	// parameters are frozen (checked below), and only the governance
	// authority renames it. A stopped consumer admits the governance
	// authority alone, for that rename: a mismatch pause that outlived
	// MaxPauseDuration stops the consumer with its record still naming the
	// old chain id, and the chain id of a stopped consumer serves the
	// verification of its evidence and nothing else until its deletion. A
	// deleted consumer admits nothing.
	switch k.Keeper.GetConsumerPhase(ctx, consumerId) {
	case types.CONSUMER_PHASE_REGISTERED, types.CONSUMER_PHASE_INITIALIZED,
		types.CONSUMER_PHASE_LAUNCHED, types.CONSUMER_PHASE_PAUSED:
	case types.CONSUMER_PHASE_STOPPED:
		if !isGov {
			return &resp, errorsmod.Wrapf(types.ErrUnauthorized,
				"only the governance authority updates a stopped consumer, to rename it to the chain id its declared client tracks: %d", consumerId)
		}
	default:
		return &resp, errorsmod.Wrapf(types.ErrInvalidPhase,
			"cannot update consumer chain that is not in the registered, initialized, launched, paused or stopped phase: %d", consumerId)
	}

	ownerAddress, err := k.Keeper.GetConsumerOwnerAddress(ctx, consumerId)
	if err != nil {
		return &resp, errorsmod.Wrapf(types.ErrNoOwnerAddress, "cannot retrieve owner address %s", ownerAddress)
	}

	if msg.Owner != ownerAddress && !isGov {
		return &resp, errorsmod.Wrapf(types.ErrUnauthorized, "expected owner address %s or the governance authority, got %s", ownerAddress, msg.Owner)
	}

	// The optional client declaration: the owner names the IBC client the
	// provider uses to reach the consumer, exactly once (see SetConsumerClient
	// for the trust model and every validation).
	if strings.TrimSpace(msg.ClientId) != "" {
		if err := k.Keeper.SetConsumerClient(ctx, consumerId, msg.ClientId); err != nil {
			return &resp, err
		}
		eventAttributes = append(eventAttributes, sdk.NewAttribute(types.AttributeConsumerClientID, msg.ClientId))
	}

	chainId, err := k.GetConsumerChainId(ctx, consumerId)
	if err != nil {
		return &resp, errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState, "cannot get consumer chain ID: %s", err.Error())
	}

	postLaunch := !k.IsConsumerPrelaunched(ctx, consumerId)

	// After launch (launched or paused) the owner updates metadata and
	// transfers ownership; initialization parameters are frozen, and the
	// chain id follows the declared client only, by governance.
	if postLaunch && msg.InitializationParameters != nil {
		return &resp, errorsmod.Wrapf(types.ErrInvalidPhase,
			"cannot update initialization parameters of a chain that has launched")
	}

	// We only validate and use `NewChainId` if it is not empty (because `NewChainId` is an optional argument)
	// or `NewChainId` is different from the current chain id of the consumer chain.
	if strings.TrimSpace(msg.NewChainId) != "" && msg.NewChainId != chainId {
		if err = types.ValidateChainId("NewChainId", msg.NewChainId); err != nil {
			return &resp, errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer, "invalid new chain id: %s", err.Error())
		}

		switch {
		case !postLaunch:
			// A declared client tracks a chain id; a rename after the
			// declaration would leave the two apart (see
			// consumerClientChainIdMismatch), so the rename comes first.
			if declared, found := k.GetConsumerClientId(ctx, consumerId); found && declared != "" {
				return &resp, errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer,
					"cannot rename consumer %d after its client %s was declared; the client tracks the chain id", consumerId, declared)
			}
			chainId = msg.NewChainId
			if err := k.Keeper.ValidateConsumerChainIdFree(ctx, chainId); err != nil {
				return nil, err
			}
			k.SetConsumerChainId(ctx, consumerId, chainId)
		case isGov:
			if err := k.Keeper.RenameLaunchedConsumer(ctx, consumerId, msg.NewChainId); err != nil {
				return &resp, err
			}
			eventAttributes = append(eventAttributes, sdk.NewAttribute(types.AttributePreviousChainId, chainId))
			chainId = msg.NewChainId
		default:
			return &resp, errorsmod.Wrapf(types.ErrUnauthorized,
				"only the governance authority renames a consumer that has launched, to the chain id its declared client tracks")
		}
	}

	// add event attributes
	eventAttributes = append(eventAttributes, []sdk.Attribute{
		sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
		sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(consumerId, 10)),
		sdk.NewAttribute(types.AttributeConsumerChainId, chainId),
		sdk.NewAttribute(types.AttributeSubmitterAddress, msg.Owner),
	}...)

	// The new owner address can be empty, in which case the consumer chain does not change its owner.
	// However, if the new owner address is not empty, we verify that it's a valid account address.
	if strings.TrimSpace(msg.NewOwnerAddress) != "" {
		if _, err := k.accountKeeper.AddressCodec().StringToBytes(msg.NewOwnerAddress); err != nil {
			return &resp, errorsmod.Wrapf(types.ErrInvalidNewOwnerAddress, "invalid new owner address %s", msg.NewOwnerAddress)
		}

		k.Keeper.SetConsumerOwnerAddress(ctx, consumerId, msg.NewOwnerAddress)
	}

	if msg.Metadata != nil {
		if err := k.Keeper.SetConsumerMetadata(ctx, consumerId, *msg.Metadata); err != nil {
			return &resp, errorsmod.Wrapf(types.ErrInvalidConsumerMetadata,
				"cannot set consumer metadata: %s", err.Error())
		}

		// add Name event attribute
		eventAttributes = append(eventAttributes, sdk.NewAttribute(types.AttributeConsumerName, msg.Metadata.Name))
	}

	// get the previous spawn time so that we can remove its previously planned spawn time if a new spawn time is provided
	previousInitializationParameters, err := k.Keeper.GetConsumerInitializationParameters(ctx, consumerId)
	if err != nil {
		return &resp, errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState,
			"cannot get consumer initialized parameters, consumerId(%d): %s", consumerId, err.Error())
	}
	previousSpawnTime := previousInitializationParameters.SpawnTime

	if msg.InitializationParameters != nil {
		if !k.IsConsumerPrelaunched(ctx, consumerId) {
			return &resp, errorsmod.Wrap(types.ErrInvalidMsgUpdateConsumer,
				"cannot update the initialization parameters of an an already launched chain; "+
					"do not provide any initialization parameters when updating a launched chain")
		}

		phase := k.GetConsumerPhase(ctx, consumerId)
		if msg.InitializationParameters.SpawnTime.IsZero() {
			if phase == types.CONSUMER_PHASE_INITIALIZED {
				// chain was previously ready to launch at `previousSpawnTime` so we remove the
				// consumer from getting launched and move it back to the Registered phase
				err = k.RemoveConsumerToBeLaunched(ctx, consumerId, previousSpawnTime)
				if err != nil {
					return &resp, errorsmod.Wrapf(types.ErrInvalidMsgUpdateConsumer,
						"cannot remove the consumer from being launched: %s", err.Error())
				}
				k.SetConsumerPhase(ctx, consumerId, types.CONSUMER_PHASE_REGISTERED)
			}
		}
		// add SpawnTime event attribute
		eventAttributes = append(eventAttributes,
			sdk.NewAttribute(types.AttributeConsumerSpawnTime, msg.InitializationParameters.SpawnTime.String()))

		if len(msg.InitializationParameters.BinaryHash) > 0 {
			eventAttributes = append(eventAttributes,
				sdk.NewAttribute(types.AttributeConsumerBinaryHash, string(msg.InitializationParameters.BinaryHash)))
		}
		if len(msg.InitializationParameters.GenesisHash) > 0 {
			eventAttributes = append(eventAttributes,
				sdk.NewAttribute(types.AttributeConsumerGenesisHash, string(msg.InitializationParameters.GenesisHash)))
		}

		if err = k.Keeper.validateConsumerInitParams(ctx, *msg.InitializationParameters); err != nil {
			return &resp, err
		}
		if err = k.Keeper.SetConsumerInitializationParameters(ctx, msg.ConsumerId, *msg.InitializationParameters); err != nil {
			return &resp, errorsmod.Wrapf(types.ErrInvalidConsumerInitializationParameters,
				"cannot set consumer initialization parameters: %s", err.Error())
		}
	}

	// All validators validate all consumers with the default provider parameters.

	currentOwnerAddress, err := k.Keeper.GetConsumerOwnerAddress(ctx, consumerId)
	if err != nil {
		return &resp, errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState, "cannot retrieve owner address %s: %s", ownerAddress, err.Error())
	}

	if spawnTime, initialized := k.Keeper.InitializeConsumer(ctx, consumerId); initialized {
		if err := k.Keeper.PrepareConsumerForLaunch(ctx, consumerId, previousSpawnTime, spawnTime); err != nil {
			return &resp, errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState,
				"prepare consumer for launch, consumerId(%d), previousSpawnTime(%s), spawnTime(%s): %s",
				consumerId, previousSpawnTime, spawnTime, err.Error())
		}
	}

	// add Owner event attribute
	eventAttributes = append(eventAttributes, sdk.NewAttribute(types.AttributeConsumerOwner, currentOwnerAddress))

	// add Phase event attribute
	phase := k.GetConsumerPhase(ctx, consumerId)
	eventAttributes = append(eventAttributes, sdk.NewAttribute(types.AttributeConsumerPhase, phase.String()))

	k.Logger(ctx).Info("updated consumer",
		"consumerId", consumerId,
		"chainId", chainId,
		"owner", currentOwnerAddress,
		"phase", phase,
	)

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeUpdateConsumer,
			eventAttributes...,
		),
	)

	return &resp, nil
}

// RemoveConsumer defines an RPC handler method for MsgRemoveConsumer. Its
// effect depends on the consumer's phase.
//
// A consumer that has not launched is erased immediately by
// DeleteConsumerChain -- a chain no validator ever validated needs no
// unbonding delay -- under the owner-or-gov admission: the owner abandons a
// chain it no longer intends to launch, and governance is the remedy for a
// lost owner key, which would otherwise pin the consumer, and the chain id it
// holds, in place forever.
//
// A launched or paused consumer is stopped and prepared for a removal that
// erases state only once the unbonding period has elapsed; real validators
// are running such a chain, so ending it is governance's call alone.
//
// A consumer already stopped for another reason (the liveness sweep, a
// lapsed pause) can still be removed by governance: the phase and the
// scheduled deletion stay as they are, and the removal is recorded as the
// verdict on the consumer's equivocation evidence, cancelling its pending
// punishments and refusing evidence submitted afterwards. A consumer that
// already carries the verdict cannot be removed again.
func (k msgServer) RemoveConsumer(goCtx context.Context, msg *types.MsgRemoveConsumer) (*types.MsgRemoveConsumerResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)
	resp := types.MsgRemoveConsumerResponse{}
	consumerId := msg.ConsumerId

	exists, err := k.ConsumerPhase.Has(ctx, consumerId)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, errorsmod.Wrapf(types.ErrUnknownConsumerId,
			"consumer %d does not exist", consumerId)
	}

	// Read the chain id up front: the pre-launch teardown releases it, and the
	// event should still report which chain was removed.
	chainId, err := k.GetConsumerChainId(ctx, consumerId)
	if err != nil {
		return &resp, errorsmod.Wrapf(vaastypes.ErrInvalidConsumerState, "cannot get consumer chain ID: %s", err.Error())
	}
	phase := k.Keeper.GetConsumerPhase(ctx, consumerId)
	isGov := k.GetAuthority() == msg.Signer

	switch {
	case phase.Prelaunched():
		if !isGov {
			ownerAddress, err := k.GetConsumerOwnerAddress(ctx, consumerId)
			if err != nil {
				return nil, errorsmod.Wrapf(types.ErrNoOwnerAddress,
					"consumer %d has no owner: %s", consumerId, err)
			}
			if !strings.EqualFold(msg.Signer, ownerAddress) {
				return nil, errorsmod.Wrapf(types.ErrUnauthorized,
					"only consumer owner %s or the gov authority may remove pre-launch consumer %d, got %s",
					ownerAddress, consumerId, msg.Signer)
			}
		}
		if err := k.Keeper.DeleteConsumerChain(ctx, consumerId); err != nil {
			return nil, err
		}
		k.Logger(ctx).Info("removed pre-launch consumer",
			"consumerId", consumerId,
			"chainId", chainId,
			"signer", msg.Signer,
		)

	case phase == types.CONSUMER_PHASE_LAUNCHED || phase == types.CONSUMER_PHASE_PAUSED:
		if !isGov {
			return nil, errorsmod.Wrapf(govtypes.ErrInvalidSigner,
				"invalid authority; a launched or paused consumer is removed only by the governance authority %s, got %s",
				k.GetAuthority(), msg.Signer)
		}
		if err := k.Keeper.StopAndPrepareForConsumerRemoval(ctx, consumerId); err != nil {
			return &resp, err
		}
		// Governance condemned the chain, so its evidence goes with it: the
		// equivocation punishments it sourced are cancelled, their unbonding
		// holds released, and the queue-time jails opened. Only this path
		// cancels them; a consumer stopped for liveness or a lapsed pause is
		// not a verdict on its evidence (see SweepPendingEquivocationPunishments).
		k.CancelPendingEquivocationPunishmentsForConsumer(ctx, consumerId)
		k.MarkConsumerRemovedByGovernance(ctx, consumerId)
		k.Logger(ctx).Info("stopped consumer",
			"consumerId", consumerId,
			"chainId", chainId,
			"phase", phase,
		)

	case phase == types.CONSUMER_PHASE_STOPPED:
		if !isGov {
			return nil, errorsmod.Wrapf(govtypes.ErrInvalidSigner,
				"invalid authority; a stopped consumer is removed only by the governance authority %s, got %s",
				k.GetAuthority(), msg.Signer)
		}
		if k.IsConsumerRemovedByGovernance(ctx, consumerId) {
			return &resp, errorsmod.Wrapf(types.ErrInvalidPhase,
				"consumer %d is stopped and already removed by governance", consumerId)
		}
		// Stopped for another reason, so its deletion is already scheduled
		// and stays as it is. The removal is still the verdict on the
		// consumer's evidence: the same cancellation as above, and the
		// record that refuses evidence submitted afterwards.
		k.CancelPendingEquivocationPunishmentsForConsumer(ctx, consumerId)
		k.MarkConsumerRemovedByGovernance(ctx, consumerId)
		k.Logger(ctx).Info("recorded the governance removal of a stopped consumer",
			"consumerId", consumerId,
			"chainId", chainId,
		)

	default:
		return &resp, errorsmod.Wrapf(types.ErrInvalidPhase,
			"consumer %d is %s; a deleted consumer cannot be removed again", consumerId, phase)
	}

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeRemoveConsumer,
			sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
			sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(consumerId, 10)),
			sdk.NewAttribute(types.AttributeConsumerChainId, chainId),
			// The phase at removal tells the arms apart for indexers: a
			// pre-launch phase means immediate erasure, launched or paused a
			// deferred one, stopped a verdict on a consumer whose deletion
			// was already scheduled.
			sdk.NewAttribute(types.AttributeConsumerPhase, phase.String()),
			sdk.NewAttribute(types.AttributeSubmitterAddress, msg.Signer),
		),
	)

	return &resp, nil
}

// SetConsumerFeesPerBlock sets or clears the per-consumer override for the
// per-block fee amount. Only the gov authority may call this.
func (k msgServer) SetConsumerFeesPerBlock(
	goCtx context.Context,
	msg *types.MsgSetConsumerFeesPerBlock,
) (*types.MsgSetConsumerFeesPerBlockResponse, error) {
	if k.GetAuthority() != msg.Authority {
		return nil, errorsmod.Wrapf(
			govtypes.ErrInvalidSigner,
			"invalid authority; expected %s, got %s", k.GetAuthority(), msg.Authority,
		)
	}

	ctx := sdk.UnwrapSDKContext(goCtx)

	// Reject unknown consumers and consumers that have already been deleted:
	// DeleteConsumerChain leaves the phase set to DELETED, so a Has check alone
	// would let a gov proposal resurrect an override that deletion erased.
	phase := k.GetConsumerPhase(ctx, msg.ConsumerId)
	if phase == types.CONSUMER_PHASE_UNSPECIFIED || phase == types.CONSUMER_PHASE_DELETED {
		return nil, errorsmod.Wrapf(types.ErrUnknownConsumerId, "consumer %d", msg.ConsumerId)
	}

	if msg.Amount == "" {
		if err := k.ConsumerFeesPerBlockOverride.Remove(ctx, msg.ConsumerId); err != nil {
			if !errors.Is(err, collections.ErrNotFound) {
				return nil, err
			}
		}
	} else {
		// ValidateBasic guarantees a parseable, non-negative amount.
		amt, _ := math.NewIntFromString(msg.Amount)
		// The module-wide fees_per_block is a floor: a per-consumer override may
		// only raise a consumer's fee above the global default, never lower it.
		// Use an empty amount to clear the override and revert to the default.
		// The floor is also re-enforced when the global default changes (see
		// reconcileFeesPerBlockOverrides), so the invariant always holds.
		defaultAmt := k.GetFeesPerBlock(ctx).Amount
		if !amt.GT(defaultAmt) {
			return nil, errorsmod.Wrapf(
				sdkerrors.ErrInvalidRequest,
				"fees-per-block override (%s) must be greater than the global fees_per_block (%s)",
				amt, defaultAmt,
			)
		}
		if err := k.ConsumerFeesPerBlockOverride.Set(ctx, msg.ConsumerId, amt); err != nil {
			return nil, err
		}
	}

	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeSetConsumerFeesPerBlock,
		sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
		sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(msg.ConsumerId, 10)),
		sdk.NewAttribute(types.AttributeAmount, msg.Amount),
	))

	return &types.MsgSetConsumerFeesPerBlockResponse{}, nil
}

// FundConsumerFeePool deposits funds into a consumer's fee pool.
func (k msgServer) FundConsumerFeePool(
	goCtx context.Context, msg *types.MsgFundConsumerFeePool,
) (*types.MsgFundConsumerFeePoolResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	exists, err := k.ConsumerPhase.Has(ctx, msg.ConsumerId)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, errorsmod.Wrapf(types.ErrUnknownConsumerId,
			"consumer %d does not exist", msg.ConsumerId)
	}
	if k.GetConsumerPhase(ctx, msg.ConsumerId) == types.CONSUMER_PHASE_DELETED {
		return nil, errorsmod.Wrapf(types.ErrInvalidPhase,
			"consumer %d is deleted", msg.ConsumerId)
	}

	params := k.GetParams(ctx)
	feeDenom := k.GetFeeDenom()
	if msg.Amount.Denom != feeDenom {
		return nil, errorsmod.Wrapf(types.ErrInvalidFundDenom,
			"expected denom %s, got %s", feeDenom, msg.Amount.Denom)
	}

	if params.MinDepositBlocks > 0 {
		// Floor uses this consumer's effective per-block fee (per-consumer
		// override if set, else the global default). Overrides can only raise
		// the per-consumer fee above the global default (see
		// MsgSetConsumerFeesPerBlock), so for consumers with an override the
		// floor scales up to reflect their actual per-block cost.
		effectiveFees, _ := k.GetEffectiveFeesPerBlock(ctx, msg.ConsumerId)
		floor := effectiveFees.Amount.Mul(math.NewIntFromUint64(params.MinDepositBlocks))
		if msg.Amount.Amount.LT(floor) {
			return nil, errorsmod.Wrapf(types.ErrDepositBelowMinimum,
				"deposit %s below floor %s%s (effective fees_per_block %s x min_deposit_blocks %d)",
				msg.Amount, floor.String(), effectiveFees.Denom,
				effectiveFees.Amount.String(), params.MinDepositBlocks,
			)
		}
	}

	poolAddr := k.GetConsumerFeePoolAddress(msg.ConsumerId)
	coins := sdk.NewCoins(msg.Amount)

	isGov := k.IsAuthority(msg.Signer)

	var depositor sdk.AccAddress
	if isGov {
		depositor = authtypes.NewModuleAddress(disttypes.ModuleName)
	} else {
		signerAddr, err := sdk.AccAddressFromBech32(msg.Signer)
		if err != nil {
			return nil, err
		}
		if err := k.bankKeeper.SendCoinsFromAccountToModule(
			ctx, signerAddr, types.ModuleName, coins,
		); err != nil {
			return nil, err
		}
		depositor = signerAddr
	}

	// MintShares must run before the funds land in the pool, because the
	// share math reads the pool balance as "balance before this deposit".
	if err := k.MintShares(ctx, msg.ConsumerId, depositor, msg.Amount); err != nil {
		return nil, err
	}

	if isGov {
		if err := k.distributionKeeper.DistributeFromFeePool(ctx, coins, poolAddr); err != nil {
			return nil, err
		}
	} else {
		if err := k.bankKeeper.SendCoinsFromModuleToAccount(
			ctx, types.ModuleName, poolAddr, coins,
		); err != nil {
			return nil, err
		}
	}

	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeConsumerFeePoolFund,
		sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(msg.ConsumerId, 10)),
		sdk.NewAttribute(types.AttributeDepositor, depositor.String()),
		sdk.NewAttribute(types.AttributeAmount, msg.Amount.String()),
	))
	return &types.MsgFundConsumerFeePoolResponse{}, nil
}

// WithdrawConsumerFeePool burns the depositor's shares across one or more
// denoms and returns the corresponding tokens. The handler is all-or-nothing
// at the tx boundary: a mid-flight failure on any denom returns an error and
// the SDK rolls back the entire tx.
//
// When the signer is the gov authority, the depositor identity is the
// distribution module account and the tokens are routed back to the community
// pool rather than to the signer.
func (k msgServer) WithdrawConsumerFeePool(
	goCtx context.Context, msg *types.MsgWithdrawConsumerFeePool,
) (*types.MsgWithdrawConsumerFeePoolResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	exists, err := k.ConsumerPhase.Has(ctx, msg.ConsumerId)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, errorsmod.Wrapf(types.ErrUnknownConsumerId,
			"consumer %d does not exist", msg.ConsumerId)
	}
	if k.GetConsumerPhase(ctx, msg.ConsumerId) == types.CONSUMER_PHASE_DELETED {
		return nil, errorsmod.Wrapf(types.ErrInvalidPhase,
			"consumer %d is deleted", msg.ConsumerId)
	}

	isGov := k.IsAuthority(msg.Signer)

	if phase := k.GetConsumerPhase(ctx, msg.ConsumerId); !isGov &&
		(phase == types.CONSUMER_PHASE_LAUNCHED || phase == types.CONSUMER_PHASE_PAUSED) {
		return nil, errorsmod.Wrapf(types.ErrFeePoolLocked,
			"withdraws are locked while consumer %d is launched or paused; only the gov authority may withdraw at this stage",
			msg.ConsumerId)
	}

	var depositor sdk.AccAddress
	if isGov {
		depositor = authtypes.NewModuleAddress(disttypes.ModuleName)
	} else {
		signerAddr, err := sdk.AccAddressFromBech32(msg.Signer)
		if err != nil {
			return nil, err
		}
		depositor = signerAddr
	}

	delivered := sdk.NewCoins()
	for _, amt := range msg.Amount {
		tokens, err := k.WithdrawShares(ctx, msg.ConsumerId, depositor, amt)
		if err != nil {
			return nil, err
		}
		delivered = delivered.Add(tokens)
	}

	if !delivered.IsZero() {
		poolAddr := k.GetConsumerFeePoolAddress(msg.ConsumerId)
		providerAddr := authtypes.NewModuleAddress(types.ModuleName)
		if err := k.bankKeeper.SendCoinsFromAccountToModule(
			ctx, poolAddr, types.ModuleName, delivered,
		); err != nil {
			return nil, err
		}
		if isGov {
			if err := k.distributionKeeper.FundCommunityPool(ctx, delivered, providerAddr); err != nil {
				return nil, err
			}
		} else {
			if err := k.bankKeeper.SendCoinsFromModuleToAccount(
				ctx, types.ModuleName, depositor, delivered,
			); err != nil {
				return nil, err
			}
		}
	}

	// On the gov path, depositor and recipient are both the distribution
	// module account, so the recipient attribute alone can't tell apart a
	// regular withdraw from a gov clawback to the community pool. The
	// withdraw_path attribute disambiguates for indexers.
	withdrawPath := types.WithdrawPathDirect
	if isGov {
		withdrawPath = types.WithdrawPathCommunityPool
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeConsumerFeePoolWithdraw,
		sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(msg.ConsumerId, 10)),
		sdk.NewAttribute(types.AttributeDepositor, depositor.String()),
		sdk.NewAttribute(types.AttributeRecipient, depositor.String()),
		sdk.NewAttribute(types.AttributeAmount, delivered.String()),
		sdk.NewAttribute(types.AttributeWithdrawPath, withdrawPath),
	))
	return &types.MsgWithdrawConsumerFeePoolResponse{Amount: delivered}, nil
}

func (k msgServer) SweepConsumerFeePool(
	goCtx context.Context, msg *types.MsgSweepConsumerFeePool,
) (*types.MsgSweepConsumerFeePoolResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	exists, err := k.ConsumerPhase.Has(ctx, msg.ConsumerId)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, errorsmod.Wrapf(types.ErrUnknownConsumerId,
			"consumer %d does not exist", msg.ConsumerId)
	}
	phase := k.GetConsumerPhase(ctx, msg.ConsumerId)
	if phase == types.CONSUMER_PHASE_DELETED {
		return nil, errorsmod.Wrapf(types.ErrInvalidPhase,
			"consumer %d is deleted; pool already auto-swept on delete", msg.ConsumerId)
	}
	if phase == types.CONSUMER_PHASE_LAUNCHED || phase == types.CONSUMER_PHASE_PAUSED {
		return nil, errorsmod.Wrapf(types.ErrFeePoolLocked,
			"sweep is locked while consumer %d is launched or paused; the owner may sweep once the consumer reaches stopped",
			msg.ConsumerId)
	}

	ownerAddrString, err := k.GetConsumerOwnerAddress(ctx, msg.ConsumerId)
	if err != nil {
		return nil, errorsmod.Wrapf(types.ErrNoOwnerAddress,
			"consumer %d has no owner: %s", msg.ConsumerId, err)
	}
	if !strings.EqualFold(msg.Signer, ownerAddrString) {
		return nil, errorsmod.Wrapf(types.ErrUnauthorized,
			"only consumer owner %s may sweep, got %s", ownerAddrString, msg.Signer)
	}

	// k.SweepConsumerFeePool here would recurse; call the embedded Keeper's.
	// The sweep cannot fail under valid state; it panics on corruption.
	k.Keeper.SweepConsumerFeePool(ctx, msg.ConsumerId, msg.Denoms)
	return &types.MsgSweepConsumerFeePoolResponse{}, nil
}

// ChallengeConsumerDowntime lets anyone contest a pending downtime slash by
// proving the accused validator actually signed the claimed height; see
// Keeper.HandleChallengeConsumerDowntime for the verification sequence.
func (k msgServer) ChallengeConsumerDowntime(
	goCtx context.Context, msg *types.MsgChallengeConsumerDowntime,
) (*types.MsgChallengeConsumerDowntimeResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	if err := k.Keeper.HandleChallengeConsumerDowntime(ctx, msg); err != nil {
		return nil, err
	}

	return &types.MsgChallengeConsumerDowntimeResponse{}, nil
}

// ResumeConsumer resumes a consumer chain from the PAUSED phase back to
// LAUNCHED. Only the gov authority may call this; the resume logic itself
// lives in ResumeConsumerChain (consumer_lifecycle.go), mirroring how
// ChallengeConsumerDowntime delegates to HandleChallengeConsumerDowntime.
func (k msgServer) ResumeConsumer(
	goCtx context.Context, msg *types.MsgResumeConsumer,
) (*types.MsgResumeConsumerResponse, error) {
	if k.GetAuthority() != msg.Authority {
		return nil, errorsmod.Wrapf(govtypes.ErrInvalidSigner, "invalid authority; expected %s, got %s", k.authority, msg.Authority)
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	if err := k.Keeper.ResumeConsumerChain(ctx, msg.ConsumerId); err != nil {
		return nil, err
	}

	return &types.MsgResumeConsumerResponse{}, nil
}

// SetConsumerRefusal records or withdraws the signer validator's public
// refusal to validate a consumer chain. The signer must be the validator's
// operator account. Recording a refusal needs a bonded validator and a
// LAUNCHED or PAUSED consumer; withdrawing one needs neither, so a validator
// that unbonded, or a consumer that stopped, never leaves a signal its owner
// cannot take back. Refusals aggregate toward the RefusalPauseThreshold pause
// (see EvaluateConsumerRefusals); they are not an individual exemption from
// the consumer's downtime evidence.
func (k msgServer) SetConsumerRefusal(goCtx context.Context, msg *types.MsgSetConsumerRefusal) (*types.MsgSetConsumerRefusalResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	valAddr, err := sdk.ValAddressFromBech32(msg.ValidatorAddress)
	if err != nil {
		return nil, err
	}

	signer, err := sdk.AccAddressFromBech32(msg.Signer)
	if err != nil {
		return nil, err
	}
	if !sdk.AccAddress(valAddr).Equals(signer) {
		return nil, errorsmod.Wrapf(types.ErrUnauthorized,
			"refusal for validator %s must be signed by its operator account", msg.ValidatorAddress)
	}

	if msg.Refused {
		validator, err := k.stakingKeeper.GetValidator(ctx, valAddr)
		if err != nil {
			return nil, errorsmod.Wrapf(stakingtypes.ErrNoValidatorFound,
				"cannot set refusal: %s", err.Error())
		}
		if !validator.IsBonded() {
			return nil, errorsmod.Wrapf(sdkerrors.ErrInvalidRequest,
				"only bonded validators may refuse a consumer; %s is %s", msg.ValidatorAddress, validator.Status)
		}

		phase := k.GetConsumerPhase(ctx, msg.ConsumerId)
		if phase != types.CONSUMER_PHASE_LAUNCHED && phase != types.CONSUMER_PHASE_PAUSED {
			return nil, errorsmod.Wrapf(types.ErrInvalidPhase,
				"cannot set refusal for consumer %d: expected phase launched or paused, got %s", msg.ConsumerId, phase)
		}
	}

	if err := k.RecordConsumerRefusal(ctx, msg.ConsumerId, valAddr, msg.Refused); err != nil {
		return nil, err
	}

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeConsumerRefusalSet,
			sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
			sdk.NewAttribute(types.AttributeConsumerId, strconv.FormatUint(msg.ConsumerId, 10)),
			sdk.NewAttribute(types.AttributeProviderValidatorAddress, msg.ValidatorAddress),
			sdk.NewAttribute(types.AttributeRefused, strconv.FormatBool(msg.Refused)),
		),
	)

	return &types.MsgSetConsumerRefusalResponse{}, nil
}
