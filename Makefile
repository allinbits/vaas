# command to run dependency utilities. The modfile path is absolute so the
# targets that step into the app module keep resolving it.
rundep=go run -modfile $(CURDIR)/devdeps/go.mod

###############################################################################
###                               Build & Test                              ###
###############################################################################

build:
	go build ./...

# app/ is a separate Go module, so ./... in the root module does not reach it
test:
	go test -timeout=25m -v $(shell go list ./... | grep -v 'github.com/allinbits/vaas/tests/e2e')
	cd app && go test -timeout=25m -v ./...

# The e2e suite and the apps are their own Go modules, so a run from the root
# never sees them: each is linted from its own directory against the root
# config, test files included, as the root module's own are.
lint_cmd=$(rundep) github.com/golangci/golangci-lint/cmd/golangci-lint
lint_e2e_cmd=cd tests/e2e && $(lint_cmd) run --config $(CURDIR)/.golangci.yml --tests=true
lint_app_cmd=cd app && $(lint_cmd) run --config $(CURDIR)/.golangci.yml --tests=true
lint_forge_cmd=cd tests/e2e/forge && $(lint_cmd) run --config $(CURDIR)/.golangci.yml --tests=true
lint_fix_flags=--fix --out-format=tab --issues-exit-code=0

lint: lint-e2e lint-app lint-forge check-forge-replaces
	$(lint_cmd) run ./...

lint-e2e:
	$(lint_e2e_cmd) ./...

lint-app:
	$(lint_app_cmd) ./...

# The e2e forge (tests/e2e/forge) is a module of its own, nested in tests/e2e.
lint-forge:
	$(lint_forge_cmd) ./...

# The forge builds the reference consumer app under its own go.mod, so its
# replace directives decide which atomone-sdk, cometbft and the rest the
# forged node runs. They must be app/go.mod's, apart from the local paths to
# this repository's modules.
go_mod_replaces=awk '!/^[[:space:]]*\/\// && /=>/ { sub(/[[:space:]]*\/\/.*/, ""); sub(/^[[:space:]]*replace[[:space:]]+/, ""); $$1 = $$1; if ($$1 !~ /^github\.com\/allinbits\/vaas/) print }'

check-forge-replaces:
	@app=$$($(go_mod_replaces) app/go.mod | sort); \
	forge=$$($(go_mod_replaces) tests/e2e/forge/go.mod | sort); \
	if [ "$$app" != "$$forge" ]; then \
		echo "tests/e2e/forge/go.mod's replace directives differ from app/go.mod's."; \
		echo "app/go.mod:"; echo "$$app"; \
		echo "tests/e2e/forge/go.mod:"; echo "$$forge"; \
		exit 1; \
	fi

lint-fix:
	$(lint_cmd) run $(lint_fix_flags) ./...
	$(lint_e2e_cmd) $(lint_fix_flags) ./...
	$(lint_app_cmd) $(lint_fix_flags) ./...
	$(lint_forge_cmd) $(lint_fix_flags) ./...

vulncheck:
	$(rundep) golang.org/x/vuln/cmd/govulncheck ./...
	cd app && $(rundep) golang.org/x/vuln/cmd/govulncheck ./...

mocks-gen:
	$(rundep) go.uber.org/mock/mockgen -package=keeper -destination=testutil/keeper/mocks.go -source=x/vaas/types/expected_keepers.go

# Run `go mod tidy` across every module in the workspace (root, app, devdeps, tests/e2e, tests/e2e/forge).
tidy:
	@bash ./scripts/go-mod-tidy-all.sh

.PHONY: build test lint lint-fix vulncheck mocks-gen tidy

###############################################################################
###                                Protobuf                                 ###
###############################################################################

containerProtoVer=0.14.0
containerProtoImage=ghcr.io/cosmos/proto-builder:$(containerProtoVer)
protoImage=docker run --rm -v $(CURDIR):/workspace --workdir /workspace $(containerProtoImage)

proto-gen:
	$(protoImage) sh ./scripts/protocgen.sh

proto-format:
	$(protoImage) find ./ -name "*.proto" -exec clang-format -i {} \;

proto-lint:
	$(protoImage) buf lint --error-format=json

proto-update-deps:
	$(protoImage) buf mod update proto/

.PHONY: proto-gen proto-format proto-lint proto-update-deps

###############################################################################
###                                  Apps                                   ###
###############################################################################
BUILDDIR ?= $(CURDIR)/build
provider_home=~/.provider-localnet
providerd=./build/provider --home $(provider_home)

# Version information linked into both binaries (`provider version --long`).
VERSION ?= $(shell git describe --tags --always --dirty)
COMMIT ?= $(shell git rev-parse HEAD)

# MIN_VOTING_PERIOD lowers the governance voting-period floor that atomone-sdk
# links into the binary (504h). Empty keeps the floor; a network whose voting
# period is below it must build with the variable set, for example
# `make build-apps MIN_VOTING_PERIOD=30s` (see app/README.md).
MIN_VOTING_PERIOD ?=

ldflags = -X github.com/cosmos/cosmos-sdk/version.Name=vaas \
	-X github.com/cosmos/cosmos-sdk/version.Version=$(VERSION) \
	-X github.com/cosmos/cosmos-sdk/version.Commit=$(COMMIT) \
	$(if $(MIN_VOTING_PERIOD),-X github.com/cosmos/cosmos-sdk/x/gov/types/v1.MinVotingPeriod=$(MIN_VOTING_PERIOD))

apps := provider consumer
BUILD_TARGETS := build-apps install-apps
build-apps: BUILD_ARGS=-o $(BUILDDIR)/

# One go invocation per binary, so each carries its own version.AppName.
$(BUILD_TARGETS): go.sum $(BUILDDIR)/
	@for app in $(apps); do \
		(cd app && go $(patsubst %-apps,%,$@) -mod=readonly $(BUILD_ARGS) \
			-ldflags "$(ldflags) -X github.com/cosmos/cosmos-sdk/version.AppName=$$app" ./cmd/$$app) || exit 1; \
	done

$(BUILDDIR)/:
	mkdir -p $(BUILDDIR)/

.PHONY: build-apps install-apps provider-start

# The localnet runs governance with a 300s voting period, below the floor
# atomone-sdk links into the binary, so its builds lower the floor to match.
provider-start localnet-start: MIN_VOTING_PERIOD = 300s

provider-start: build-apps
	rm -rf $(provider_home)
	$(providerd) init localnet --default-denom uatone --chain-id provider-localnet
	$(providerd) config set client chain-id provider-localnet
	$(providerd) config set client keyring-backend test
	$(providerd) keys add val
	$(providerd) genesis add-genesis-account val 1000000000000uatone,1000000000000uphoton
	$(providerd) keys add user
	$(providerd) genesis add-genesis-account user 1000000000uatone
	# Fund the IBC relayer account so it can pay fees to create the client on the provider
	@chmod +x ./scripts/add-relayer-key.sh
	@./scripts/add-relayer-key.sh ./build/provider $(provider_home)
	$(providerd) genesis add-genesis-account relayer 1000000000uatone
	@./scripts/add-owner-key.sh ./build/provider $(provider_home)
	$(providerd) genesis add-genesis-account owner 100000000uatone
	$(providerd) genesis gentx val 1000000000uatone
	$(providerd) genesis collect-gentxs

	# Set validator gas prices
	sed -i.bak 's#^minimum-gas-prices = .*#minimum-gas-prices = "0.01uatone,0.01uphoton"#g' $(provider_home)/config/app.toml
	# Bind the RPC to all interfaces so the containerized ts-relayer can reach it
	sed -i.bak 's#tcp://127.0.0.1:26657#tcp://0.0.0.0:26657#g' $(provider_home)/config/config.toml
	# enable REST API
	$(providerd) config set app api.enable true
	# Governance with a 300s voting period. The gov fields atomone-sdk bounds
	# by the voting period move with it: quorum_timeout stays below it,
	# max_voting_period_extension and both deposit throttlers' update_period
	# stay at most equal to it (see app/README.md).
	jq '.app_state.gov.params |= (.voting_period = "300s" | .quorum_timeout = "0s" | .max_voting_period_extension = "300s" | .min_deposit_throttler.update_period = "300s" | .min_initial_deposit_throttler.update_period = "300s")' $(provider_home)/config/genesis.json > /tmp/gen
	mv /tmp/gen $(provider_home)/config/genesis.json

	# Decrease number of blocks per epoch (VAAS provider VSC packets)
	jq '.app_state.vaasprovider.params.blocks_per_epoch = "10"' $(provider_home)/config/genesis.json > /tmp/gen
	mv /tmp/gen $(provider_home)/config/genesis.json
	# Price the consensus key rotation fee in the bond denom: init writes it in
	# "stake" whatever --default-denom says, since atomone-sdk's x/staking fixes
	# its default fee at package init, before the flag renames the denom, and
	# a rotation then fails to fund the community pool from an account that
	# holds none.
	jq '.app_state.staking.params.key_rotation_fee = {"denom": "uatone", "amount": "1000000"}' $(provider_home)/config/genesis.json > /tmp/gen
	mv /tmp/gen $(provider_home)/config/genesis.json

	$(providerd) start

consumer_home=~/.consumer-localnet
consumerd=./build/consumer --home $(consumer_home)

# Initialize consumer chain directory (no gentx - validators come from provider)
consumer-init: build-apps
	rm -rf $(consumer_home)
	$(consumerd) init localnet --default-denom uatone --chain-id consumer-localnet
	$(consumerd) config set client chain-id consumer-localnet
	$(consumerd) config set client keyring-backend test
	$(consumerd) keys add user
	@chmod +x ./scripts/add-relayer-key.sh
	@./scripts/add-relayer-key.sh ./build/consumer $(consumer_home)
	@chmod +x ./scripts/add-owner-key.sh
	@./scripts/add-owner-key.sh ./build/consumer $(consumer_home)
	$(consumerd) genesis add-genesis-account user 1000000000uatone
	$(consumerd) genesis add-genesis-account relayer 100000000uatone
	$(consumerd) genesis add-genesis-account owner 100000000uatone
	# Set gas prices
	sed -i.bak 's#^minimum-gas-prices = .*#minimum-gas-prices = "0.01uatone,0.01uphoton"#g' $(consumer_home)/config/app.toml
	# Use different ports to avoid conflicts with provider. Bind the RPC to
	# 0.0.0.0 (not just loopback) so the containerized ts-relayer can dial it
	# via host.docker.internal.
	sed -i.bak 's#tcp://127.0.0.1:26657#tcp://0.0.0.0:26667#g' $(consumer_home)/config/config.toml
	sed -i.bak 's#tcp://0.0.0.0:26656#tcp://0.0.0.0:26666#g' $(consumer_home)/config/config.toml
	sed -i.bak 's#tcp://127.0.0.1:26658#tcp://127.0.0.1:26668#g' $(consumer_home)/config/config.toml
	sed -i.bak 's#tcp://localhost:26657#tcp://localhost:26667#g' $(consumer_home)/config/client.toml
	sed -i.bak 's#localhost:9090#localhost:9092#g' $(consumer_home)/config/app.toml
	sed -i.bak 's#localhost:1317#localhost:1318#g' $(consumer_home)/config/app.toml
	sed -i.bak 's#localhost:6060#localhost:6062#g' $(consumer_home)/config/config.toml
	@echo "Consumer initialized. Now run 'make consumer-create' on provider to register the consumer chain."

# Create consumer chain on the provider (run after provider is started)
consumer-create:
	@echo "Creating consumer chain on provider..."
	@mkdir -p /tmp/vaas-test
	@echo '{"chain_id": "consumer-localnet", "metadata": {"name": "consumer", "description": "test consumer chain", "metadata": "{}"}, "initialization_parameters": {"initial_height": {"revision_number": 0, "revision_height": 1}, "genesis_hash": "", "binary_hash": "", "spawn_time": "2024-01-01T00:00:00Z", "unbonding_period": 1728000000000000, "vaas_timeout_period": 3600000000000, "safe_mode_threshold": 10800000000000, "historical_entries": 10000}}' > /tmp/vaas-test/create_consumer.json
	# Submitted by the owner key (HD index 1 of the shared mnemonic, present on
	# both chains): the submitter becomes the consumer's owner, and the owner
	# also pins the provider client on the consumer side. A dedicated key,
	# because the relayer key's sequence is busy with the relayer's own txs.
	$(providerd) tx vaasprovider create-consumer /tmp/vaas-test/create_consumer.json --from owner --gas auto --gas-adjustment 1.5 --fees 10000uatone -y
	@echo "Consumer chain created. Wait for spawn time, then run 'make consumer-genesis' to fetch the genesis."

# Fetch consumer genesis from provider and patch local genesis (consumer-id defaults to "0")
CONSUMER_ID ?= 0
consumer-genesis:
	@echo "Fetching consumer genesis for consumer-id $(CONSUMER_ID)..."
	$(providerd) query vaasprovider consumer-genesis $(CONSUMER_ID) -o json > /tmp/vaas-test/consumer_genesis.json
	@echo "Patching consumer genesis.json with provider data..."
	jq --slurpfile cg /tmp/vaas-test/consumer_genesis.json '.app_state.vaasconsumer = $$cg[0]' $(consumer_home)/config/genesis.json > /tmp/gen
	mv /tmp/gen $(consumer_home)/config/genesis.json
	@echo "Consumer genesis patched. Run 'make consumer-run' to start the consumer."

# Copy validator key from provider to consumer (required for consumer to produce blocks)
consumer-copy-val-key:
	@echo "Copying validator key from provider to consumer..."
	cp $(provider_home)/config/priv_validator_key.json $(consumer_home)/config/priv_validator_key.json
	cp $(provider_home)/config/node_key.json $(consumer_home)/config/node_key.json
	@echo "Validator key copied. Consumer will now use provider's validator."

# Start consumer chain (after genesis is patched)
consumer-run: consumer-copy-val-key
	$(consumerd) start

# Full consumer setup flow (requires provider to be running)
consumer-start: consumer-init consumer-create
	@echo "Waiting for consumer chain to be registered on provider..."
	@for i in 1 2 3 4 5 6 7 8 9 10; do \
		if $(providerd) query vaasprovider consumer-genesis 0 -o json > /dev/null 2>&1; then \
			echo "Consumer chain registered!"; \
			break; \
		fi; \
		echo "Attempt $$i: Consumer not ready yet, waiting 3 seconds..."; \
		sleep 3; \
	done
	$(MAKE) consumer-genesis CONSUMER_ID=0
	$(MAKE) consumer-run

# Fund a consumer's fee pool so the provider can collect its per-block fees and
# the consumer stays out of debt. The fee denom is uphoton (fixed at module
# wiring); FEE_POOL_AMOUNT must clear the min-deposit floor
# (fees_per_block_amount x min_deposit_blocks). Run after the consumer exists,
# e.g. make provider-fund-consumer-fee-pool CONSUMER_ID=0; localnet-start runs
# it once the clients are declared.
FEE_POOL_AMOUNT ?= 100000000uphoton
provider-fund-consumer-fee-pool:
	$(providerd) tx vaasprovider fund-consumer-fee-pool $(CONSUMER_ID) $(FEE_POOL_AMOUNT) \
		--from val --keyring-backend test --chain-id provider-localnet \
		--gas auto --gas-adjustment 1.5 --fees 10000uatone -y

.PHONY: consumer-init consumer-create consumer-genesis consumer-copy-val-key consumer-run consumer-start provider-fund-consumer-fee-pool

###############################################################################
###                               TS Relayer                                ###
###############################################################################

TS_RELAYER ?= ghcr.io/allinbits/ibc-v2-ts-relayer:latest

ts-relayer-start:
	@echo "Starting ts-relayer..."
	@docker rm -f vaas-ts-relayer 2>/dev/null || true
	@docker run -d --name vaas-ts-relayer \
		--add-host=host.docker.internal:host-gateway \
		--cap-add IPC_LOCK \
		$(TS_RELAYER)
	@sleep 3
	@echo "Configuring ts-relayer..."
	@docker exec vaas-ts-relayer /bin/with_keyring ibc-v2-ts-relayer add-mnemonic \
		-c provider-localnet \
		--mnemonic "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon art"
	@docker exec vaas-ts-relayer /bin/with_keyring ibc-v2-ts-relayer add-mnemonic \
		-c consumer-localnet \
		--mnemonic "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon art"
	@docker exec vaas-ts-relayer /bin/with_keyring ibc-v2-ts-relayer add-gas-price \
		-c provider-localnet --gas-adjustment 2.0 0.025uatone
	@docker exec vaas-ts-relayer /bin/with_keyring ibc-v2-ts-relayer add-gas-price \
		-c consumer-localnet --gas-adjustment 2.0 0.025uatone
	@echo "Creating IBC v2 path..."
	@docker exec vaas-ts-relayer /bin/with_keyring ibc-v2-ts-relayer add-path \
		-s provider-localnet \
		-d consumer-localnet \
		--surl http://host.docker.internal:26657 \
		--durl http://host.docker.internal:26667 \
		--ibc-version 2
	@echo "ts-relayer configured and running (log: /tmp/vaas-ts-relayer.log)"

ts-relayer-stop:
	@echo "Stopping ts-relayer..."
	-@docker rm -f vaas-ts-relayer 2>/dev/null || true

.PHONY: ts-relayer-start ts-relayer-stop



###############################################################################
###                              Full Localnet                              ###
###############################################################################

# Clean all localnet data and stop running processes
localnet-clean:
	@echo "Stopping running processes..."
	-@pkill -f "provider.*start" 2>/dev/null || true
	-@pkill -f "consumer.*start" 2>/dev/null || true
	@$(MAKE) ts-relayer-stop
	@sleep 2
	rm -rf $(provider_home) $(consumer_home)
	rm -f /tmp/vaas-provider.log /tmp/vaas-consumer.log /tmp/vaas-ts-relayer.log
	rm -rf /tmp/vaas-test
	@echo "Localnet data cleaned"

# Start the full localnet: provider, consumer, and ts-relayer
localnet-start: build-apps
	@echo "=== Starting VAAS Localnet ==="
	@echo ""
	@echo "Step 1/5: Starting provider chain in background..."
	@$(MAKE) provider-start > /tmp/vaas-provider.log 2>&1 &
	@echo "  Waiting for provider to produce blocks..."
	@for i in $$(seq 1 60); do \
		HEIGHT=$$(curl -sf http://localhost:26657/status 2>/dev/null | sed -n 's/.*"latest_block_height":"\([0-9]*\)".*/\1/p'); \
		if [ -n "$$HEIGHT" ] && [ "$$HEIGHT" -gt 0 ] 2>/dev/null; then \
			echo "  Provider is producing blocks (height $$HEIGHT, after $$((i*2))s)"; \
			break; \
		fi; \
		if [ $$i -eq 60 ]; then \
			echo "  ERROR: Provider failed to produce blocks within 120s. Check /tmp/vaas-provider.log"; \
			exit 1; \
		fi; \
		sleep 2; \
	done
	@echo ""
	@echo "Step 2/5: Starting consumer chain in background..."
	@$(MAKE) consumer-start > /tmp/vaas-consumer.log 2>&1 &
	@echo "  Waiting for consumer to produce blocks..."
	@for i in $$(seq 1 90); do \
		HEIGHT=$$(curl -sf http://localhost:26667/status 2>/dev/null | sed -n 's/.*"latest_block_height":"\([0-9]*\)".*/\1/p'); \
		if [ -n "$$HEIGHT" ] && [ "$$HEIGHT" -gt 0 ] 2>/dev/null; then \
			echo "  Consumer is producing blocks (height $$HEIGHT, after $$((i*2))s)"; \
			break; \
		fi; \
		if [ $$i -eq 90 ]; then \
			echo "  ERROR: Consumer failed to produce blocks within 180s. Check /tmp/vaas-consumer.log"; \
			exit 1; \
		fi; \
		sleep 2; \
	done
	@echo ""
	@echo "Step 3/5: Starting ts-relayer..."
	@$(MAKE) ts-relayer-start > /tmp/vaas-ts-relayer.log 2>&1
	@echo ""
	@echo "Step 3b/5: Declaring the relayer-created IBC clients (owner, both chains)..."
	@$(MAKE) localnet-declare-clients
	@echo ""
	@echo "Step 4/5: Funding the consumer fee pool..."
	@$(MAKE) provider-fund-consumer-fee-pool CONSUMER_ID=0 > /dev/null
	@echo "  Fee pool funded with $(FEE_POOL_AMOUNT) from val; the next epoch collection clears the debt flagged while the pool was empty."
	@echo ""
	@echo "Step 5/5: Triggering valset change to send the first VSC packet..."
	@VALOPER=$$($(providerd) keys show val --bech val -a 2> /dev/null); \
	$(providerd) tx staking delegate $$VALOPER 1000000uatone --from user --fees 5000uatone -y > /dev/null 2>&1
	@echo "  Delegation sent; the VSC packet goes out at the next epoch boundary. Checking the consumer reports its provider client..."
	@for i in $$(seq 1 60); do \
		if $(consumerd) query vaasconsumer provider-info --node tcp://localhost:26667 > /dev/null 2>&1; then \
			echo "  Consumer reports its provider client (after $$((i*2))s)"; \
			break; \
		fi; \
		if [ $$i -eq 60 ]; then \
			echo "  WARNING: the consumer did not report its provider client within 120s; check /tmp/vaas-consumer.log"; \
			break; \
		fi; \
		sleep 2; \
	done
	@echo ""
	@echo "=== VAAS Localnet is running! ==="
	@echo ""
	@echo "  Provider: http://localhost:26657 (log: /tmp/vaas-provider.log)"
	@echo "  Consumer: http://localhost:26667 (log: /tmp/vaas-consumer.log)"
	@echo "  Relayer:  ts-relayer container   (log: /tmp/vaas-ts-relayer.log)"
	@echo ""
	@echo "  To stop: make localnet-clean"

# Declare the relayer-created IBC clients on both chains (owner-signed, once).
# The provider learns its consumer client via update-consumer, the consumer
# pins its provider client via set-provider-client. Until the provider-side
# declaration lands, VSC packets stay queued on the provider; until the
# consumer's pin lands, the consumer rejects every packet that arrives.
localnet-declare-clients:
	@echo "  Waiting for the relayer-created clients..."
	@for i in $$(seq 1 60); do \
		PCID=$$($(providerd) query ibc client states -o json 2>/dev/null | jq -r '.client_states[] | select(.client_state.chain_id == "consumer-localnet") | .client_id' | head -1); \
		CCID=$$($(consumerd) query ibc client states --node tcp://localhost:26667 -o json 2>/dev/null | jq -r '.client_states[] | select(.client_state.chain_id == "provider-localnet") | .client_id' | head -1); \
		if [ -n "$$PCID" ] && [ -n "$$CCID" ]; then \
			echo "  provider->consumer client: $$PCID ; consumer->provider client: $$CCID"; \
			echo "{\"consumer_id\": 0, \"client_id\": \"$$PCID\"}" > /tmp/vaas-test/declare_client.json; \
			$(providerd) tx vaasprovider update-consumer /tmp/vaas-test/declare_client.json --from owner --gas auto --gas-adjustment 1.5 --fees 10000uatone -y > /dev/null; \
			sleep 3; \
			$(consumerd) tx vaasconsumer set-provider-client $$CCID --node tcp://localhost:26667 --from owner --gas auto --gas-adjustment 1.5 --fees 10000uatone -y > /dev/null; \
			sleep 3; \
			break; \
		fi; \
		if [ $$i -eq 60 ]; then echo "  ERROR: relayer-created clients did not appear within 120s"; exit 1; fi; \
		sleep 2; \
	done

.PHONY: localnet-clean localnet-start localnet-declare-clients

###############################################################################
###                            Docker E2E Tests                             ###
###############################################################################

# Build the chain Docker image (provider + consumer binaries)
docker-build-debug:
	@echo "Building VAAS e2e chain image..."
	docker build -t cosmos/vaas-e2e -f tests/e2e/docker/e2e.Dockerfile .

# Build all Docker images needed for e2e tests
docker-build-all: docker-build-debug

# Run every e2e suite but the byzantine-consumer one, one at a time, each
# through test-e2e-suite and under its timeout. The suites are the top-level
# Test*Suite functions; a failed one does not stop the others, and the run
# fails if any did. The byzantine-consumer suite needs the forge image, which
# this target does not build: it runs only through test-e2e-forge.
test-e2e:
	@suites=$$(cd tests/e2e && go test -list '^Test.*Suite$$' ./... | grep '^Test' | grep -vx '$(forge_suite)') || \
		{ echo "no e2e suite found in tests/e2e"; exit 1; }; \
	failed=""; \
	for suite in $$suites; do \
		$(MAKE) --no-print-directory test-e2e-suite SUITE=$$suite || failed="$$failed $$suite"; \
	done; \
	if [ -n "$$failed" ]; then echo "failed e2e suites:$$failed"; exit 1; fi

# Run one e2e suite by its top-level test name, as CI does per job:
#   make test-e2e-suite SUITE=TestLivenessIntegrationTestSuite
test-e2e-suite: require-suite docker-build-all
	@echo "Running e2e suite $(SUITE)..."
	cd tests/e2e && go test -timeout=60m -v -run '^$(SUITE)$$' ./... --count=1

# go test exits 0 when -run matches no test, so an empty, misspelled or
# missing SUITE would pass without running anything; refuse it before
# building anything.
require-suite:
	$(if $(SUITE),,$(error SUITE is required, e.g. make test-e2e-suite SUITE=TestIntegrationTestSuite))
	@cd tests/e2e && go test -list '^$(SUITE)$$' ./... | grep -qx '$(SUITE)' || \
		{ echo "no e2e suite named $(SUITE) in tests/e2e"; exit 1; }

# Every e2e suite needs a job in the CI workflow's e2e matrix, or CI never
# runs it; the byzantine-consumer suite runs in the forge workflow instead.
check-e2e-matrix:
	@suites=$$(sed -n 's/^func \(Test[A-Za-z0-9_]*Suite\)(t \*testing\.T).*/\1/p' tests/e2e/*_test.go | grep -vx '$(forge_suite)'); \
	if [ -z "$$suites" ]; then echo "no e2e suite found in tests/e2e"; exit 1; fi; \
	missing=""; \
	for suite in $$suites; do \
		grep -Eq "^[[:space:]]+- $$suite$$" .github/workflows/ci.yml || missing="$$missing $$suite"; \
	done; \
	if [ -n "$$missing" ]; then echo "e2e suites missing from the e2e matrix in .github/workflows/ci.yml:$$missing"; exit 1; fi

# The byzantine-consumer suite runs a deliberately lying consumer node built
# only into its own image (see tests/e2e/forge); only its workflow builds it.
forge_suite=TestByzantineConsumerIntegrationTestSuite

docker-build-forge: docker-build-all
	@echo "Building VAAS e2e forge image..."
	docker build -t cosmos/vaas-e2e-forge -f tests/e2e/forge/Dockerfile .

test-e2e-forge: docker-build-forge
	@echo "Running the byzantine-consumer e2e suite..."
	cd tests/e2e && go test -timeout=60m -v -run '^$(forge_suite)$$' ./... --count=1

.PHONY: docker-build-debug docker-build-all test-e2e test-e2e-suite require-suite check-e2e-matrix docker-build-forge test-e2e-forge check-forge-replaces
