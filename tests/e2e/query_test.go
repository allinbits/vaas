package e2e

import (
	"encoding/json"
	"fmt"

	rpchttp "github.com/cometbft/cometbft/rpc/client/http"

	cmtservice "github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/bech32"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// queryProviderConsumerPhase returns the phase string for a given consumer ID
// from the provider chain (e.g. phaseLaunched).
// Consumer phases as the provider's consumer-chain query prints them.
const (
	phaseRegistered = "CONSUMER_PHASE_REGISTERED"
	phaseLaunched   = "CONSUMER_PHASE_LAUNCHED"
	phasePaused     = "CONSUMER_PHASE_PAUSED"
	phaseStopped    = "CONSUMER_PHASE_STOPPED"
	phaseDeleted    = "CONSUMER_PHASE_DELETED"
)

func (s *baseTestSuite) queryProviderConsumerPhase(consumerID string) string { //nolint:unparam // the suite drives one consumer; the helper stays generic
	stdout, _, err := s.dockerExec(s.providerValRes[0].Container.ID, []string{
		providerBinary, "query", "vaasprovider", "consumer-chain", consumerID,
		"--home", providerHomePath,
		"--output", "json",
	})
	if err != nil {
		s.T().Logf("queryProviderConsumerPhase(%s): exec error: %v", consumerID, err)
		return ""
	}
	var res struct {
		Phase string `json:"phase"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		s.T().Logf("queryProviderConsumerPhase(%s): decode error: %v (raw: %s)", consumerID, err, stdout.String())
		return ""
	}
	return res.Phase
}

// providerRESTEndpoint returns the provider chain's REST HTTP endpoint using the Docker-assigned host port.
func (s *baseTestSuite) providerRESTEndpoint() string {
	return fmt.Sprintf("http://%s", s.providerValRes[0].GetHostPort("1317/tcp"))
}

// consumerRESTEndpoint returns the consumer chain's REST HTTP endpoint using the Docker-assigned host port.
func (s *baseTestSuite) consumerRESTEndpoint() string {
	return fmt.Sprintf("http://%s", s.consumerValRes[0].GetHostPort("1317/tcp"))
}

// providerRPCEndpoint returns the provider chain's RPC HTTP endpoint using the Docker-assigned host port.
func (s *baseTestSuite) providerRPCEndpoint() string {
	return fmt.Sprintf("http://%s", s.providerValRes[0].GetHostPort("26657/tcp"))
}

// consumerRPCEndpoint returns the consumer chain's RPC HTTP endpoint using the Docker-assigned host port.
func (s *baseTestSuite) consumerRPCEndpoint() string {
	return fmt.Sprintf("http://%s", s.consumerValRes[0].GetHostPort("26657/tcp"))
}

// providerCometClient returns a CometBFT RPC client on provider val0, for
// what the chain's REST API does not serve: past validator sets, block
// commits and the evidence a block carries, and evidence submission.
func (s *baseTestSuite) providerCometClient() *rpchttp.HTTP {
	if s.providerComet == nil {
		client, err := rpchttp.New(s.providerRPCEndpoint(), "/websocket")
		s.Require().NoError(err, "failed to create the provider's CometBFT RPC client")
		s.providerComet = client
	}
	return s.providerComet
}

// queryProviderBlockHeight returns the current block height of the provider chain.
func (s *baseTestSuite) queryProviderBlockHeight() (int64, error) {
	return queryBlockHeight(s.providerRPCEndpoint())
}

// queryConsumerBlockHeight returns the current block height of the consumer chain.
func (s *baseTestSuite) queryConsumerBlockHeight() (int64, error) {
	return queryBlockHeight(s.consumerRPCEndpoint())
}

// queryNetValidators queries the current consensus validator set via the REST API.
func (s *baseTestSuite) queryNetValidators(restEndpoint string) ([]*cmtservice.Validator, error) {
	body, err := httpGet(fmt.Sprintf("%s/cosmos/base/tendermint/v1beta1/validatorsets/latest", restEndpoint))
	if err != nil {
		return nil, fmt.Errorf("failed to execute HTTP request: %w", err)
	}

	var res cmtservice.GetLatestValidatorSetResponse
	if err := s.cdc.UnmarshalJSON(body, &res); err != nil {
		return nil, err
	}
	return res.Validators, nil
}

// queryProviderNetValidators queries the provider chain for the latest consensus validator set.
func (s *baseTestSuite) queryProviderNetValidators() ([]*cmtservice.Validator, error) {
	return s.queryNetValidators(s.providerRESTEndpoint())
}

// queryConsumerNetValidators queries the consumer chain for the latest consensus validator set.
func (s *baseTestSuite) queryConsumerNetValidators() ([]*cmtservice.Validator, error) {
	vals, err := s.queryNetValidators(s.consumerRESTEndpoint())
	if err != nil {
		return nil, err
	}
	// The consumer node encodes addresses under consumerBech32Prefix; the
	// callers compare them with provider-side addresses, so re-encode them
	// under this test binary's (the provider's) prefix here, once.
	for _, v := range vals {
		_, raw, err := bech32.DecodeAndConvert(v.Address)
		if err != nil {
			return nil, fmt.Errorf("decoding consumer validator address %q: %w", v.Address, err)
		}
		v.Address = sdk.ConsAddress(raw).String()
	}
	return vals, nil
}

// queryValidators queries the staking validator set via the REST API.
func (s *baseTestSuite) queryValidators(restEndpoint string) ([]stakingtypes.Validator, error) {
	body, err := httpGet(fmt.Sprintf("%s/cosmos/staking/v1beta1/validators", restEndpoint))
	if err != nil {
		return nil, fmt.Errorf("failed to execute HTTP request: %w", err)
	}

	var res stakingtypes.QueryValidatorsResponse
	if err := s.cdc.UnmarshalJSON(body, &res); err != nil {
		return nil, err
	}
	return res.Validators, nil
}

// queryProviderValidators queries the provider for its staking validator set via the REST API.
func (s *baseTestSuite) queryProviderValidators() ([]stakingtypes.Validator, error) {
	return s.queryValidators(s.providerRESTEndpoint())
}

// queryConsumerProviderInfo queries the consumer chain for its provider info
// using Docker exec (since the consumer REST API may not be accessible for
// this specific query).
func (s *baseTestSuite) queryConsumerProviderInfo() (string, error) {
	stdout, _, err := s.dockerExec(s.consumerValRes[0].Container.ID, []string{
		consumerBinary, "query", "vaasconsumer", "provider-info",
		"--home", consumerHomePath,
		"--output", "json",
	})
	if err != nil {
		return "", err
	}
	return stdout.String(), nil
}

// queryProviderConsumerChains queries the provider for registered consumer chains.
func (s *baseTestSuite) queryProviderConsumerChains() (string, error) {
	stdout, _, err := s.dockerExec(s.providerValRes[0].Container.ID, []string{
		providerBinary, "query", "vaasprovider", "list-consumer-chains",
		"--home", providerHomePath,
		"--output", "json",
	})
	if err != nil {
		return "", err
	}
	return stdout.String(), nil
}

// queryBalance queries an account balance via the REST API.
func (s *baseTestSuite) queryBalance(restEndpoint, address, denom string) (string, error) {
	body, err := httpGet(fmt.Sprintf("%s/cosmos/bank/v1beta1/balances/%s", restEndpoint, address))
	if err != nil {
		return "", fmt.Errorf("failed to execute HTTP request: %w", err)
	}

	var res banktypes.QueryAllBalancesResponse
	if err := s.cdc.UnmarshalJSON(body, &res); err != nil {
		return "", err
	}

	for _, coin := range res.Balances {
		if coin.Denom == denom {
			return coin.Amount.String(), nil
		}
	}
	return "0", nil
}
