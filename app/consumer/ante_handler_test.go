package app_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"

	dbm "github.com/cosmos/cosmos-db"
	ibctransfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	clientv2types "github.com/cosmos/ibc-go/v10/modules/core/02-client/v2/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	commitmenttypes "github.com/cosmos/ibc-go/v10/modules/core/23-commitment/types"
	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"
	ibctypes "github.com/cosmos/ibc-go/v10/modules/core/types"
	ibctmtypes "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"

	"github.com/cosmos/cosmos-sdk/baseapp"
	clienttx "github.com/cosmos/cosmos-sdk/client/tx"
	"github.com/cosmos/cosmos-sdk/codec"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	signingtypes "github.com/cosmos/cosmos-sdk/types/tx/signing"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"

	consumerapp "github.com/allinbits/vaas/app/consumer"
	consumerante "github.com/allinbits/vaas/x/vaas/consumer/ante"
	consumertypes "github.com/allinbits/vaas/x/vaas/consumer/types"
	vaastypes "github.com/allinbits/vaas/x/vaas/types"
)

const (
	anteTestChainID  = "vaas-consumer-ante-test"
	providerClientID = "07-tendermint-0"
)

type testAppOptions map[string]any

func (o testAppOptions) Get(key string) any { return o[key] }

// setupAnteTestApp builds the reference consumer app on an in-memory database
// and runs it through InitChain, one finalized block, and a commit, so the
// ante chain sees the same committed module state (auth params, bank send
// config, consumer params) a live node has. The consumer module is
// initialized from an enabled restart genesis carrying one validator and the
// pinned provider client, the state a launched consumer runs with, with the
// photon-only fee policy set as the chain would set it: through the
// photon_fees_enabled consumer param.
func setupAnteTestApp(t *testing.T, photonFees bool) *consumerapp.App {
	t.Helper()
	return setupAnteTestAppPinning(t, photonFees, providerClientID)
}

// setupUnpinnedAnteTestApp is setupAnteTestApp for a chain still in
// bootstrap: the relayer-created provider client exists in the IBC store, but
// the restart genesis pins none, as the export of a chain that had not been
// pinned yet carries.
func setupUnpinnedAnteTestApp(t *testing.T, photonFees bool) *consumerapp.App {
	t.Helper()
	return setupAnteTestAppPinning(t, photonFees, "")
}

// setupAnteTestAppPinning builds the app of setupAnteTestApp with pinnedClient
// as the restart genesis's provider client id, empty for none.
func setupAnteTestAppPinning(t *testing.T, photonFees bool, pinnedClient string) *consumerapp.App {
	t.Helper()

	db := dbm.NewMemDB()
	appOpts := testAppOptions{"home": t.TempDir()}
	capp := consumerapp.New(log.NewNopLogger(), db, nil, true, appOpts, baseapp.SetChainID(anteTestChainID))

	genesisState := consumerapp.ModuleBasics.DefaultGenesis(capp.AppCodec())
	genesisTime := time.Unix(1_850_000_000, 0).UTC()

	valPubKey, err := cryptocodec.ToCmtProtoPublicKey(ed25519.GenPrivKey().PubKey())
	require.NoError(t, err)
	params := vaastypes.DefaultConsumerParams()
	params.PhotonFeesEnabled = photonFees
	consumerGenesis := consumertypes.NewRestartGenesisState(
		pinnedClient,
		[]abci.ValidatorUpdate{{PubKey: valPubKey, Power: 100}},
		params,
	)
	genesisState[consumertypes.ModuleName] = capp.AppCodec().MustMarshalJSON(consumerGenesis)
	genesisState[ibcexported.ModuleName] = pinnedProviderClientGenesis(capp.AppCodec(), genesisTime)

	stateBytes, err := json.Marshal(genesisState)
	require.NoError(t, err)

	_, err = capp.InitChain(&abci.RequestInitChain{
		ChainId:         anteTestChainID,
		Time:            genesisTime,
		ConsensusParams: simtestutil.DefaultConsensusParams,
		AppStateBytes:   stateBytes,
		InitialHeight:   1,
	})
	require.NoError(t, err)

	_, err = capp.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 1, Time: genesisTime})
	require.NoError(t, err)
	_, err = capp.Commit()
	require.NoError(t, err)

	return capp
}

// pinnedProviderClientGenesis is the ibc genesis fragment carrying the
// provider client the consumer's restart genesis pins. A restart genesis
// naming a client absent from the IBC client store is refused at InitChain,
// exactly as it would be on a node whose VAAS and IBC fragments came from
// different exports, so the pinned client has to exist here. One consensus
// state is enough: the ante chain never verifies anything against it.
func pinnedProviderClientGenesis(cdc codec.Codec, genesisTime time.Time) json.RawMessage {
	clientState := ibctmtypes.NewClientState(
		"provider", ibctmtypes.DefaultTrustLevel,
		14*24*time.Hour, 21*24*time.Hour, 10*time.Second,
		clienttypes.NewHeight(0, 1), commitmenttypes.GetSDKSpecs(),
		[]string{"upgrade", "upgradedIBCState"},
	)
	consensusState := ibctmtypes.NewConsensusState(
		genesisTime, commitmenttypes.NewMerkleRoot([]byte("provider-app-hash")), bytes.Repeat([]byte{1}, 32),
	)
	ibcGenesis := ibctypes.DefaultGenesisState()
	ibcGenesis.ClientGenesis.Clients = []clienttypes.IdentifiedClientState{
		clienttypes.NewIdentifiedClientState(providerClientID, clientState),
	}
	ibcGenesis.ClientGenesis.ClientsConsensus = clienttypes.ClientsConsensusStates{
		clienttypes.NewClientConsensusStates(providerClientID, []clienttypes.ConsensusStateWithHeight{
			clienttypes.NewConsensusStateWithHeight(clientState.LatestHeight, consensusState),
		}),
	}
	ibcGenesis.ClientGenesis.NextClientSequence = 1
	return cdc.MustMarshalJSON(ibcGenesis)
}

// anteTestContext branches a fresh, isolated context off the app's committed
// state, so each test case sees genesis-initialized module state plus only its
// own writes.
func anteTestContext(capp *consumerapp.App) sdk.Context {
	header := cmtproto.Header{
		ChainID: anteTestChainID,
		Height:  2,
		Time:    time.Unix(1_850_000_100, 0).UTC(),
	}
	ctx, _ := capp.NewUncachedContext(false, header).CacheContext()
	return ctx
}

// fundedSigner creates an on-chain account for a fresh key and mints it funds
// through the transfer module account -- the same module that mints real IBC
// vouchers -- so fee deduction can succeed for accepted transactions.
func fundedSigner(t *testing.T, capp *consumerapp.App, ctx sdk.Context, funds sdk.Coins) (cryptotypes.PrivKey, sdk.AccAddress) {
	t.Helper()

	priv := secp256k1.GenPrivKey()
	addr := sdk.AccAddress(priv.PubKey().Address())
	acc := capp.AccountKeeper.NewAccountWithAddress(ctx, addr)
	capp.AccountKeeper.SetAccount(ctx, acc)

	if !funds.IsZero() {
		require.NoError(t, capp.BankKeeper.MintCoins(ctx, ibctransfertypes.ModuleName, funds))
		require.NoError(t, capp.BankKeeper.SendCoinsFromModuleToAccount(ctx, ibctransfertypes.ModuleName, addr, funds))
	}
	return priv, addr
}

// signedBankSendTx builds a properly signed bank-send transaction with the
// given fee, exercising the full ante chain including signature verification.
func signedBankSendTx(t *testing.T, capp *consumerapp.App, ctx sdk.Context, priv cryptotypes.PrivKey, addr sdk.AccAddress, fee sdk.Coins) sdk.Tx {
	t.Helper()
	return signedTx(t, capp, ctx, priv, addr, fee, bankSendMsg(addr))
}

// bankSendMsg is the user message the ante tests carry: a self-send of one
// unit, enough to reach the fee decorators as ordinary user traffic.
func bankSendMsg(addr sdk.AccAddress) sdk.Msg {
	return &banktypes.MsgSend{
		FromAddress: addr.String(),
		ToAddress:   addr.String(),
		Amount:      sdk.NewCoins(sdk.NewInt64Coin("stake", 1)),
	}
}

// anteTestGasLimit is the gas limit every signed test transaction declares; a
// fee floor expressed per gas unit prices a transaction against it.
const anteTestGasLimit = 300000

// signedTx builds a properly signed transaction carrying the given messages
// and fee under anteTestGasLimit, exercising the full ante chain including
// signature verification.
func signedTx(t *testing.T, capp *consumerapp.App, ctx sdk.Context, priv cryptotypes.PrivKey, addr sdk.AccAddress, fee sdk.Coins, msgs ...sdk.Msg) sdk.Tx {
	t.Helper()

	txConfig := capp.TxConfig()
	txBuilder := txConfig.NewTxBuilder()
	require.NoError(t, txBuilder.SetMsgs(msgs...))
	txBuilder.SetFeeAmount(fee)
	txBuilder.SetGasLimit(anteTestGasLimit)

	acc := capp.AccountKeeper.GetAccount(ctx, addr)
	require.NotNil(t, acc)

	// Round one populates the signer info the sign bytes depend on; round two
	// stores the actual signature.
	sigV2 := signingtypes.SignatureV2{
		PubKey: priv.PubKey(),
		Data: &signingtypes.SingleSignatureData{
			SignMode: signingtypes.SignMode_SIGN_MODE_DIRECT,
		},
		Sequence: acc.GetSequence(),
	}
	require.NoError(t, txBuilder.SetSignatures(sigV2))

	signerData := authsigning.SignerData{
		ChainID:       anteTestChainID,
		AccountNumber: acc.GetAccountNumber(),
		Sequence:      acc.GetSequence(),
		PubKey:        priv.PubKey(),
		Address:       addr.String(),
	}
	sigV2, err := clienttx.SignWithPrivKey(
		ctx, signingtypes.SignMode_SIGN_MODE_DIRECT, signerData, txBuilder, priv, txConfig, acc.GetSequence(),
	)
	require.NoError(t, err)
	require.NoError(t, txBuilder.SetSignatures(sigV2))

	return txBuilder.GetTx()
}

// newAppAnteHandler builds the ante chain exactly as the app does. The photon
// fee decorator is always part of that chain; whether it enforces is read from
// the consumer params by the decorator itself.
func newAppAnteHandler(t *testing.T, capp *consumerapp.App) sdk.AnteHandler {
	t.Helper()
	handler, err := consumerapp.NewAnteHandler(consumerapp.HandlerOptions{
		HandlerOptions: ante.HandlerOptions{
			AccountKeeper:   capp.AccountKeeper,
			BankKeeper:      capp.BankKeeper,
			SignModeHandler: capp.TxConfig().SignModeHandler(),
			SigGasConsumer:  ante.DefaultSigVerificationGasConsumer,
		},
		IBCKeeper:      capp.IBCKeeper,
		ConsumerKeeper: capp.ConsumerKeeper,
	})
	require.NoError(t, err)
	return handler
}

// TestConsumerAnteHandlerPhotonFees runs signed transactions through the
// reference consumer app's full ante chain against real keepers, covering the
// photon fee policy in both param settings and both decorator phases.
func TestConsumerAnteHandlerPhotonFees(t *testing.T) {
	photonDenom := consumerante.ExpectedPhotonDenom(providerClientID)

	testCases := []struct {
		name       string
		photonFees bool
		routable   bool
		fee        sdk.Coins
		funds      sdk.Coins
		expectErr  bool
	}{
		{
			name:       "param on: photon voucher fee is accepted and deducted",
			photonFees: true,
			routable:   true,
			fee:        sdk.NewCoins(sdk.NewInt64Coin(photonDenom, 500)),
			funds:      sdk.NewCoins(sdk.NewInt64Coin(photonDenom, 1000)),
		},
		{
			name:       "param on: non-photon fee is rejected by the fee policy, not by fund checks",
			photonFees: true,
			routable:   true,
			fee:        sdk.NewCoins(sdk.NewInt64Coin("uatone", 500)),
			expectErr:  true,
		},
		{
			name:       "param on: empty fee is rejected",
			photonFees: true,
			routable:   true,
			fee:        sdk.NewCoins(),
			expectErr:  true,
		},
		{
			name:       "param on but provider client not yet routable: bootstrap fees pass",
			photonFees: true,
			routable:   false,
			fee:        sdk.NewCoins(sdk.NewInt64Coin("uatone", 500)),
			funds:      sdk.NewCoins(sdk.NewInt64Coin("uatone", 1000)),
		},
		{
			name:       "param off: any fee denom is accepted",
			photonFees: false,
			routable:   true,
			fee:        sdk.NewCoins(sdk.NewInt64Coin("uatone", 500)),
			funds:      sdk.NewCoins(sdk.NewInt64Coin("uatone", 1000)),
		},
		{
			name:       "param off: empty fee is accepted",
			photonFees: false,
			routable:   true,
			fee:        sdk.NewCoins(),
		},
	}

	// One app per param setting, each initialized from a genesis carrying that
	// setting, so the enforcing decision comes from committed module state.
	apps := map[bool]*consumerapp.App{
		false: setupAnteTestApp(t, false),
		true:  setupAnteTestApp(t, true),
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			capp := apps[tc.photonFees]
			ctx := anteTestContext(capp)

			// The provider client is pinned from genesis; a registered
			// counterparty marks it routable, i.e. adopted after the first
			// VSC delivery.
			if tc.routable {
				capp.IBCKeeper.ClientV2Keeper.SetClientCounterparty(ctx, providerClientID, clientv2types.CounterpartyInfo{
					ClientId: "07-tendermint-9",
				})
			}

			priv, addr := fundedSigner(t, capp, ctx, tc.funds)
			tx := signedBankSendTx(t, capp, ctx, priv, addr, tc.fee)

			anteHandler := newAppAnteHandler(t, capp)
			_, err := anteHandler(ctx, tx, false)

			if tc.expectErr {
				require.Error(t, err)
				require.True(t, errorsmod.IsOf(err, consumertypes.ErrInvalidFeeDenom),
					"rejection must come from the photon fee policy, got: %v", err)
				return
			}
			require.NoError(t, err)
		})
	}
}

// TestConsumerAnteHandlerNodeFeeFloor runs signed transactions through the
// reference consumer app's full ante chain at CheckTx under a node fee floor
// set in the photon voucher denom, the floor a photon-fees consumer's
// validators configure once the voucher denom is known. The floor is the
// node's minimum-gas-prices as the fee-exempting checker applies it:
// bootstrap traffic skips it while no routable provider client is pinned, the
// relayer's work on the pinned client skips it after, every other transaction
// pays it, and it is mempool policy only, so it never runs outside CheckTx.
func TestConsumerAnteHandlerNodeFeeFloor(t *testing.T) {
	photonDenom := consumerante.ExpectedPhotonDenom(providerClientID)
	// 0.01 voucher per gas unit prices a transaction at 3000 vouchers under
	// the test gas limit.
	floor := sdk.NewDecCoins(sdk.NewDecCoinFromDec(photonDenom, sdkmath.LegacyMustNewDecFromStr("0.01")))
	const requiredFee = anteTestGasLimit / 100

	// The phases of the provider client the transaction meets.
	const (
		unpinned   = iota // no pin at all: the chain bootstraps
		unroutable        // pinned with no registered counterparty, which only a restart genesis produces
		routable          // pinned and routable: the bootstrap is over
	)
	apps := map[bool]*consumerapp.App{
		false: setupAnteTestApp(t, true),
		true:  setupUnpinnedAnteTestApp(t, true),
	}

	testCases := []struct {
		name      string
		checkTx   bool
		infra     bool
		relay     bool
		phase     int
		fee       sdk.Coins
		funds     sdk.Coins
		expectErr bool
		photonErr bool
	}{
		{
			name:      "user tx below the floor is rejected at CheckTx",
			checkTx:   true,
			phase:     routable,
			fee:       sdk.NewCoins(sdk.NewInt64Coin(photonDenom, requiredFee-1)),
			funds:     sdk.NewCoins(sdk.NewInt64Coin(photonDenom, requiredFee)),
			expectErr: true,
		},
		{
			name:    "user tx at the floor is admitted",
			checkTx: true,
			phase:   routable,
			fee:     sdk.NewCoins(sdk.NewInt64Coin(photonDenom, requiredFee)),
			funds:   sdk.NewCoins(sdk.NewInt64Coin(photonDenom, requiredFee)),
		},
		{
			name:    "fee-less infrastructure tx is admitted under the floor before the pin",
			checkTx: true,
			infra:   true,
			phase:   unpinned,
			fee:     sdk.NewCoins(),
		},
		{
			name:    "fee-less infrastructure tx is admitted under the floor while the pin is not routable",
			checkTx: true,
			infra:   true,
			phase:   unroutable,
			fee:     sdk.NewCoins(),
		},
		{
			// The photon policy, which sits before fee deduction, refuses the
			// empty fee first; the floor would refuse it next.
			name:      "fee-less infrastructure tx other than relaying is rejected once the pin is routable",
			checkTx:   true,
			infra:     true,
			phase:     routable,
			fee:       sdk.NewCoins(),
			expectErr: true,
			photonErr: true,
		},
		{
			// A fee-less delivery on the pinned client passes both fee gates;
			// the redundant-relay check behind them then refuses its
			// fabricated proof, which no fee gate raises.
			name:    "fee-less delivery on the pinned client passes both fee gates once the pin is routable",
			checkTx: true,
			relay:   true,
			phase:   routable,
			fee:     sdk.NewCoins(),
		},
		{
			name:  "the floor does not apply outside CheckTx",
			phase: routable,
			fee:   sdk.NewCoins(sdk.NewInt64Coin(photonDenom, 1)),
			funds: sdk.NewCoins(sdk.NewInt64Coin(photonDenom, 1)),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			capp := apps[tc.phase == unpinned]
			ctx := anteTestContext(capp).WithIsCheckTx(tc.checkTx).WithMinGasPrices(floor)
			// With a registered counterparty the pinned provider client is
			// routable, so the bootstrap is over: the photon policy is
			// enforcing and every user fee below is a voucher fee.
			if tc.phase == routable {
				capp.IBCKeeper.ClientV2Keeper.SetClientCounterparty(ctx, providerClientID, clientv2types.CounterpartyInfo{
					MerklePrefix: [][]byte{[]byte(ibcexported.StoreKey), []byte("")},
					ClientId:     "07-tendermint-9",
				})
			}

			priv, addr := fundedSigner(t, capp, ctx, tc.funds)
			msg := bankSendMsg(addr)
			if tc.infra {
				// A relayer's counterparty registration: /ibc.core.* plumbing
				// the ante chain admits without executing.
				msg = &clientv2types.MsgRegisterCounterparty{
					ClientId:             providerClientID,
					CounterpartyClientId: "07-tendermint-9",
					Signer:               addr.String(),
				}
			}
			if tc.relay {
				msg = &channeltypesv2.MsgRecvPacket{
					Packet: channeltypesv2.NewPacket(1, "07-tendermint-9", providerClientID,
						uint64(ctx.BlockTime().Add(time.Hour).Unix()),
						channeltypesv2.NewPayload(ibctransfertypes.PortID, ibctransfertypes.PortID,
							ibctransfertypes.V1, ibctransfertypes.EncodingJSON, []byte("{}"))),
					ProofCommitment: []byte{1},
					ProofHeight:     clienttypes.NewHeight(0, 1),
					Signer:          addr.String(),
				}
			}
			tx := signedTx(t, capp, ctx, priv, addr, tc.fee, msg)

			_, err := newAppAnteHandler(t, capp)(ctx, tx, false)
			if tc.relay {
				require.Error(t, err, "the fabricated delivery must not verify")
				require.False(t, errorsmod.IsOf(err, consumertypes.ErrInvalidFeeDenom),
					"the photon policy must let the delivery through, got: %v", err)
				require.False(t, errorsmod.IsOf(err, sdkerrors.ErrInsufficientFee),
					"the fee floor must let the delivery through, got: %v", err)
				return
			}
			if tc.expectErr {
				require.Error(t, err)
				if tc.photonErr {
					require.True(t, errorsmod.IsOf(err, consumertypes.ErrInvalidFeeDenom),
						"rejection must come from the photon policy, got: %v", err)
					return
				}
				require.True(t, errorsmod.IsOf(err, sdkerrors.ErrInsufficientFee),
					"rejection must come from the fee floor, got: %v", err)
				return
			}
			require.NoError(t, err)
		})
	}
}
