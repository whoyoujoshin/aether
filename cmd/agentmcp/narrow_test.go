package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/paywall"
)

// narrowSeller is a paywall with an answer promise and kept paid
// responses, in front of an upstream the test steers.
type narrowSeller struct {
	srv      *httptest.Server
	answer   func() string
	served   int
	dropNext bool // lose the next paid reply on the way to the buyer
}

func newNarrowSeller(t *testing.T, f *fakeChain) *narrowSeller {
	t.Helper()
	sk, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	key, err := paywall.LoadOrCreatePaidKey(filepath.Join(t.TempDir(), "paid.key"))
	require.NoError(t, err)
	store, err := paywall.OpenPaidStore(t.TempDir(), key)
	require.NoError(t, err)
	s := &narrowSeller{}
	fresh := func() string { return fmt.Sprintf(`{"price":"1.25","asOf":%q}`, time.Now().UTC().Format(time.RFC3339)) }
	s.answer = fresh
	pw, err := paywall.New(paywall.Config{
		PayTo: sdk.AccAddress(sk.PubKey().Address()).String(), Price: math.NewInt(20_000), Network: chainID, Lookup: f.lookup,
		Receipts: &paywall.ReceiptConfig{Sign: func(msg []byte) ([]byte, []byte, error) {
			sig, err := sk.Sign(msg)
			return sig, sk.PubKey().Bytes(), err
		}},
		Promise:   &paywall.AnswerPromise{NonEmpty: true, Fields: []string{"price"}, Freshness: &paywall.AnswerFreshness{Field: "asOf", MaxAgeSeconds: 60}},
		Retrieval: &paywall.RetrievalConfig{Store: store},
	})
	require.NoError(t, err)
	paid := pw.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.served++
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, s.answer())
	}))
	mux := http.NewServeMux()
	mux.Handle(paywall.PaidPathPrefix, pw.PaidHandler())
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.dropNext && r.Header.Get(paywall.HeaderPayment) != "" {
			s.dropNext = false
			paid.ServeHTTP(httptest.NewRecorder(), r) // served and counted...
			panic(http.ErrAbortHandler)               // ...and the reply never arrives
		}
		paid.ServeHTTP(w, r)
	}))
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// The seller's paywall withholds an answer that breaks its promise;
// fetch_paid presents the same payment once more, and pays once.
func TestFetchPaid_ABrokenPromiseGetsOneFreeRetry(t *testing.T) {
	f := setupAgent(t)
	f.autoInclude = true
	was := promiseRetryWait
	promiseRetryWait = 10 * time.Millisecond
	t.Cleanup(func() { promiseRetryWait = was })
	s := newNarrowSeller(t, f)
	good := s.answer
	stale := func() string {
		return fmt.Sprintf(`{"price":"1.25","asOf":%q}`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	}
	// Stale once, then fresh: the retry gets the answer.
	s.answer = func() string {
		if s.served == 1 {
			return stale()
		}
		return good()
	}
	_, out, err := toolFetchPaid(context.Background(), nil, fetchPaidInput{URL: s.srv.URL + "/quote", MaxAmount: "0.05 AETH", IdempotencyKey: "q1"})
	require.NoError(t, err)
	require.Equal(t, "paid", out.Status)
	require.Equal(t, http.StatusOK, out.HTTPStatus, out.Body)
	require.Contains(t, out.Body, "1.25")
	require.Equal(t, 2, s.served)
	require.True(t, out.Receipt.Verified, out.Receipt.Problem)
	require.Len(t, f.broadcasts, 1, "paid once")

	// Stale every time: the stale answer never reaches the buyer, the
	// payment stays good, and a later call with the same key collects.
	s.served = 0
	s.answer = stale
	_, out, err = toolFetchPaid(context.Background(), nil, fetchPaidInput{URL: s.srv.URL + "/quote2", MaxAmount: "0.05 AETH", IdempotencyKey: "q2"})
	require.NoError(t, err)
	require.Equal(t, http.StatusBadGateway, out.HTTPStatus)
	require.NotContains(t, out.Body, "1.25")
	require.Contains(t, out.Message, "promise")
	require.Contains(t, out.Message, "same idempotencyKey")
	require.Equal(t, 2, s.served, "one retry, not more")
	s.answer = good
	_, out, err = toolFetchPaid(context.Background(), nil, fetchPaidInput{URL: s.srv.URL + "/quote2", MaxAmount: "0.05 AETH", IdempotencyKey: "q2"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, out.HTTPStatus, out.Body)
	require.Len(t, f.broadcasts, 2, "the second purchase was paid once too")
}

// A paid reply lost on the way: the seller won't serve the payment
// twice, but it kept the response for its buyer, and fetch_paid reads it
// with a request the agent signs.
func TestFetchPaid_ALostReplyIsReadFromTheSellersKeptCopy(t *testing.T) {
	f := setupAgent(t)
	f.autoInclude = true
	s := newNarrowSeller(t, f)
	s.dropNext = true
	// A POST: Go's client would quietly resend a GET whose reply was cut.
	in := fetchPaidInput{URL: s.srv.URL + "/quote", Method: "POST", Body: `{"pair":"AETH/USDC"}`, MaxAmount: "0.05 AETH", IdempotencyKey: "q1"}
	_, _, err := toolFetchPaid(context.Background(), nil, in)
	require.Error(t, err, "the reply was lost")
	require.Equal(t, 1, s.served)

	_, out, err := toolFetchPaid(context.Background(), nil, in)
	require.NoError(t, err)
	require.Equal(t, "paid", out.Status)
	require.Equal(t, http.StatusOK, out.HTTPStatus)
	require.Contains(t, out.Body, "1.25")
	require.Contains(t, out.Message, "read again")
	require.Equal(t, 1, s.served, "the upstream was asked once")
	require.Len(t, f.broadcasts, 1, "and paid once")
	require.True(t, out.Receipt.Verified, out.Receipt.Problem)
}
