package paywall

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newPaidStore(t *testing.T) (*PaidStore, string) {
	t.Helper()
	dir := t.TempDir()
	key, err := LoadOrCreatePaidKey(filepath.Join(t.TempDir(), "paid.key"))
	require.NoError(t, err)
	s, err := OpenPaidStore(dir, key)
	require.NoError(t, err)
	return s, dir
}

func retrievalRig(t *testing.T) (*narrowRig, string) {
	store, dir := newPaidStore(t)
	return newNarrowRig(t, func(c *Config) { c.Retrieval = &RetrievalConfig{Store: store} }), dir
}

func (h *narrowRig) paidAuth(k agentKey, id string) map[string]string {
	h.t.Helper()
	a, err := EncodePaidAuth("aether-testnet-1", h.payee.address, id, k.address, h.now.Unix(), k.sign)
	require.NoError(h.t, err)
	return map[string]string{HeaderPaidAuth: a}
}

func errCode(t *testing.T, raw []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(raw, &e), string(raw))
	return e.Error
}

func TestPaidStore_SealsExpiresAndSweeps(t *testing.T) {
	store, dir := newPaidStore(t)
	now := time.Unix(1_800_000_000, 0)
	id := PurchaseID("aether-1", "aether1payee", Scheme, "aether1buyer", "TX1")
	secret := []byte(`{"secret":"the paid answer"}`)
	r := PaidResponse{PurchaseID: id, Network: "aether-1", PayTo: "aether1payee", Payer: "aether1buyer", Scheme: Scheme, Payment: "TX1",
		Method: "GET", Path: "/q", Status: 200, ContentType: "application/json", Receipt: "rcpt", At: now.Unix(), Expires: now.Add(PaidResponseTTL).Unix(), Body: secret}
	require.NoError(t, store.Put(r))

	// At rest it is sealed: neither the body nor who bought it is readable.
	raw, err := os.ReadFile(filepath.Join(dir, id+".paid"))
	require.NoError(t, err)
	require.False(t, bytes.Contains(raw, []byte("the paid answer")))
	require.False(t, bytes.Contains(raw, []byte("aether1buyer")))

	got, err := store.Get(id, now.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, secret, got.Body)
	require.Equal(t, "aether1buyer", got.Payer)
	require.Equal(t, "rcpt", got.Receipt)

	// Another key doesn't open it.
	otherKey, err := LoadOrCreatePaidKey(filepath.Join(t.TempDir(), "other.key"))
	require.NoError(t, err)
	other, err := OpenPaidStore(dir, otherKey)
	require.NoError(t, err)
	_, err = other.Get(id, now)
	require.Error(t, err)

	// A file copied under another ID, or given a later expiry, doesn't
	// open either.
	id2 := PurchaseID("aether-1", "aether1payee", Scheme, "aether1thief", "TX1")
	require.NoError(t, os.WriteFile(filepath.Join(dir, id2+".paid"), raw, 0o600))
	_, err = store.Get(id2, now)
	require.Error(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, id2+".paid")))
	later := append([]byte(nil), raw...)
	later[7]++
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".paid"), later, 0o600))
	_, err = store.Get(id, now)
	require.Error(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".paid"), raw, 0o600))

	// Sweep leaves a live entry, and deletes it once its 24 hours are over.
	n, err := store.Sweep(now.Add(PaidResponseTTL - time.Second))
	require.NoError(t, err)
	require.Zero(t, n)
	n, err = store.Sweep(now.Add(PaidResponseTTL))
	require.NoError(t, err)
	require.Equal(t, 1, n)
	_, err = os.Stat(filepath.Join(dir, id+".paid"))
	require.ErrorIs(t, err, os.ErrNotExist)

	// Get deletes an expired entry too, without Sweep.
	require.NoError(t, store.Put(r))
	got, err = store.Get(id, now.Add(PaidResponseTTL))
	require.NoError(t, err)
	require.Nil(t, got)
	_, err = os.Stat(filepath.Join(dir, id+".paid"))
	require.ErrorIs(t, err, os.ErrNotExist)

	// The key file is private, and reread as the same key.
	kp := filepath.Join(t.TempDir(), "k")
	k1, err := LoadOrCreatePaidKey(kp)
	require.NoError(t, err)
	fi, err := os.Stat(kp)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	k2, err := LoadOrCreatePaidKey(kp)
	require.NoError(t, err)
	require.Equal(t, k1, k2)
}

// The buyer reads its paid response again with a fresh signed request,
// and nobody else does: not the purchase ID alone, not another account's
// signature, not a captured signed request.
func TestRetrieve_OnlyTheBuyerWithAFreshSignature(t *testing.T) {
	h, _ := retrievalRig(t)
	res, body, hash := h.buy("/quote")
	require.Equal(t, http.StatusOK, res.StatusCode, string(body))
	id := res.Header.Get(HeaderPurchase)
	require.Equal(t, PurchaseID("aether-testnet-1", h.payee.address, Scheme, h.buyer.address, hash), id, "a buyer can compute the ID from what it paid")
	receipt := res.Header.Get(HeaderReceipt)
	require.NotEmpty(t, receipt)

	// The offer says where.
	pr := h.offer("/quote")
	require.Equal(t, PaidPathPrefix, pr.Accepts[0].Extra.RetrievePath)

	// The upstream is asked once: later reads come from the store.
	h.answer = `{"price":"9.99"}`

	// A stolen ID alone opens nothing.
	res, got := h.get(PaidPathPrefix+id, nil)
	require.Equal(t, http.StatusUnauthorized, res.StatusCode)
	require.Equal(t, ErrPaidAuthRequired, errCode(t, got))
	require.NotContains(t, string(got), "1.25")

	// A thief who knows the ID and signs with its own key is told
	// exactly what it is told about an ID that doesn't exist.
	thief := newAgentKey(t)
	res, stolen := h.get(PaidPathPrefix+id, h.paidAuth(thief, id))
	require.Equal(t, http.StatusNotFound, res.StatusCode)
	require.Equal(t, ErrNoPurchase, errCode(t, stolen))
	nowhere := PurchaseID("aether-testnet-1", h.payee.address, Scheme, thief.address, "NOPE")
	res, none := h.get(PaidPathPrefix+nowhere, h.paidAuth(thief, nowhere))
	require.Equal(t, http.StatusNotFound, res.StatusCode)
	require.Equal(t, string(none), string(stolen))

	// A thief claiming to be the buyer, signing with its own key.
	a, err := EncodePaidAuth("aether-testnet-1", h.payee.address, id, h.buyer.address, h.now.Unix(), thief.sign)
	require.NoError(t, err)
	res, _ = h.get(PaidPathPrefix+id, map[string]string{HeaderPaidAuth: a})
	require.Equal(t, http.StatusUnauthorized, res.StatusCode)

	// The buyer's signature over another purchase, or for another
	// seller, doesn't open this one.
	res, _ = h.get(PaidPathPrefix+id, h.paidAuth(h.buyer, nowhere))
	require.Equal(t, http.StatusUnauthorized, res.StatusCode)
	a, err = EncodePaidAuth("aether-testnet-1", thief.address, id, h.buyer.address, h.now.Unix(), h.buyer.sign)
	require.NoError(t, err)
	res, _ = h.get(PaidPathPrefix+id, map[string]string{HeaderPaidAuth: a})
	require.Equal(t, http.StatusUnauthorized, res.StatusCode)

	// An old signed request is not fresh.
	a, err = EncodePaidAuth("aether-testnet-1", h.payee.address, id, h.buyer.address, h.now.Add(-signedRequestWindow-time.Second).Unix(), h.buyer.sign)
	require.NoError(t, err)
	res, _ = h.get(PaidPathPrefix+id, map[string]string{HeaderPaidAuth: a})
	require.Equal(t, http.StatusUnauthorized, res.StatusCode)

	// The buyer, signing now, gets the same response and receipt back.
	auth := h.paidAuth(h.buyer, id)
	res, got = h.get(PaidPathPrefix+id, auth)
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))
	require.Equal(t, string(body), string(got))
	require.Equal(t, receipt, res.Header.Get(HeaderReceipt))
	require.Equal(t, "200", res.Header.Get(HeaderPaidStatus))
	require.Equal(t, "application/json", res.Header.Get("Content-Type"))
	require.Equal(t, "no-store", res.Header.Get("Cache-Control"))
	require.Equal(t, 1, h.served)

	// That signed request, captured, opens nothing a second time.
	res, got = h.get(PaidPathPrefix+id, auth)
	require.Equal(t, http.StatusUnauthorized, res.StatusCode)
	require.Equal(t, ErrPaidAuthReplayed, errCode(t, got))

	// The buyer signs again, a second later, and reads again.
	h.now = h.now.Add(time.Second)
	res, _ = h.get(PaidPathPrefix+id, h.paidAuth(h.buyer, id))
	require.Equal(t, http.StatusOK, res.StatusCode)

	// Only GET, and only a purchase ID.
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+PaidPathPrefix+id, nil)
	r2, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	r2.Body.Close()
	require.Equal(t, http.StatusMethodNotAllowed, r2.StatusCode)
	res, _ = h.get(PaidPathPrefix+"../../etc/passwd", h.paidAuth(h.buyer, id))
	require.NotEqual(t, http.StatusOK, res.StatusCode)
}

func TestRetrieve_GoneAfter24Hours(t *testing.T) {
	h, dir := retrievalRig(t)
	res, _, _ := h.buy("/quote")
	id := res.Header.Get(HeaderPurchase)
	file := filepath.Join(dir, id+".paid")
	_, err := os.Stat(file)
	require.NoError(t, err)

	h.now = h.now.Add(PaidResponseTTL - time.Minute)
	res, _ = h.get(PaidPathPrefix+id, h.paidAuth(h.buyer, id))
	require.Equal(t, http.StatusOK, res.StatusCode)

	h.now = h.now.Add(time.Minute)
	res, got := h.get(PaidPathPrefix+id, h.paidAuth(h.buyer, id))
	require.Equal(t, http.StatusNotFound, res.StatusCode)
	require.Equal(t, ErrNoPurchase, errCode(t, got))
	_, err = os.Stat(file)
	require.ErrorIs(t, err, os.ErrNotExist, "an expired entry is deleted")

	// RunPaid sweeps what nobody asks for.
	h.now = h.now.Add(-PaidResponseTTL)
	res, _, _ = h.buy("/quote")
	file = filepath.Join(dir, res.Header.Get(HeaderPurchase)+".paid")
	h.now = h.now.Add(PaidResponseTTL + time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.pw.RunPaid(ctx, time.Hour); close(done) }()
	require.Eventually(t, func() bool { _, err := os.Stat(file); return os.IsNotExist(err) }, 5*time.Second, 10*time.Millisecond)
	cancel()
	<-done
}

func TestRetrieve_WhatIsNotKept(t *testing.T) {
	h, dir := retrievalRig(t)
	// A failure that leaves the payment good is not kept: the buyer
	// presents the payment again instead.
	h.status, h.answer = 500, `{"error":"down"}`
	res, _, _ := h.buy("/quote")
	require.Equal(t, http.StatusInternalServerError, res.StatusCode)
	require.Empty(t, res.Header.Get(HeaderPurchase))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)

	// Off by default: no header, no route, nothing in offers.
	plain := newNarrowRig(t, nil)
	res, _, _ = plain.buy("/quote")
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Empty(t, res.Header.Get(HeaderPurchase))
	require.Nil(t, plain.pw.PaidHandler())
	require.Empty(t, plain.offer("/quote").Accepts[0].Extra.RetrievePath)
}

// An escrowed call is kept for the escrow's payer.
func TestRetrieve_AnEscrowedCall(t *testing.T) {
	store, _ := newPaidStore(t)
	h := newEscrowHarness(t, func(c *Config) { c.Retrieval = &RetrievalConfig{Store: store} })
	body := `{"q":"report"}`
	o := h.offer(body)
	id := h.lock(o, body, nil)
	res, got := h.present(o, id, body)
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))
	pid := res.Header.Get(HeaderPurchase)
	require.NotEmpty(t, pid)
	rec, err := store.Get(pid, h.now)
	require.NoError(t, err)
	require.Equal(t, h.buyer.address, rec.Payer)
	require.Equal(t, SchemeEscrow, rec.Scheme)
	require.Equal(t, got, rec.Body)
}

// The buyer's side: RetrievePaid signs and reads; a stranger gets
// ErrNotKept; the record URL never leaves the service's host.
func TestRetrievePaid_Client(t *testing.T) {
	h, _ := retrievalRig(t)
	res, body, _ := h.buy("/quote")
	id := res.Header.Get(HeaderPurchase)
	target, err := PaidRecordURL(h.srv.URL+"/quote", "", id)
	require.NoError(t, err)
	require.Equal(t, h.srv.URL+PaidPathPrefix+id, target)

	ctx := context.Background()
	got, err := RetrievePaid(ctx, http.DefaultClient, target, "aether-testnet-1", h.payee.address, id, h.buyer.address, h.now, h.buyer.sign, 0)
	require.NoError(t, err)
	require.Equal(t, string(body), string(got.Body))
	require.Equal(t, 200, got.Status)
	rec, err := DecodeReceipt(got.Receipt)
	require.NoError(t, err)
	require.NoError(t, rec.Verify())
	require.Equal(t, HashHex(got.Body), rec.ResponseHash, "what comes back is what the receipt was signed over")

	thief := newAgentKey(t)
	_, err = RetrievePaid(ctx, http.DefaultClient, target, "aether-testnet-1", h.payee.address, id, thief.address, h.now, thief.sign, 0)
	require.ErrorIs(t, err, ErrNotKept)

	_, err = PaidRecordURL("https://seller.example/svc/quote", "https://evil.example"+PaidPathPrefix, id)
	require.Error(t, err)
	_, err = PaidRecordURL("https://seller.example/svc/quote", "https://seller.example/svc/quote"+PaidPathPrefix, "not-an-id")
	require.Error(t, err)
	u, err := PaidRecordURL("https://seller.example/svc/quote", "https://seller.example/svc/quote"+PaidPathPrefix, id)
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(u, "/svc/quote"+PaidPathPrefix+id))
}

// A response the upstream compressed is kept, and given again, as it
// was sent: the same bytes under the same Content-Encoding.
func TestRetrieve_KeepsTheEncodingItWasSentWith(t *testing.T) {
	store, _ := newPaidStore(t)
	now := time.Unix(1_800_000_000, 0)
	id := PurchaseID("aether-1", "aether1payee", Scheme, "aether1buyer", "TX1")
	require.NoError(t, store.Put(PaidResponse{PurchaseID: id, Payer: "aether1buyer", ContentEncoding: "gzip", Expires: now.Add(time.Hour).Unix(), Body: []byte{0x1f, 0x8b}}))
	got, err := store.Get(id, now)
	require.NoError(t, err)
	require.Equal(t, "gzip", got.ContentEncoding)
	require.Equal(t, []byte{0x1f, 0x8b}, got.Body)
}

// A used signature stays used when the paywall restarts: the replay
// record is on disk beside the kept responses, not in the process.
func TestRetrieve_AUsedSignatureStaysUsedAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	key, err := LoadOrCreatePaidKey(filepath.Join(t.TempDir(), "paid.key"))
	require.NoError(t, err)
	store, err := OpenPaidStore(dir, key)
	require.NoError(t, err)
	h := newNarrowRig(t, func(c *Config) { c.Retrieval = &RetrievalConfig{Store: store} })
	res, body, _ := h.buy("/quote")
	require.Equal(t, http.StatusOK, res.StatusCode, string(body))
	id := res.Header.Get(HeaderPurchase)

	auth := h.paidAuth(h.buyer, id)
	res, got := h.get(PaidPathPrefix+id, auth)
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))

	// The restart: a new paywall, a new store object, the same directory
	// and key. Nothing of the first process's memory is left.
	restart := func() *httptest.Server {
		again, err := OpenPaidStore(dir, key)
		require.NoError(t, err)
		cfg := h.pw.cfg
		cfg.Retrieval = &RetrievalConfig{Store: again}
		pw, err := New(cfg)
		require.NoError(t, err)
		srv := httptest.NewServer(pw.PaidHandler())
		t.Cleanup(srv.Close)
		return srv
	}
	read := func(srv *httptest.Server, hdr map[string]string) (int, []byte) {
		req, err := http.NewRequest(http.MethodGet, srv.URL+PaidPathPrefix+id, nil)
		require.NoError(t, err)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		r, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, b
	}
	srv := restart()
	status, got := read(srv, auth)
	require.Equal(t, http.StatusUnauthorized, status, "the captured request must not open the response after a restart")
	require.Equal(t, ErrPaidAuthReplayed, errCode(t, got))
	require.NotContains(t, string(got), "1.25")

	// The buyer signs anew and reads from the restarted paywall.
	h.now = h.now.Add(time.Second)
	fresh := h.paidAuth(h.buyer, id)
	status, got = read(srv, fresh)
	require.Equal(t, http.StatusOK, status, string(got))
	require.Equal(t, string(body), string(got))

	// The record is pruned once the signatures are too old to be taken
	// anyway: the first after its window, then the second.
	used := func() int {
		entries, _ := os.ReadDir(filepath.Join(dir, usedDir, id))
		return len(entries)
	}
	require.Equal(t, 2, used())
	_, err = store.Sweep(h.now.Add(usedFor))
	require.NoError(t, err)
	require.Equal(t, 1, used(), "the first signature's record is past its window")
	_, err = store.Sweep(h.now.Add(usedFor + time.Second))
	require.NoError(t, err)
	require.Equal(t, 0, used())
	_, err = os.Stat(filepath.Join(dir, usedDir, id))
	require.ErrorIs(t, err, os.ErrNotExist, "a purchase's folder goes with its last record")
	// Pruned, and still refused: its timestamp is stale by then.
	h.now = h.now.Add(usedFor + time.Second)
	status, _ = read(restart(), fresh)
	require.Equal(t, http.StatusUnauthorized, status)
}

// One signature, many requests at once, two paywalls on one store: one
// of them is served.
func TestRetrieve_OneSignatureOpensOnceUnderARace(t *testing.T) {
	store, dir := newPaidStore(t)
	_ = dir
	now := time.Unix(1_800_000_000, 0)
	raceID := strings.Repeat("ab", 32)
	const n = 16
	wins := make(chan bool, n)
	for i := 0; i < n; i++ {
		go func() {
			ok, err := store.TakeSignature(raceID, []byte("signature"), now)
			wins <- ok && err == nil
		}()
	}
	won := 0
	for i := 0; i < n; i++ {
		if <-wins {
			won++
		}
	}
	require.Equal(t, 1, won)

	// A store that can't be written serves nothing.
	bad := &PaidStore{dir: filepath.Join(t.TempDir(), "file")}
	require.NoError(t, os.WriteFile(bad.dir, []byte("x"), 0o600))
	_, err := bad.TakeSignature(raceID, []byte("other"), now)
	require.Error(t, err)
}
