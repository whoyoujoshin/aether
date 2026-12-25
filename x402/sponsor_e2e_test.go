package x402

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/math"
	"cosmossdk.io/x/feegrant"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/pow"
)

const sponsorE2EChain = "aether-rc-x402"

// appChain is Chain on an in-memory App, for the sponsored-fee
// integration test: real ante handler, x/feegrant, ML-DSA signatures.
type appChain struct {
	mu     sync.Mutex
	app    *app.App
	height int64
	sent   map[string]uint32
}

func (c *appChain) ctx() sdk.Context {
	return c.app.NewUncachedContext(false, cmtproto.Header{Height: c.height})
}

func (c *appChain) Account(_ context.Context, address string) (uint64, uint64, error) {
	acc := c.app.AccountKeeper.GetAccount(c.ctx(), sdk.MustAccAddressFromBech32(address))
	if acc == nil {
		return 0, 0, fmt.Errorf("account %s not found", address)
	}
	return acc.GetAccountNumber(), acc.GetSequence(), nil
}

func (c *appChain) LatestHeight(context.Context) (int64, error) { return c.height, nil }

func (c *appChain) Simulate(_ context.Context, txBytes []byte) (uint64, error) {
	gas, _, err := c.app.Simulate(txBytes)
	return gas.GasUsed, err
}

func (c *appChain) Broadcast(_ context.Context, txBytes []byte) (string, uint32, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.height++
	resp, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{Height: c.height, Txs: [][]byte{txBytes}})
	if err != nil {
		return "", 0, "", err
	}
	if _, err := c.app.Commit(); err != nil {
		return "", 0, "", err
	}
	hash := TxHash(txBytes)
	code := uint32(0)
	log := ""
	if len(resp.TxResults) == 1 {
		code = resp.TxResults[0].Code
		log = resp.TxResults[0].Log
	}
	if c.sent == nil {
		c.sent = map[string]uint32{}
	}
	c.sent[hash] = code
	return hash, code, log, nil
}

func (c *appChain) TxResult(_ context.Context, hash string) (bool, uint32, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	code, ok := c.sent[hash]
	return ok, code, "", nil
}

func (c *appChain) HasFeeAllowance(_ context.Context, granter, grantee string) (bool, error) {
	_, err := c.app.FeeGrantKeeper.GetAllowance(c.ctx(), sdk.MustAccAddressFromBech32(granter), sdk.MustAccAddressFromBech32(grantee))
	if err != nil {
		return false, nil
	}
	return true, nil
}

func TestSponsoredExact_EndToEndOnApp(t *testing.T) {
	registry := codectypes.NewInterfaceRegistry()
	mldsa.RegisterInterfaces(registry)
	w, err := wallet.NewWallet("x402-sponsor", "memory", t.TempDir(), codec.NewProtoCodec(registry))
	require.NoError(t, err)
	payer, _, err := w.CreateAccount("payer")
	require.NoError(t, err)
	granter, _, err := w.CreateAccount("granter")
	require.NoError(t, err)

	a := app.New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, nil, t.TempDir(), 0, e2eAppOptions{}, baseapp.SetChainID(sponsorE2EChain)).(*app.App)
	genesis, err := json.Marshal(app.ModuleBasics.DefaultGenesis(app.MakeEncodingConfig().Codec))
	require.NoError(t, err)
	genesisTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = a.InitChain(&abci.RequestInitChain{
		ChainId: sponsorE2EChain, Time: genesisTime, InitialHeight: 1,
		AppStateBytes: genesis, ConsensusParams: simtestutil.DefaultConsensusParams,
	})
	require.NoError(t, err)
	_, err = a.FinalizeBlock(&abci.RequestFinalizeBlock{Height: 1, Time: genesisTime})
	require.NoError(t, err)
	_, err = a.Commit()
	require.NoError(t, err)

	chain := &appChain{app: a, height: 1, sent: map[string]uint32{}}
	ctx := chain.ctx()
	mint := func(addr string, amt int64) {
		coins := sdk.NewCoins(sdk.NewInt64Coin("uaeth", amt))
		require.NoError(t, a.BankKeeper.MintCoins(ctx, pow.ModuleName, coins))
		require.NoError(t, a.BankKeeper.SendCoinsFromModuleToAccount(ctx, pow.ModuleName, sdk.MustAccAddressFromBech32(addr), coins))
	}
	// The payer holds exactly the price and nothing for gas.
	mint(payer.Address, 500)
	mint(granter.Address, 1_000_000)

	payerAddr := sdk.MustAccAddressFromBech32(payer.Address)
	granterAddr := sdk.MustAccAddressFromBech32(granter.Address)
	expires := genesisTime.Add(24 * time.Hour)
	require.NoError(t, a.FeeGrantKeeper.GrantAllowance(ctx, granterAddr, payerAddr, &feegrant.BasicAllowance{
		SpendLimit: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 10_000)), Expiration: &expires,
	}))

	info := a.AccountKeeper.GetAccount(chain.ctx(), payerAddr)
	require.NotNil(t, info)
	payee := sdk.AccAddress(bytes32(0x42)).String()
	signed, err := w.BuildAndSignSendTx("payer", payer.Address, payee, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)), wallet.TxParams{
		ChainID: sponsorE2EChain, AccountNumber: info.GetAccountNumber(), Sequence: info.GetSequence(),
		GasLimit: 400_000, Fees: sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(40))),
		FeeGranter: granterAddr, TimeoutHeight: 200,
	})
	require.NoError(t, err)

	f := NewFacilitator(sponsorE2EChain, chain)
	sp, err := ParseFeeSponsorship(granter.Address, 0, 0, -1, 0)
	require.NoError(t, err)
	f.Sponsor = sp
	f.PollInterval = time.Millisecond
	req := PaymentRequirements{
		Scheme: SchemeExact, Network: Network(sponsorE2EChain), Amount: "500", Asset: "uaeth",
		PayTo: payee, MaxTimeoutSeconds: 60,
	}
	req.Extra = sp.ApplyExtra(nil)

	got := f.Verify(context.Background(), payloadFor(req, signed.Bytes), req)
	require.True(t, got.IsValid, got.InvalidReason)

	settled := f.Settle(context.Background(), payloadFor(req, signed.Bytes), settling(req, "e2e-1"))
	require.True(t, settled.Success, settled.ErrorReason)
	require.Equal(t, int64(0), a.BankKeeper.GetBalance(chain.ctx(), payerAddr, "uaeth").Amount.Int64(), "payer spent the price and no fee")
	require.Equal(t, int64(500), a.BankKeeper.GetBalance(chain.ctx(), sdk.MustAccAddressFromBech32(payee), "uaeth").Amount.Int64())
	require.Less(t, a.BankKeeper.GetBalance(chain.ctx(), granterAddr, "uaeth").Amount.Int64(), int64(1_000_000), "granter paid the fee")

	// Without a grant, the same shape of payment is refused.
	stranger, _, err := w.CreateAccount("stranger")
	require.NoError(t, err)
	mint(stranger.Address, 500)
	sinfo := a.AccountKeeper.GetAccount(chain.ctx(), sdk.MustAccAddressFromBech32(stranger.Address))
	require.NotNil(t, sinfo)
	unsignedGrant, err := w.BuildAndSignSendTx("stranger", stranger.Address, payee, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)), wallet.TxParams{
		ChainID: sponsorE2EChain, AccountNumber: sinfo.GetAccountNumber(), Sequence: sinfo.GetSequence(),
		GasLimit: 400_000, Fees: sdk.NewCoins(sdk.NewCoin("uaeth", math.NewInt(40))),
		FeeGranter: granterAddr, TimeoutHeight: 200,
	})
	require.NoError(t, err)
	refuse := f.Verify(context.Background(), payloadFor(req, unsignedGrant.Bytes), req)
	require.False(t, refuse.IsValid)
	require.Equal(t, ReasonFee, refuse.InvalidReason)
}

func bytes32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

type e2eAppOptions struct{}

func (e2eAppOptions) Get(string) interface{} { return nil }
