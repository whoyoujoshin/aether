package paywall

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// While a slow upstream works, the call's record is already there and
// says so: an arbiter asked about the escrow then must not read "no
// such call" (review finding 4).
func TestEscrow_ACallBeingServedHasARecord(t *testing.T) {
	h := newEscrowHarness(t, nil)
	const body = `{"address":"aether1example"}`
	o := h.offer(body)
	id := h.lock(o, body, nil)
	var during *http.Response
	var duringRaw []byte
	h.upstream = func(w http.ResponseWriter, r *http.Request) {
		during, duringRaw = h.do(http.MethodGet, fmt.Sprintf("%s%d", CallPathPrefix, id), "", nil)
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"report":"slow but fine"}`)
	}
	res, _ := h.present(o, id, body)
	require.Equal(t, http.StatusOK, res.StatusCode)

	require.Equal(t, http.StatusOK, during.StatusCode, "the record while the call was being served: %s", duringRaw)
	var v CallView
	require.NoError(t, json.Unmarshal(duringRaw, &v))
	require.Equal(t, h.now.Unix(), v.Serving)
	require.Equal(t, id, v.EscrowID)
	require.Equal(t, o.Invoice, v.Invoice)
	require.Equal(t, HashHex([]byte(body)), v.RequestHash)
	require.Empty(t, v.Receipt)

	// Answered: the mark is gone and the receipt is there.
	rec, err := h.pw.cfg.Escrow.Calls.Get(id)
	require.NoError(t, err)
	require.Zero(t, rec.Serving)
	require.NotEmpty(t, rec.Receipt)
	require.Equal(t, http.StatusOK, rec.Status)
}

// A retry after a failed try keeps the failed try's receipt while it is
// being served.
func TestEscrow_ARetryBeingServedKeepsTheFailedReceipt(t *testing.T) {
	h := newEscrowHarness(t, nil)
	const body = `{}`
	o := h.offer(body)
	id := h.lock(o, body, nil)
	h.status = 503
	res, _ := h.present(o, id, body)
	require.Equal(t, 503, res.StatusCode)
	failed := res.Header.Get(HeaderReceipt)
	require.NotEmpty(t, failed)

	var during CallRecord
	h.upstream = func(w http.ResponseWriter, r *http.Request) {
		rec, err := h.pw.cfg.Escrow.Calls.Get(id)
		require.NoError(t, err)
		during = *rec
		fmt.Fprint(w, `{"report":"fine"}`)
	}
	res, _ = h.present(o, id, body)
	require.Equal(t, 200, res.StatusCode)
	require.NotZero(t, during.Serving)
	require.Equal(t, failed, during.Receipt)
	require.Equal(t, 503, during.Status)
}

// One test of "not served" for the paywall and the arbiter (review
// finding 5): a 403 frees the escrow for another try, as a 5xx does.
func TestUnserved(t *testing.T) {
	for status, want := range map[int]bool{200: false, 204: false, 400: false, 402: false, 404: false, 403: true, 500: true, 502: true, 503: true} {
		require.Equal(t, want, Unserved(status), "status %d", status)
		require.Equal(t, want, paymentUnserved(status), "status %d", status)
	}
	h := newEscrowHarness(t, nil)
	o := h.offer(`{}`)
	id := h.lock(o, `{}`, nil)
	h.status = 403
	res, _ := h.present(o, id, `{}`)
	require.Equal(t, 403, res.StatusCode)
	h.status = 200
	res, _ = h.present(o, id, `{}`)
	require.Equal(t, 200, res.StatusCode, "a 403 leaves the escrow good for another try")
}

// A response too big to keep is not served under an escrow: the buyer
// gets a 502 whose receipt hashes what it got, so the call is a failed
// one and not one that is always refundable (review finding 6).
func TestEscrow_AResponseTooBigToKeepIsNotServed(t *testing.T) {
	for name, upstream := range map[string]http.HandlerFunc{
		"big": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", fmt.Sprint(maxReceiptBody+1))
			chunk := []byte(strings.Repeat("x", 1<<20))
			for i := 0; i < maxReceiptBody>>20; i++ {
				_, _ = w.Write(chunk)
			}
			_, _ = w.Write([]byte("y"))
		},
		"stream": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			chunk := []byte(strings.Repeat("x", 1<<20))
			for i := 0; i <= maxReceiptBody>>20; i++ {
				_, _ = w.Write(chunk)
				w.(http.Flusher).Flush()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newEscrowHarness(t, nil)
			o := h.offer(`{}`)
			id := h.lock(o, `{}`, nil)
			h.upstream = upstream
			res, got := h.present(o, id, `{}`)
			require.Equal(t, http.StatusBadGateway, res.StatusCode)
			require.Contains(t, string(got), "response_not_escrowable")
			require.Equal(t, "application/json", res.Header.Get("Content-Type"))

			r, err := DecodeReceipt(res.Header.Get(HeaderReceipt))
			require.NoError(t, err)
			require.NoError(t, r.Verify())
			require.Equal(t, http.StatusBadGateway, r.Status)
			require.Equal(t, HashHex(got), r.ResponseHash, "the receipt hashes what the buyer got")

			rec, err := h.pw.cfg.Escrow.Calls.Get(id)
			require.NoError(t, err)
			require.True(t, rec.ResponseStored)
			require.Equal(t, r.ResponseHash, rec.ResponseHash)
			require.True(t, Unserved(rec.Status))
		})
	}

	// A small event stream is held and served whole, with its hash.
	h := newEscrowHarness(t, nil)
	o := h.offer(`{}`)
	id := h.lock(o, `{}`, nil)
	h.upstream = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		fmt.Fprint(w, "data: two\n\n")
	}
	res, got := h.present(o, id, `{}`)
	require.Equal(t, 200, res.StatusCode)
	require.Equal(t, "data: one\n\ndata: two\n\n", string(got))
	r, err := DecodeReceipt(res.Header.Get(HeaderReceipt))
	require.NoError(t, err)
	require.Equal(t, HashHex(got), r.ResponseHash)
}
