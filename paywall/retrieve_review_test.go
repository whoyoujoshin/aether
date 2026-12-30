package paywall

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// respell rewrites the signature inside a paid-read header with f: the
// same bytes in another base64 spelling.
func respell(t *testing.T, header string, f func(sig string) string) string {
	t.Helper()
	var a PaidAuth
	require.NoError(t, DecodeHeader(header, &a))
	before, err := base64.StdEncoding.DecodeString(a.Signature)
	require.NoError(t, err)
	a.Signature = f(a.Signature)
	after, err := base64.StdEncoding.DecodeString(a.Signature)
	require.NoError(t, err, "the respelling must still decode")
	require.Equal(t, before, after, "and to the same signature")
	out, err := EncodeHeader(a)
	require.NoError(t, err)
	require.NotEqual(t, header, out)
	return out
}

// One signature has many base64 spellings: the decoder skips line breaks
// and ignores the unused bits of the last character. A captured signed
// read, respelled, is still the used signature (release-desk review,
// item 3).
func TestRetrieve_ARespelledSignatureIsStillUsed(t *testing.T) {
	h, _ := retrievalRig(t)
	res, body, _ := h.buy("/quote")
	require.Equal(t, http.StatusOK, res.StatusCode, string(body))
	id := res.Header.Get(HeaderPurchase)
	auth := h.paidAuth(h.buyer, id)[HeaderPaidAuth]
	res, got := h.get(PaidPathPrefix+id, map[string]string{HeaderPaidAuth: auth})
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))

	spellings := map[string]func(string) string{
		"a line break in it":      func(s string) string { return s[:10] + "\n" + s[10:] },
		"a carriage return":       func(s string) string { return s[:20] + "\r\n" + s[20:] },
		"a line break at the end": func(s string) string { return s + "\n" },
		"other unused bits in the last character": func(s string) string {
			// An ML-DSA-44 signature is 2420 bytes: 2420 mod 3 is 2, so
			// the text ends in one "=" and the character before it
			// carries two unused bits.
			require.True(t, strings.HasSuffix(s, "=") && !strings.HasSuffix(s, "=="), "the signature's length changed: pick the respelling again")
			const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
			i := len(s) - 2
			return s[:i] + string(alphabet[strings.IndexByte(alphabet, s[i])^1]) + s[i+1:]
		},
	}
	for name, f := range spellings {
		res, got := h.get(PaidPathPrefix+id, map[string]string{HeaderPaidAuth: respell(t, auth, f)})
		require.Equal(t, http.StatusUnauthorized, res.StatusCode, "%s: %s", name, got)
		require.Equal(t, ErrPaidAuthReplayed, errCode(t, got), name)
		require.NotContains(t, string(got), "1.25", name)
	}
}

// The endpoint is free, and anyone can sign with a fresh key for an
// address the chain has no account for. A signed request that opens
// nothing writes nothing (release-desk review, item 4).
func TestRetrieve_ARequestThatOpensNothingWritesNothing(t *testing.T) {
	h, dir := retrievalRig(t)
	res, _, _ := h.buy("/quote")
	id := res.Header.Get(HeaderPurchase)
	files := func() int {
		n := 0
		require.NoError(t, filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				n++
			}
			return err
		}))
		return n
	}
	before := files()
	require.Equal(t, 1, before, "the kept response")
	missing := strings.Repeat("0", 64)
	for i := 0; i < 20; i++ {
		stranger := newAgentKey(t)
		for _, target := range []string{id, missing} {
			res, got := h.get(PaidPathPrefix+target, h.paidAuth(stranger, target))
			require.Equal(t, http.StatusNotFound, res.StatusCode, string(got))
		}
		// The buyer's own signature over a purchase that isn't kept.
		res, got := h.get(PaidPathPrefix+missing, h.paidAuth(h.buyer, missing))
		require.Equal(t, http.StatusNotFound, res.StatusCode, string(got))
		h.now = h.now.Add(time.Second)
	}
	require.Equal(t, before, files(), "requests that opened nothing left files behind")
	_, err := os.Stat(filepath.Join(dir, usedDir))
	require.ErrorIs(t, err, os.ErrNotExist)
}

// A buyer can sign as many reads of its own purchase as it likes; only
// so many are taken in ten minutes, so they can't fill the disk either.
func TestRetrieve_OnePurchaseIsReadOnlySoOften(t *testing.T) {
	h, dir := retrievalRig(t)
	res, _, _ := h.buy("/quote")
	id := res.Header.Get(HeaderPurchase)
	for i := 0; i < MaxPaidReads; i++ {
		res, got := h.get(PaidPathPrefix+id, h.paidAuth(h.buyer, id))
		require.Equal(t, http.StatusOK, res.StatusCode, "read %d: %s", i, got)
		h.now = h.now.Add(time.Second)
	}
	res, got := h.get(PaidPathPrefix+id, h.paidAuth(h.buyer, id))
	require.Equal(t, http.StatusTooManyRequests, res.StatusCode, string(got))
	require.Equal(t, ErrPaidTooManyReads, errCode(t, got))
	require.NotEmpty(t, res.Header.Get("Retry-After"))
	require.NotContains(t, string(got), "1.25")
	entries, err := os.ReadDir(filepath.Join(dir, usedDir, id))
	require.NoError(t, err)
	require.Len(t, entries, MaxPaidReads, "the refused read left no record")

	// Another purchase isn't held up by it.
	other, _, _ := h.buy("/quote")
	oid := other.Header.Get(HeaderPurchase)
	require.NotEqual(t, id, oid)
	res, got = h.get(PaidPathPrefix+oid, h.paidAuth(h.buyer, oid))
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))

	// Once the first records are past their window there is room again.
	h.now = h.now.Add(usedFor)
	res, got = h.get(PaidPathPrefix+id, h.paidAuth(h.buyer, id))
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))
}

// The kept responses' total size is bounded: past it a response is
// served and not kept.
func TestPaidStore_HoldsOnlySoMuch(t *testing.T) {
	store, dir := newPaidStore(t)
	now := time.Unix(1_800_000_000, 0)
	put := func(i int, n int) error {
		return store.Put(PaidResponse{PurchaseID: fmt.Sprintf("%064x", i), Payer: "aether1buyer", Expires: now.Add(time.Hour).Unix(), Body: make([]byte, n)})
	}
	store.SetMaxBytes(10_000)
	require.NoError(t, put(1, 4000))
	require.NoError(t, put(2, 4000))
	require.ErrorIs(t, put(3, 4000), ErrPaidStoreFull)
	_, err := os.Stat(filepath.Join(dir, fmt.Sprintf("%064x.paid", 3)))
	require.ErrorIs(t, err, os.ErrNotExist)
	// Writing an entry again replaces it: its old size doesn't count.
	require.NoError(t, put(2, 4000))
	// What is removed makes room, and a reopened store counts what is
	// on disk.
	store.remove(fmt.Sprintf("%064x", 1))
	require.NoError(t, put(3, 4000))
	key, err := LoadOrCreatePaidKey(filepath.Join(t.TempDir(), "k"))
	require.NoError(t, err)
	again, err := OpenPaidStore(dir, key)
	require.NoError(t, err)
	again.SetMaxBytes(10_000)
	require.ErrorIs(t, again.Put(PaidResponse{PurchaseID: fmt.Sprintf("%064x", 4), Expires: now.Add(time.Hour).Unix(), Body: make([]byte, 4000)}), ErrPaidStoreFull)
	// Expired entries swept away make room too.
	_, err = again.Sweep(now.Add(2 * time.Hour))
	require.NoError(t, err)
	require.NoError(t, again.Put(PaidResponse{PurchaseID: fmt.Sprintf("%064x", 4), Expires: now.Add(3 * time.Hour).Unix(), Body: make([]byte, 4000)}))

	// A paywall whose store is full serves the response without the
	// purchase header.
	full, _ := newPaidStore(t)
	full.SetMaxBytes(1)
	h := newNarrowRig(t, func(c *Config) { c.Retrieval = &RetrievalConfig{Store: full} })
	res, body, _ := h.buy("/quote")
	require.Equal(t, http.StatusOK, res.StatusCode, string(body))
	require.Equal(t, h.answer, string(body))
	require.Empty(t, res.Header.Get(HeaderPurchase))
}

// A purchase ID names a transaction hash as the paywall reads it: a
// buyer holding the hash in lower case, or with space around it, names
// the same purchase (release-desk review, item 8).
func TestPurchaseID_ReadsATransactionHashAsThePaywallDoes(t *testing.T) {
	const tx = "9F86D081884C7D659A2FEAA0C55AD015A3BF4F1B2B0B822CD15D6C15B0F00A08"
	want := PurchaseID("aether-1", "aether1seller", Scheme, "aether1buyer", tx)
	for _, spelled := range []string{strings.ToLower(tx), " " + tx + "\n", "\t" + strings.ToLower(tx) + "\u3000"} {
		for _, scheme := range []string{Scheme, "exact", "upto"} {
			require.Equal(t, PurchaseID("aether-1", "aether1seller", scheme, "aether1buyer", tx), PurchaseID("aether-1", "aether1seller", scheme, "aether1buyer", spelled), "%s %q", scheme, spelled)
		}
		require.Equal(t, want, PurchaseID("aether-1", "aether1seller", Scheme, "aether1buyer", spelled))
	}
	// A request ID or an escrow id is taken as it is.
	for _, scheme := range []string{SchemePrepaid, SchemePull, SchemeEscrow} {
		require.NotEqual(t, PurchaseID("aether-1", "s", scheme, "b", "req-A"), PurchaseID("aether-1", "s", scheme, "b", "req-a"), scheme)
		require.NotEqual(t, PurchaseID("aether-1", "s", scheme, "b", "req-a"), PurchaseID("aether-1", "s", scheme, "b", " req-a"), scheme)
	}
	// Only a to z: the same in every language.
	require.Equal(t, "ABCß", PurchasePayment(Scheme, "abcß"))

	// End to end: the buyer computes the ID from a lower-case hash and
	// collects the kept response.
	h, _ := retrievalRig(t)
	res, body, hash := h.buy("/quote")
	id := PurchaseID("aether-testnet-1", h.payee.address, Scheme, h.buyer.address, strings.ToLower(hash))
	require.Equal(t, res.Header.Get(HeaderPurchase), id)
	res, got := h.get(PaidPathPrefix+id, h.paidAuth(h.buyer, id))
	require.Equal(t, http.StatusOK, res.StatusCode, string(got))
	require.Equal(t, string(body), string(got))
}
