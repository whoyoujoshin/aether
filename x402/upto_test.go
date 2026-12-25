package x402

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/wallet"
)

type uptoKey struct {
	sk   *mldsa.PrivKey
	addr string
}

func newUptoKey(t *testing.T) uptoKey {
	sk, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	return uptoKey{sk: sk, addr: sdk.AccAddress(sk.PubKey().Address()).String()}
}

type fakeUptoGrants struct {
	g *wallet.SendGrant
}

func (f fakeUptoGrants) get(string, string) (*wallet.SendGrant, error) {
	if f.g == nil {
		return nil, wallet.ErrGrantNotFound
	}
	cp := *f.g
	return &cp, nil
}

type fakeUptoCollector struct {
	signed []string
}

func (f *fakeUptoCollector) SignCollect(from string, amount math.Int, memo string) ([]byte, uint64, error) {
	s := from + " " + amount.String() + " " + memo
	f.signed = append(f.signed, s)
	return []byte(s), uint64(len(f.signed)), nil
}

func (f *fakeUptoCollector) Submit([]byte, uint64) (string, string, error) {
	return UptoCollectConfirmed, "", nil
}

func uptoEngine(t *testing.T, store UptoStore, grants fakeUptoGrants, now time.Time) *UptoEngine {
	t.Helper()
	payTo := sdk.AccAddress("seller______________").String()
	grantee := sdk.AccAddress("collector___________").String()
	return &UptoEngine{
		ChainID: "aether-1", Store: store, Grants: grants.get,
		Grantee: grantee, PayTo: payTo, Asset: "uaeth",
		MaxAmount: math.NewInt(100_000), Price: math.NewInt(10_000),
		Now: func() time.Time { return now },
	}
}

func signUpto(t *testing.T, k uptoKey, e *UptoEngine, nonce uint64, amount, maxAmount, requestID string, now time.Time, req UptoRequest) PaymentPayload {
	t.Helper()
	pay := UptoPayload{
		Account: k.addr, PubKey: base64.StdEncoding.EncodeToString(k.sk.PubKey().Bytes()),
		Amount: amount, MaxAmount: maxAmount, Nonce: nonce,
		ValidAfter: now.Add(-time.Second).Unix(), Deadline: now.Add(60 * time.Second).Unix(),
		RequestID: requestID,
	}
	msg := UptoSigningMessage(UptoFields{
		Network: e.network(), PayTo: e.PayTo, Asset: e.Asset,
		Amount: pay.Amount, MaxAmount: pay.MaxAmount, Nonce: pay.Nonce,
		ValidAfter: pay.ValidAfter, Deadline: pay.Deadline, RequestID: pay.RequestID,
		Host: req.Host, Method: req.Method, Path: req.Path, Body: req.Body,
	})
	sig, err := k.sk.Sign(msg)
	require.NoError(t, err)
	pay.Signature = base64.StdEncoding.EncodeToString(sig)
	raw, err := json.Marshal(pay)
	require.NoError(t, err)
	offer := e.Offer(e.Price, 60, 60)
	return PaymentPayload{X402Version: 2, Accepted: offer, Payload: raw}
}

func liveGrant(payTo string, limit int64) *wallet.SendGrant {
	exp := time.Now().Add(24 * time.Hour)
	return &wallet.SendGrant{SpendLimit: sdk.NewCoins(sdk.NewInt64Coin("uaeth", limit)), AllowList: []string{payTo}, Expiration: &exp}
}

func TestUptoOfferShape(t *testing.T) {
	store, err := OpenFileUptoStore("")
	require.NoError(t, err)
	e := uptoEngine(t, store, fakeUptoGrants{}, time.Now())
	o := e.Offer(math.NewInt(10_000), 60, 60)
	require.Equal(t, SchemeUpto, o.Scheme)
	require.Equal(t, "cosmos:aether-1", o.Network)
	require.Equal(t, "10000", o.Amount)
	require.Equal(t, "100000", o.Extra["maxAmount"])
	require.Equal(t, e.Grantee, o.Extra["grantee"])
	require.Equal(t, 60, o.Extra["settlementWindowSeconds"])
}

func TestUptoMultiCallThenBatchSettle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "upto.json")
	store, err := OpenFileUptoStore(path)
	require.NoError(t, err)
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	k := newUptoKey(t)
	e := uptoEngine(t, store, fakeUptoGrants{g: liveGrant(sdk.AccAddress("seller______________").String(), 100_000)}, now)
	e.Grants = fakeUptoGrants{g: liveGrant(e.PayTo, 100_000)}.get
	col := &fakeUptoCollector{}
	e.Collector = col
	req := UptoRequest{Host: "api.example", Method: "GET", Path: "/meter"}
	ctx := context.Background()
	offer := e.Offer(e.Price, 60, 60)

	start := time.Now()
	for i := uint64(1); i <= 3; i++ {
		p := signUpto(t, k, e, i, "10000", "100000", "req-"+string(rune('0'+i)), now, req)
		s := e.Accept(ctx, p, offer, req)
		require.True(t, s.Success, s.ErrorReason)
		require.Equal(t, "10000", s.Amount)
		require.NotEmpty(t, s.Transaction)
	}
	require.Less(t, time.Since(start), 2*time.Second, "three voucher accepts stay off chain")

	acct, err := store.Account(k.addr)
	require.NoError(t, err)
	require.Equal(t, uint64(3), acct.LastNonce)
	require.Equal(t, "30000", acct.Spent.String())
	require.Equal(t, "30000", acct.Accrued.String())

	e.SettleAll()
	require.Len(t, col.signed, 1)
	require.Contains(t, col.signed[0], "30000")
	acct, err = store.Account(k.addr)
	require.NoError(t, err)
	require.True(t, acct.Accrued.IsZero())
	require.True(t, acct.InFlight.IsZero())

	// Restart: the ledger still knows the nonce and spent cap.
	store2, err := OpenFileUptoStore(path)
	require.NoError(t, err)
	acct, err = store2.Account(k.addr)
	require.NoError(t, err)
	require.Equal(t, uint64(3), acct.LastNonce)
	require.Equal(t, "30000", acct.Spent.String())
}

func TestUptoRejectsReplayNonceCapAndExpiry(t *testing.T) {
	store, err := OpenFileUptoStore("")
	require.NoError(t, err)
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	k := newUptoKey(t)
	e := uptoEngine(t, store, fakeUptoGrants{}, now)
	e.Grants = fakeUptoGrants{g: liveGrant(e.PayTo, 100_000)}.get
	req := UptoRequest{Host: "api.example", Method: "GET", Path: "/meter"}
	offer := e.Offer(e.Price, 60, 60)
	ctx := context.Background()

	p1 := signUpto(t, k, e, 1, "10000", "100000", "a", now, req)
	require.True(t, e.Accept(ctx, p1, offer, req).Success)

	replay := e.Accept(ctx, p1, offer, req)
	require.False(t, replay.Success)
	require.Equal(t, ReasonUptoNonce, replay.ErrorReason)

	low := signUpto(t, k, e, 1, "10000", "100000", "b", now, req)
	require.Equal(t, ReasonUptoNonce, e.Accept(ctx, low, offer, req).ErrorReason)

	// Fill the cap: 10_000 already spent, nine more succeed, the eleventh fails.
	for i := uint64(2); i <= 10; i++ {
		p := signUpto(t, k, e, i, "10000", "100000", "n"+string(rune('a'+i)), now, req)
		require.True(t, e.Accept(ctx, p, offer, req).Success, "nonce %d", i)
	}
	over := signUpto(t, k, e, 11, "10000", "100000", "over", now, req)
	require.Equal(t, ReasonUptoCap, e.Accept(ctx, over, offer, req).ErrorReason)

	expired := signUpto(t, k, e, 12, "10000", "100000", "exp", now, req)
	var pay UptoPayload
	require.NoError(t, json.Unmarshal(expired.Payload, &pay))
	pay.Deadline = now.Add(-time.Hour).Unix()
	pay.ValidAfter = now.Add(-2 * time.Hour).Unix()
	msg := UptoSigningMessage(UptoFields{
		Network: e.network(), PayTo: e.PayTo, Asset: e.Asset,
		Amount: pay.Amount, MaxAmount: pay.MaxAmount, Nonce: pay.Nonce,
		ValidAfter: pay.ValidAfter, Deadline: pay.Deadline, RequestID: pay.RequestID,
		Host: req.Host, Method: req.Method, Path: req.Path,
	})
	sig, err := k.sk.Sign(msg)
	require.NoError(t, err)
	pay.Signature = base64.StdEncoding.EncodeToString(sig)
	expired.Payload, _ = json.Marshal(pay)
	require.Equal(t, ReasonUptoExpired, e.Accept(ctx, expired, offer, req).ErrorReason)
}

func TestUptoExactSchemeStillRefusesUpto(t *testing.T) {
	f := NewFacilitator("aether-1", &fakeChain{number: 1, sequence: 1, height: 10})
	req := PaymentRequirements{Scheme: SchemeUpto, Network: Network("aether-1"), Amount: "1", Asset: "uaeth", PayTo: sdk.AccAddress("seller______________").String()}
	p := PaymentPayload{X402Version: 2, Accepted: req, Payload: json.RawMessage(`{}`)}
	require.Equal(t, ReasonScheme, f.Verify(context.Background(), p, req).InvalidReason)
	require.Equal(t, SchemeExact, f.Supported().Kinds[0].Scheme)
	require.Len(t, f.Supported().Kinds, 1)
}
