package types

import (
	"fmt"
	"time"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"cosmossdk.io/math"

	sdk "github.com/cosmos/cosmos-sdk/types"

	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

const (
	// DefaultMaxClockDrift defines how much new (untrusted) header's Time can drift into the future.
	// This default is only used in the default template client param.
	DefaultMaxClockDrift = 10 * time.Second

	// DefaultTrustingPeriodFraction is the default fraction used to compute TrustingPeriod
	// as UnbondingPeriod * TrustingPeriodFraction
	DefaultTrustingPeriodFraction = "0.66"

	// DefaultLivenessGraceFraction is the default value of the LivenessGraceFraction
	// param, which sets the consumer liveness grace period as a fraction of the
	// provider unbonding period (grace = unbonding * fraction). A consumer that
	// produces no successful VSC ack for longer than the grace is removed. 0.66
	// mirrors the trusting-period fraction: the grace ends around the client
	// recovery horizon, leaving margin below the unbonding (slashable) window.
	DefaultLivenessGraceFraction = "0.66"

	// DefaultBlocksPerEpoch defines the default blocks that constitute an epoch. Assuming we need 6 seconds per block,
	// an epoch corresponds to 1 hour (6 * 600 = 3600 seconds).
	// forcing int64 as the Params KeyTable expects an int64 and not int.
	DefaultBlocksPerEpoch = int64(600)

	// DefaultFeesPerBlockDenom is the denom charged to each consumer chain per
	// block. It is not a module parameter: it is wired into the keeper at app
	// construction (Keeper.feeDenom) and cannot be changed without a binary
	// upgrade. The atomone hub wires photontypes.Denom here.
	DefaultFeesPerBlockDenom = "uphoton"

	// DefaultFeesPerBlockAmount is the default amount (in DefaultFeesPerBlockDenom) charged per block.
	DefaultFeesPerBlockAmount = int64(1000)

	// DefaultDoubleSignSlashFraction is the default slash fraction for double-sign infractions on consumer chains.
	DefaultDoubleSignSlashFraction = "0.05"

	// DefaultDowntimeSlashFraction is the per-window ceiling on the
	// fee-derived downtime slash, expressed as a fraction of stake -- never
	// the slash itself. The slash is priced from foregone consumer fees
	// (P*M/C, see docs/consumer-downtime.md, "Pricing and execution"),
	// which under honest pricing sits far below this ceiling; the ceiling
	// only bites when fee overrides or conversion-rate anomalies would
	// otherwise turn a fee-sized number into a stake-threatening one.
	// 0.0001 (0.01%) matches the Cosmos Hub's slash_fraction_downtime, so the
	// worst case for a single mispriced window stays at liveness-fault
	// scale, far below the double-sign fraction. Repeated windows compound
	// with no aggregate bound: each pending slash is capped independently,
	// but nothing limits how many windows a validator can accumulate.
	DefaultDowntimeSlashFraction = "0.0001"

	// DefaultDowntimeGracePeriod is the default grace period after a consumer chain launches
	// during which downtime slashing is suppressed. This gives validators time to spin up
	// their consumer chain nodes without being penalized for early downtime.
	DefaultDowntimeGracePeriod = 7 * 24 * time.Hour // 1 week

	// DefaultDowntimeChallengeWindow is the default duration during which
	// downtime evidence for a given header may still be challenged/disputed
	// before it is considered final.
	DefaultDowntimeChallengeWindow = 7 * 24 * time.Hour

	// DefaultDowntimeEvidenceMaxAge is the default maximum age of a header
	// that downtime evidence may reference.
	DefaultDowntimeEvidenceMaxAge = 72 * time.Hour

	// DefaultMinDepositBlocks is the default minimum-deposit floor expressed
	// as a multiplier of FeesPerBlock.Amount. 14400 blocks is roughly one day
	// at a 6s block time, so the default floor is "one day's worth of fees."
	DefaultMinDepositBlocks = uint64(14400)

	// DefaultMaxPauseDuration is the default maximum time a consumer chain may
	// remain in the PAUSED phase before the provider automatically stops it
	// (see PauseConsumerChain). Resuming is a governance act
	// (MsgResumeConsumer), so this must exceed the provider's governance
	// latency (deposit period + voting period, plus time to notice the pause
	// and draft the proposal) or the resume path is unreachable and every
	// pause silently becomes terminal. 1080h (45 days) clears AtomOne's
	// 21-day voting period with more than three weeks of runway to notice the
	// pause, draft the proposal, and reach the deposit; operators on chains
	// with slower governance must raise it accordingly.
	DefaultMaxPauseDuration = 1080 * time.Hour

	// DefaultRefusalPauseThreshold is the default fraction of bonded power
	// that must refuse a consumer (MsgSetConsumerRefusal) before the provider
	// pauses it. One third of the power refusing to sign halts the consumer's
	// consensus physically anyway; the threshold turns that implicit halt
	// into an explicit, attributable pause.
	DefaultRefusalPauseThreshold = "0.333333333333333333"

	// DefaultEquivocationExecutionDelay is the default window a verified
	// consumer equivocation stays jailed-but-pending before the irreversible
	// slash and tombstone execute, giving a removal proposal time to reach
	// voting. Mirrors the downtime challenge window.
	DefaultEquivocationExecutionDelay = 7 * 24 * time.Hour

	// DefaultRemovalVoteDeferralMargin pads a punishment deferred behind a
	// removal vote past the voting end, covering proposal execution. Gov
	// executes a passed proposal within a block of the voting end; an hour is
	// generous.
	DefaultRemovalVoteDeferralMargin = time.Hour

	// DefaultConsumerRegistrationFeeAmount is the default amount (in
	// DefaultFeesPerBlockDenom) charged to and burned from the submitter of
	// MsgCreateConsumer: 100 PHOTON. Every consumer that is not deleted is
	// walked by the key-assignment checks on each validator creation and
	// consensus-key rotation, so registering one has a price of its own.
	// Governance can change it, and zero disables it.
	DefaultConsumerRegistrationFeeAmount = int64(100_000_000)
)

// NewParams creates new provider parameters with provided arguments
func NewParams(
	trustingPeriodFraction string,
	livenessGraceFraction string,
	vaasTimeoutPeriod time.Duration,
	blocksPerEpoch int64,
	feesPerBlockAmount math.Int,
	minDepositBlocks uint64,
	maxPauseDuration time.Duration,
	refusalPauseThreshold string,
	equivocationExecutionDelay time.Duration,
	removalVoteDeferralMargin time.Duration,
	infractionParameters InfractionParameters,
	consumerRegistrationFee sdk.Coin,
) Params {
	return Params{
		TrustingPeriodFraction:     trustingPeriodFraction,
		LivenessGraceFraction:      livenessGraceFraction,
		VaasTimeoutPeriod:          vaasTimeoutPeriod,
		BlocksPerEpoch:             blocksPerEpoch,
		FeesPerBlockAmount:         feesPerBlockAmount,
		MinDepositBlocks:           minDepositBlocks,
		MaxPauseDuration:           maxPauseDuration,
		RefusalPauseThreshold:      refusalPauseThreshold,
		EquivocationExecutionDelay: equivocationExecutionDelay,
		RemovalVoteDeferralMargin:  removalVoteDeferralMargin,
		InfractionParameters:       infractionParameters,
		ConsumerRegistrationFee:    consumerRegistrationFee,
	}
}

func DefaultParams() Params {
	return NewParams(
		DefaultTrustingPeriodFraction,
		DefaultLivenessGraceFraction,
		vaastypes.DefaultVAASTimeoutPeriod,
		DefaultBlocksPerEpoch,
		math.NewInt(DefaultFeesPerBlockAmount),
		DefaultMinDepositBlocks,
		DefaultMaxPauseDuration,
		DefaultRefusalPauseThreshold,
		DefaultEquivocationExecutionDelay,
		DefaultRemovalVoteDeferralMargin,
		DefaultInfractionParameters(),
		DefaultConsumerRegistrationFee(),
	)
}

// DefaultConsumerRegistrationFee returns the default consumer registration
// fee: nothing, in the default per-block fee denom.
func DefaultConsumerRegistrationFee() sdk.Coin {
	return sdk.NewInt64Coin(DefaultFeesPerBlockDenom, DefaultConsumerRegistrationFeeAmount)
}

// DefaultInfractionParameters returns the default infraction parameters for consumer chain slashing.
func DefaultInfractionParameters() InfractionParameters {
	doubleSignSlashFraction, _ := math.LegacyNewDecFromStr(DefaultDoubleSignSlashFraction)
	downtimeSlashFraction, _ := math.LegacyNewDecFromStr(DefaultDowntimeSlashFraction)
	minSignedPerWindow, _ := math.LegacyNewDecFromStr(vaastypes.DefaultMinSignedPerWindow)
	return InfractionParameters{
		DoubleSign: &SlashJailParameters{
			JailDuration:  time.Duration(1<<63 - 1),
			SlashFraction: doubleSignSlashFraction,
			Tombstone:     true,
		},
		Downtime: &SlashJailParameters{
			JailDuration:  0,
			SlashFraction: downtimeSlashFraction,
			Tombstone:     false,
		},
		DowntimeGracePeriod:     DefaultDowntimeGracePeriod,
		SignedBlocksWindow:      vaastypes.DefaultSignedBlocksWindow,
		MinSignedPerWindow:      minSignedPerWindow,
		DowntimeChallengeWindow: DefaultDowntimeChallengeWindow,
		DowntimeEvidenceMaxAge:  DefaultDowntimeEvidenceMaxAge,
	}
}

func DefaultConsumerInitializationParameters() ConsumerInitializationParameters {
	return ConsumerInitializationParameters{
		InitialHeight: clienttypes.Height{
			RevisionNumber: 1,
			RevisionHeight: 1,
		},
		GenesisHash:       []byte{},
		BinaryHash:        []byte{},
		SpawnTime:         time.Time{},
		UnbondingPeriod:   vaastypes.DefaultConsumerUnbondingPeriod,
		VaasTimeoutPeriod: vaastypes.DefaultVAASTimeoutPeriod,
		HistoricalEntries: vaastypes.DefaultHistoricalEntries,
		SafeModeThreshold: vaastypes.DefaultSafeModeThreshold,
	}
}

// Validate performs basic validation of infraction parameters.
func (ip InfractionParameters) Validate() error {
	if ip.DoubleSign == nil {
		return fmt.Errorf("double_sign infraction parameters must be set")
	}
	if err := ip.DoubleSign.Validate(); err != nil {
		return fmt.Errorf("double_sign: %s", err)
	}
	// Zero passes the shared fraction check, and for downtime it is a real
	// policy: jail the validator without taking stake. For equivocation it
	// removes the whole economic deterrent while the parameters still read as
	// configured, which is not something a chain chooses by leaving a field
	// unset -- so require a positive fraction here and let downtime keep zero.
	if !ip.DoubleSign.SlashFraction.IsPositive() {
		return fmt.Errorf("double_sign: slash_fraction must be positive, got %s", ip.DoubleSign.SlashFraction)
	}
	if ip.Downtime == nil {
		return fmt.Errorf("downtime infraction parameters must be set")
	}
	if err := ip.Downtime.Validate(); err != nil {
		return fmt.Errorf("downtime: %s", err)
	}
	if ip.DowntimeGracePeriod < 0 {
		return fmt.Errorf("downtime_grace_period must not be negative")
	}
	if err := vaastypes.ValidatePositiveInt64(ip.SignedBlocksWindow); err != nil {
		return fmt.Errorf("signed_blocks_window: %s", err)
	}
	if ip.MinSignedPerWindow.IsNil() || !ip.MinSignedPerWindow.IsPositive() || !ip.MinSignedPerWindow.LT(math.LegacyOneDec()) {
		return fmt.Errorf("min_signed_per_window must be in (0, 1), got %s", ip.MinSignedPerWindow)
	}
	if err := vaastypes.ValidateDuration(ip.DowntimeChallengeWindow); err != nil {
		return fmt.Errorf("downtime_challenge_window: %s", err)
	}
	if err := vaastypes.ValidateDuration(ip.DowntimeEvidenceMaxAge); err != nil {
		return fmt.Errorf("downtime_evidence_max_age: %s", err)
	}
	if ip.DowntimeEvidenceMaxAge > ip.DowntimeChallengeWindow {
		return fmt.Errorf(
			"downtime_evidence_max_age (%s) must not exceed downtime_challenge_window (%s)",
			ip.DowntimeEvidenceMaxAge, ip.DowntimeChallengeWindow,
		)
	}
	return nil
}

// ChallengeableInterval is how long an accepted downtime accusation must stay
// disprovable: evidence may name a window up to DowntimeEvidenceMaxAge old,
// and its slash then waits out DowntimeChallengeWindow. A challenge proves
// innocence with a header verified against the consumer client, so any client
// backing challenges must have a trusting period strictly above this, or the
// oldest still-challengeable headers stop verifying and the optimistic slash
// silently becomes unconditional.
func (ip InfractionParameters) ChallengeableInterval() time.Duration {
	return ip.DowntimeEvidenceMaxAge + ip.DowntimeChallengeWindow
}

// ValidateInfractionParamsAgainst enforces the cross-param constraint that
// the oldest challengeable header stays light-client verifiable through its
// challenge window: evidenceMaxAge + challengeWindow < trustingFraction *
// defaultConsumerUnbonding. Params.Validate applies it to the set as a whole,
// at genesis and on every governance update of the merged parameters.
//
// The bound is the default consumer unbonding period, not the trusting period
// of any client already adopted for a consumer. Consumer creation is
// permissionless and its unbonding period only has an upper bound, so binding
// a provider-wide policy change to the shortest-lived client in existence
// would let one consumer veto it.
func ValidateInfractionParamsAgainst(ip InfractionParameters, trustingPeriodFraction string) error {
	frac, err := math.LegacyNewDecFromStr(trustingPeriodFraction)
	if err != nil {
		return err
	}
	trusting := time.Duration(frac.MulInt64(int64(vaastypes.DefaultConsumerUnbondingPeriod)).TruncateInt64())
	if ip.DowntimeEvidenceMaxAge+ip.DowntimeChallengeWindow >= trusting {
		return fmt.Errorf(
			"downtime_evidence_max_age + downtime_challenge_window (%s) must be below the default trusting period (%s)",
			ip.DowntimeEvidenceMaxAge+ip.DowntimeChallengeWindow, trusting,
		)
	}
	return nil
}

// Validate performs basic validation of slash/jail parameters.
func (sjp SlashJailParameters) Validate() error {
	if err := vaastypes.ValidateFraction(sjp.SlashFraction); err != nil {
		return fmt.Errorf("slash_fraction: %s", err)
	}
	if sjp.JailDuration < 0 {
		return fmt.Errorf("jail_duration must not be negative")
	}
	return nil
}

// Validate all VAAS-provider module parameters
func (p Params) Validate() error {
	if err := vaastypes.ValidateStringFractionNonZero(p.TrustingPeriodFraction); err != nil {
		return fmt.Errorf("trusting period fraction is invalid: %s", err)
	}
	if err := vaastypes.ValidateVAASTimeoutPeriod(p.VaasTimeoutPeriod, channeltypesv2.MaxTimeoutDelta); err != nil {
		return fmt.Errorf("VAAS timeout period is invalid: %s", err)
	}
	if err := vaastypes.ValidatePositiveInt64(p.BlocksPerEpoch); err != nil {
		return fmt.Errorf("blocks per epoch is invalid: %s", err)
	}
	if err := validateFeesPerBlockAmount(p.FeesPerBlockAmount); err != nil {
		return err
	}
	if err := vaastypes.ValidateStringFractionNonZero(p.LivenessGraceFraction); err != nil {
		return fmt.Errorf("liveness grace fraction is invalid: %s", err)
	}
	if err := vaastypes.ValidateDuration(p.MaxPauseDuration); err != nil {
		return fmt.Errorf("max pause duration is invalid: %s", err)
	}
	if err := vaastypes.ValidateStringFractionNonZero(p.RefusalPauseThreshold); err != nil {
		return fmt.Errorf("refusal pause threshold is invalid: %s", err)
	}
	if err := vaastypes.ValidateDuration(p.EquivocationExecutionDelay); err != nil {
		return fmt.Errorf("equivocation execution delay is invalid: %s", err)
	}
	if err := vaastypes.ValidateDuration(p.RemovalVoteDeferralMargin); err != nil {
		return fmt.Errorf("removal vote deferral margin is invalid: %s", err)
	}
	if err := p.InfractionParameters.Validate(); err != nil {
		return fmt.Errorf("infraction parameters are invalid: %s", err)
	}
	if err := ValidateInfractionParamsAgainst(p.InfractionParameters, p.TrustingPeriodFraction); err != nil {
		return err
	}
	// A valid coin: a well-formed denom and a set, non-negative amount. That
	// the denom is the per-block fee denom is the keeper's check (see
	// Keeper.ValidateParams), since the fee denom is wired there.
	if err := p.ConsumerRegistrationFee.Validate(); err != nil {
		return fmt.Errorf("consumer registration fee is invalid: %s", err)
	}

	return nil
}

func validateFeesPerBlockAmount(amount math.Int) error {
	if amount.IsNil() {
		return fmt.Errorf("fees per block amount must be set")
	}
	if !amount.IsPositive() {
		return fmt.Errorf("fees per block amount must be positive")
	}
	return nil
}
