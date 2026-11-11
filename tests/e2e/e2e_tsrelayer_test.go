package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ory/dockertest/v3"
	"github.com/ory/dockertest/v3/docker"
)

const (
	tsRelayerImage = "ghcr.io/allinbits/ibc-v2-ts-relayer"
	// The index digest (linux/amd64 and linux/arm64) of the relayer image the
	// suites run; bump it from `docker buildx imagetools inspect ghcr.io/allinbits/ibc-v2-ts-relayer:latest`.
	tsRelayerImageDigest = "sha256:876041af379375bd86aa2b9bbfa663d5f5ddba924729db9031cc09b03c7a0bf1"
	IBCv2                = "2"
)

type tsRelayerPath struct {
	ID       int    `json:"id"`
	Version  int    `json:"version"`
	ChainIdA string `json:"chainIdA"`
	ChainIdB string `json:"chainIdB"`
	ClientA  string `json:"clientA"`
	ClientB  string `json:"clientB"`
	NodeA    string `json:"nodeA"`
	NodeB    string `json:"nodeB"`
}

func noRestart(config *docker.HostConfig) {
	config.RestartPolicy = docker.RestartPolicy{Name: "no"}
}

// pullTSRelayerImage pulls the relayer image tsRelayerImageDigest pins, unless
// the daemon already holds it, tags it locally under the digest hex and returns
// that tag. dockertest joins RunOptions.Repository and Tag with a colon, so a
// digest reference cannot be handed to RunWithOptions; the local tag names the
// pinned image through it.
func (s *baseTestSuite) pullTSRelayerImage() string {
	ref := tsRelayerImage + "@" + tsRelayerImageDigest
	if _, err := s.dkrPool.Client.InspectImage(ref); err != nil {
		s.T().Logf("pulling %s", ref)
		err := s.dkrPool.Client.PullImage(docker.PullImageOptions{Repository: ref}, docker.AuthConfiguration{})
		s.Require().NoError(err, "failed to pull the ts-relayer image")
	}
	tag := strings.TrimPrefix(tsRelayerImageDigest, "sha256:")
	err := s.dkrPool.Client.TagImage(ref, docker.TagImageOptions{Repo: tsRelayerImage, Tag: tag})
	s.Require().NoError(err, "failed to tag the ts-relayer image")
	return tag
}

func (s *baseTestSuite) startTSRelayer() {
	s.T().Log("starting ts-relayer container")

	tag := s.pullTSRelayerImage()
	resource, err := s.dkrPool.RunWithOptions(
		&dockertest.RunOptions{
			Name:       s.tsRelayerContainerName(),
			Repository: tsRelayerImage,
			Tag:        tag,
			NetworkID:  s.dkrNet.Network.ID,
			User:       "root",
			CapAdd:     []string{"IPC_LOCK"},
		},
		noRestart,
	)
	s.Require().NoError(err, "failed to start ts-relayer container")
	s.tsRelayerResource = resource
	s.T().Logf("ts-relayer container started: %s", resource.Container.ID[:12])

	time.Sleep(3 * time.Second)

	providerURL := "http://" + s.providerValRes[0].Container.Name[1:] + ":26657"
	consumerURL := "http://" + s.consumerValRes[0].Container.Name[1:] + ":26657"

	s.verifyTSRelayerConnectivity("provider", providerURL)
	s.verifyTSRelayerConnectivity("consumer", consumerURL)
}

func (s *baseTestSuite) verifyTSRelayerConnectivity(chainName, rpcURL string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for attempt := range 10 {
		exec, err := s.dkrPool.Client.CreateExec(docker.CreateExecOptions{
			Context:      ctx,
			AttachStdout: true,
			AttachStderr: true,
			Container:    s.tsRelayerResource.Container.ID,
			User:         "root",
			Cmd:          []string{"wget", "-qO-", fmt.Sprintf("%s/status", rpcURL)},
		})
		s.Require().NoError(err)

		var out bytes.Buffer
		err = s.dkrPool.Client.StartExec(exec.ID, docker.StartExecOptions{
			Context:      ctx,
			Detach:       false,
			OutputStream: &out,
			ErrorStream:  &out,
		})
		if err != nil {
			s.T().Logf("ts-relayer connectivity to %s (%s) attempt %d: exec failed: %v", chainName, rpcURL, attempt+1, err)
			time.Sleep(2 * time.Second)
			continue
		}

		for {
			inspectExec, err := s.dkrPool.Client.InspectExec(exec.ID)
			s.Require().NoError(err)
			if !inspectExec.Running {
				if inspectExec.ExitCode == 0 && strings.Contains(out.String(), "latest_block_height") {
					s.T().Logf("ts-relayer can reach %s RPC at %s", chainName, rpcURL)
					return
				}
				break
			}
		}

		s.T().Logf("ts-relayer connectivity to %s (%s) attempt %d failed (output=%s)",
			chainName, rpcURL, attempt+1, out.String())
		time.Sleep(2 * time.Second)
	}

	s.Require().Fail("ts-relayer cannot reach %s RPC at %s", chainName, rpcURL)
}

// startTSRelayerRelay starts the relay process and makes sure it can read the
// mnemonics. Every /bin/with_keyring invocation in the relayer image runs its
// own dbus session and gnome-keyring daemon, so the relay process can come up
// on a daemon that never saw the mnemonics add-mnemonic stored through
// another one; it then logs "Mnemonic not found in keyring" on every cycle
// and relays nothing. The relay process is the only reader of the mnemonics,
// so the check is its first cycle: on the miss the process is killed and
// restarted with the mnemonics added again, a few times over.
func (s *baseTestSuite) startTSRelayerRelay() {
	const attempts = 3
	for attempt := 1; attempt <= attempts; attempt++ {
		logMark := len(s.tsRelayerLogLines())
		s.launchTSRelayerRelayProcess()
		if s.tsRelayerRelayReadsKeyring(logMark) {
			s.T().Log("ts-relayer: relay process started")
			return
		}
		s.T().Logf("ts-relayer: relay process cannot read the mnemonics (attempt %d of %d); restarting it", attempt, attempts)
		s.killTSRelayerRelayProcess()
		s.tsRelayerAddMnemonic(s.cfg.providerChainID)
		s.tsRelayerAddMnemonic(s.cfg.consumerChainID)
	}
	s.Require().Failf("ts-relayer relay process never found the mnemonics in its keyring",
		"relayer log tail:\n%s", tailLines(strings.Join(s.tsRelayerLogLines(), "\n"), 60))
}

// launchTSRelayerRelayProcess starts `ibc-v2-ts-relayer relay` detached in the
// relayer container and checks that it is still running a moment later.
func (s *baseTestSuite) launchTSRelayerRelayProcess() {
	s.T().Log("ts-relayer: starting relay process")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	cmd := []string{"/bin/with_keyring", "ibc-v2-ts-relayer", "relay"}
	exec, err := s.dkrPool.Client.CreateExec(docker.CreateExecOptions{
		Context:      ctx,
		AttachStdout: true,
		AttachStderr: true,
		Container:    s.tsRelayerResource.Container.ID,
		User:         "root",
		Cmd:          cmd,
	})
	s.Require().NoError(err, "failed to create relay exec")

	err = s.dkrPool.Client.StartExec(exec.ID, docker.StartExecOptions{
		Context: ctx,
		Detach:  true,
	})
	s.Require().NoError(err, "failed to start relay process")

	time.Sleep(3 * time.Second)

	inspectExec, err := s.dkrPool.Client.InspectExec(exec.ID)
	s.Require().NoError(err, "failed to inspect relay exec")
	s.Require().True(inspectExec.Running, "relay process is not running")
}

// tsRelayerRelayReadsKeyring watches the relayer log written after logMark for
// the relay process's first cycle: a keyring miss reports false at once; a
// path listing followed by a quiet stretch reports true. Neither within the
// budget reports false.
func (s *baseTestSuite) tsRelayerRelayReadsKeyring(logMark int) bool {
	const (
		budget = 45 * time.Second
		quiet  = 8 * time.Second
	)
	deadline := time.Now().Add(budget)
	var pathsSeenAt time.Time
	for time.Now().Before(deadline) {
		lines := s.tsRelayerLogLines()
		if len(lines) > logMark {
			for _, line := range lines[logMark:] {
				if strings.Contains(line, "Mnemonic not found in keyring") {
					return false
				}
				if pathsSeenAt.IsZero() && strings.Contains(line, "relay paths.") && !strings.Contains(line, "No relay paths") {
					pathsSeenAt = time.Now()
				}
			}
		}
		if !pathsSeenAt.IsZero() && time.Since(pathsSeenAt) >= quiet {
			return true
		}
		time.Sleep(time.Second)
	}
	return false
}

// killTSRelayerRelayProcess stops a running relay process inside the relayer
// container so it can be started again on a fresh keyring session.
func (s *baseTestSuite) killTSRelayerRelayProcess() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exec, err := s.dkrPool.Client.CreateExec(docker.CreateExecOptions{
		Context:      ctx,
		AttachStdout: true,
		AttachStderr: true,
		Container:    s.tsRelayerResource.Container.ID,
		User:         "root",
		Cmd:          []string{"pkill", "-f", "ibc-v2-ts-relayer relay"},
	})
	s.Require().NoError(err, "failed to create pkill exec")
	var out bytes.Buffer
	s.Require().NoError(s.dkrPool.Client.StartExec(exec.ID, docker.StartExecOptions{
		Context: ctx, Detach: false, OutputStream: &out, ErrorStream: &out,
	}), "failed to run pkill: %s", out.String())
	time.Sleep(2 * time.Second)
}

// tsRelayerLogLines returns the relayer container's log so far, line by line.
func (s *baseTestSuite) tsRelayerLogLines() []string {
	var buf bytes.Buffer
	_ = s.dkrPool.Client.Logs(docker.LogsOptions{
		Container:    s.tsRelayerResource.Container.ID,
		OutputStream: &buf,
		ErrorStream:  &buf,
		Stdout:       true,
		Stderr:       true,
	})
	return strings.Split(buf.String(), "\n")
}

func (s *baseTestSuite) stopTSRelayer() {
	if s.tsRelayerResource != nil {
		s.T().Log("tearing down ts-relayer...")
		s.Require().NoError(s.dkrPool.Purge(s.tsRelayerResource))
		s.tsRelayerResource = nil
	}
}

func (s *baseTestSuite) executeTSRelayerCommand(ctx context.Context, args []string) []byte {
	tsRelayerBinary := []string{"/bin/with_keyring", "ibc-v2-ts-relayer"}
	cmd := slices.Concat(tsRelayerBinary, args)
	exec, err := s.dkrPool.Client.CreateExec(docker.CreateExecOptions{
		Context:      ctx,
		AttachStdout: true,
		AttachStderr: true,
		Container:    s.tsRelayerResource.Container.ID,
		User:         "root",
		Cmd:          cmd,
	})
	s.Require().NoError(err)

	var out bytes.Buffer
	err = s.dkrPool.Client.StartExec(exec.ID, docker.StartExecOptions{
		Context:      ctx,
		Detach:       false,
		OutputStream: &out,
		ErrorStream:  &out,
	})
	s.Require().NoError(err, "ts-relayer startExec error: %s", out.String())

	for {
		inspectExec, err := s.dkrPool.Client.InspectExec(exec.ID)
		s.Require().NoError(err, "ts-relayer inspectExec error: %s", out.String())
		if !inspectExec.Running {
			if inspectExec.ExitCode != 0 {
				s.T().Logf("ts-relayer cmd '%s' full output:\n%s", strings.Join(cmd, " "), out.String())
				chainDiag := s.collectChainDiagnostics()
				ibcDiag := s.collectIBCDiagnostics()
				s.Require().Equal(0, inspectExec.ExitCode,
					"ts-relayer cmd '%s' failed (exit=%d): %s\n\nchain diagnostics:\n%s\n\nibc diagnostics:\n%s",
					strings.Join(cmd, " "), inspectExec.ExitCode, out.String(), chainDiag, ibcDiag)
			}
			s.Require().Equal(0, inspectExec.ExitCode, "ts-relayer cmd '%s' failed (exit=%d): %s",
				strings.Join(cmd, " "), inspectExec.ExitCode, out.String())
			break
		}
	}
	return out.Bytes()
}

func (s *baseTestSuite) tsRelayerAddMnemonic(chainID string) {
	s.T().Logf("ts-relayer: adding mnemonic for chain %s", chainID)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s.executeTSRelayerCommand(ctx, []string{
		"add-mnemonic",
		"-c", chainID,
		"--mnemonic", relayerMnemonic,
	})
}

func (s *baseTestSuite) tsRelayerAddGasPrice(chainID, gasPrice string) {
	s.T().Logf("ts-relayer: adding gas-price for chain %s", chainID)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s.executeTSRelayerCommand(ctx, []string{
		"add-gas-price",
		"-c", chainID,
		"--gas-adjustment", "2.0",
		gasPrice,
	})
}

func (s *baseTestSuite) tsRelayerAddPath(ibcVersion string) {
	s.T().Logf("ts-relayer: adding IBCv%s path between %s and %s", ibcVersion, s.cfg.providerChainID, s.cfg.consumerChainID)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s.executeTSRelayerCommand(ctx, []string{
		"add-path",
		"-s", s.cfg.providerChainID,
		"-d", s.cfg.consumerChainID,
		"--surl", "http://" + s.providerValRes[0].Container.Name[1:] + ":26657",
		"--durl", "http://" + s.consumerValRes[0].Container.Name[1:] + ":26657",
		"--st", "cosmos",
		"--dt", "cosmos",
		"--ibc-version", ibcVersion,
	})
}

// tsRelayerAddExistingPath registers an IBC v2 path on clients the chains
// already hold: providerClientID on the provider and consumerClientID on the
// consumer, each the other's registered counterparty. The relay process
// adopts the path on its next cycle, once the provider-side client tracks
// the chain id the consumer node reports; it scans the path's packets from
// genesis, so any in-flight backlog is delivered.
func (s *baseTestSuite) tsRelayerAddExistingPath(providerClientID, consumerClientID string) {
	s.T().Logf("ts-relayer: adding IBCv2 path on the existing clients %s (%s) and %s (%s)",
		providerClientID, s.cfg.providerChainID, consumerClientID, s.cfg.consumerChainID)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s.executeTSRelayerCommand(ctx, []string{
		"add-existing-path",
		"-s", s.cfg.providerChainID,
		"-d", s.cfg.consumerChainID,
		"--surl", "http://" + s.providerValRes[0].Container.Name[1:] + ":26657",
		"--durl", "http://" + s.consumerValRes[0].Container.Name[1:] + ":26657",
		"--sclient", providerClientID,
		"--dclient", consumerClientID,
		"--st", "cosmos",
		"--dt", "cosmos",
		"--ibc-version", IBCv2,
	})
}

var ansiEscapeRegex = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func (s *baseTestSuite) tsRelayerDumpPaths() []tsRelayerPath {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out := s.executeTSRelayerCommand(ctx, []string{"dump-paths"})
	cleaned := ansiEscapeRegex.ReplaceAll(out, []byte{})
	jsonStart := bytes.Index(cleaned, []byte("\t["))
	if jsonStart < 0 {
		jsonStart = bytes.Index(cleaned, []byte("\n["))
	}
	jsonStart++
	s.Require().GreaterOrEqual(jsonStart, 1, "no JSON array found in ts-relayer dump-paths output: %s", cleaned)
	var paths []tsRelayerPath
	s.Require().NoError(json.Unmarshal(cleaned[jsonStart:], &paths), "parsing ts-relayer dump-paths: %s", cleaned)
	return paths
}

func (s *baseTestSuite) collectChainDiagnostics() string {
	var sb strings.Builder
	for _, chain := range []struct {
		name string
		res  []*dockertest.Resource
	}{
		{"provider", s.providerValRes},
		{"consumer", s.consumerValRes},
	} {
		for _, r := range chain.res {
			var logBuf bytes.Buffer
			_ = s.dkrPool.Client.Logs(docker.LogsOptions{
				Container:    r.Container.ID,
				OutputStream: &logBuf,
				ErrorStream:  &logBuf,
				Stdout:       true,
				Stderr:       true,
				Tail:         "100",
			})
			sb.WriteString(fmt.Sprintf("=== %s chain (tail 100) ===\n%s\n", chain.name, logBuf.String()))
		}
	}
	return sb.String()
}

func (s *IntegrationTestSuite) collectIBCDiagnosticsLog() {
	chains := []struct {
		name      string
		container *dockertest.Resource
		binary    string
		home      string
	}{
		{"provider", s.providerValRes[0], providerBinary, providerHomePath},
		{"consumer", s.consumerValRes[0], consumerBinary, consumerHomePath},
	}
	for _, c := range chains {
		stdout, _, err := s.dockerExec(c.container.Container.ID, []string{
			c.binary, "query", "ibc", "client", "states", "--home", c.home, "--output", "json",
		})
		if err != nil {
			s.T().Logf("%s ibc client states: ERROR: %v", c.name, err)
		} else {
			s.T().Logf("%s ibc client states: %s", c.name, stdout.String())
		}

		for _, clientID := range []string{"07-tendermint-0", "07-tendermint-1"} {
			stdout2, _, err := s.dockerExec(c.container.Container.ID, []string{
				c.binary, "query", "ibc", "client", "counterparty-info", clientID, "--home", c.home, "--output", "json",
			})
			if err != nil {
				s.T().Logf("%s ibc counterparty %s: ERROR: %v (output: %s)", c.name, clientID, err, stdout2.String())
			} else {
				s.T().Logf("%s ibc counterparty %s: %s", c.name, clientID, stdout2.String())
			}
		}
	}
}

func (s *baseTestSuite) collectIBCDiagnostics() string {
	var sb strings.Builder
	chains := []struct {
		name      string
		container *dockertest.Resource
		binary    string
		home      string
	}{
		{"provider", s.providerValRes[0], providerBinary, providerHomePath},
		{"consumer", s.consumerValRes[0], consumerBinary, consumerHomePath},
	}
	for _, c := range chains {
		stdout, _, err := s.dockerExec(c.container.Container.ID, []string{
			c.binary, "query", "ibc", "client", "states", "--home", c.home, "--output", "json",
		})
		if err != nil {
			sb.WriteString(fmt.Sprintf("=== %s ibc client states: ERROR: %v ===\n", c.name, err))
		} else {
			sb.WriteString(fmt.Sprintf("=== %s ibc client states ===\n%s\n", c.name, stdout.String()))
		}

		stdout2, _, err := s.dockerExec(c.container.Container.ID, []string{
			c.binary, "query", "ibc", "client", "counterparty-info", "07-tendermint-1", "--home", c.home, "--output", "json",
		})
		if err != nil {
			sb.WriteString(fmt.Sprintf("=== %s ibc counterparty 07-tendermint-1: ERROR: %v (output: %s) ===\n", c.name, err, stdout2.String()))
		} else {
			sb.WriteString(fmt.Sprintf("=== %s ibc counterparty 07-tendermint-1 ===\n%s\n", c.name, stdout2.String()))
		}
	}
	return sb.String()
}
