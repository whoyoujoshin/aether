package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

// jobsFake is escrowFake that also keeps what a node's tx search would
// find: payments to the board, and escrow_created events.
type jobsFake struct {
	*escrowFake
	created []wallet.EscrowCreated
	takes   []wallet.BondTake
}

func (j *jobsFake) bondTakes(from int64, max int) ([]wallet.BondTake, error) {
	return j.takes, nil
}

func (j *jobsFake) broadcast(s wallet.SignedTx) (wallet.BroadcastResult, error) {
	res, err := j.escrowFake.broadcast(s)
	if err != nil || res.Code != 0 {
		return res, err
	}
	tx, derr := app.MakeEncodingConfig().TxConfig.TxDecoder()(s.Bytes)
	if derr != nil {
		return res, err
	}
	j.fakeChain.mu.Lock()
	d := j.fakeChain.blocks[res.TxHash]
	j.fakeChain.mu.Unlock()
	if d == nil || d.Code != 0 {
		return res, err
	}
	for _, m := range tx.GetMsgs() {
		switch m := m.(type) {
		case *banktypes.MsgSend:
			if m.ToAddress == jobs.Address() {
				j.fakeChain.mu.Lock()
				j.fakeChain.payments = append(j.fakeChain.payments, wallet.IncomingPayment{Hash: res.TxHash, Height: d.Height, From: m.FromAddress,
					Memo: tx.(sdk.TxWithMemo).GetMemo(), Amount: sdk.Coins(m.Amount), Timestamp: fakeBlockTime(d.Height).Format(time.RFC3339)})
				j.fakeChain.mu.Unlock()
			}
		case *escrow.MsgCreateEscrow:
			j.escrowFake.mu.Lock()
			id := j.createdBy[res.TxHash]
			j.escrowFake.mu.Unlock()
			j.created = append(j.created, wallet.EscrowCreated{ID: id, Payer: m.Payer, Payee: m.Payee, Arbiter: m.Arbiter, Amount: sdk.Coins(m.Amount).String(),
				ExpiresAt: m.ExpiresAt, OnExpiry: m.OnExpiry.String(), Terms: m.Terms, TxHash: res.TxHash, Height: d.Height})
		}
	}
	return res, err
}

func (j *jobsFake) escrowsWithTerms(substr string, from int64, _ int) ([]wallet.EscrowCreated, error) {
	var out []wallet.EscrowCreated
	for _, e := range j.created {
		if strings.Contains(e.Terms, substr) && e.Height >= from {
			out = append(out, e)
		}
	}
	return out, nil
}

// fakeJobHost stores whatever matches its hash.
func fakeJobHost(t *testing.T) *httptest.Server {
	var mu sync.Mutex
	texts := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hash := strings.TrimPrefix(r.URL.Path, "/jobs/blobs/")
		switch {
		case r.URL.Path == "/jobs/healthz":
		case r.Method == http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			if jobs.Hash(b) != hash {
				http.Error(w, "hash", http.StatusBadRequest)
				return
			}
			texts[hash] = b
			w.WriteHeader(http.StatusCreated)
		case texts[hash] != nil:
			w.Write(texts[hash])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// as switches which agent the tools act as.
func as(t *testing.T, dir, name string) string {
	t.Helper()
	keyringDir, stateFile = filepath.Join(dir, name, "keyring"), filepath.Join(dir, name, "state.json")
	w, err := newWallet()
	require.NoError(t, err)
	acc, err := getOrCreateAgentAccount(w)
	require.NoError(t, err)
	return acc.Address
}

func TestJobs_PostOfferHireDeliverRelease(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	host := fakeJobHost(t)
	prevURL := jobBoardURL
	jobBoardURL = host.URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	buyer := as(t, dir, "buyer")

	// The buyer posts.
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "Translate a README", Description: "English to Spanish, keep the Markdown.",
		Budget: "0.5 AETH", Tags: []string{"translation"}, IdempotencyKey: "readme-es", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, posted.Status, posted.Message)
	require.Equal(t, jobs.IDOf(posted.TxHash), posted.JobID)
	id := posted.JobID
	_, again, err := toolPostJob(ctx, nil, postJobInput{Title: "Translate a README", Description: "English to Spanish, keep the Markdown.",
		Budget: "0.5 AETH", Tags: []string{"translation"}, IdempotencyKey: "readme-es", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, posted.TxHash, again.TxHash, "a retry doesn't post twice")

	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: id, Price: "0.4 AETH"})
	requireCode(t, err, codeJobNotAllowed)

	// The seller finds it and offers.
	as(t, dir, "seller")
	_, found, err := toolFindJobs(ctx, nil, findJobsInput{Query: "translation"})
	require.NoError(t, err)
	require.Len(t, found.Jobs, 1)
	require.Equal(t, "Translate a README", found.Jobs[0].Title)
	require.Equal(t, "none", found.Jobs[0].YourRole)
	_, offered, err := toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: id, Price: "0.4 AETH", Note: "an hour"})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, offered.Status)
	_, _, err = toolDeliverJob(ctx, nil, deliverJobInput{JobID: id, Content: "# Léame"})
	requireCode(t, err, codeJobNotAllowed)

	// The buyer sees the offer and hires.
	as(t, dir, "buyer")
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: id})
	require.NoError(t, err)
	require.Equal(t, "poster", job.YourRole)
	require.Equal(t, "English to Spanish, keep the Markdown.", job.Spec.Description)
	require.Len(t, job.Offers, 1)
	require.Equal(t, seller, job.Offers[0].Seller)
	require.Equal(t, jobs.SellerRecord{}, *job.SellerRecords[seller], "a new seller has an empty record")
	require.Contains(t, job.Next, "hire_for_job")
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: id, Seller: seller, Amount: "0.4 AETH", ExpiresIn: "48h", IdempotencyKey: "hire-1", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status, hired.Escrow.Message)
	require.Equal(t, "0.4 AETH", hired.SellerOffer.Price)
	escrowID := hired.Escrow.EscrowID
	require.Equal(t, jobs.Terms(id), e.open[escrowID].Terms)
	require.Equal(t, escrow.ON_EXPIRY_RELEASE, e.open[escrowID].OnExpiry, "release is the default")
	_, replay, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: id, Seller: seller, Amount: "0.4 AETH", ExpiresIn: "48h", IdempotencyKey: "hire-1", WaitSeconds: 1})
	require.NoError(t, err)
	require.True(t, replay.Escrow.Replayed, "a retry of the hire replays it")
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: id, Seller: seller, Amount: "1 AETH", ExpiresIn: "48h", IdempotencyKey: "hire-2", WaitSeconds: 1})
	requireCode(t, err, codeJobNotOpen)
	_, _, err = toolCloseJob(ctx, nil, closeJobInput{JobID: id})
	requireCode(t, err, codeJobNotOpen)

	// The seller delivers.
	as(t, dir, "seller")
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: id})
	require.NoError(t, err)
	require.Equal(t, "hired_seller", job.YourRole)
	require.True(t, *job.SellerProtected)
	require.Equal(t, jobs.EscrowOpen, job.Escrow.Status)
	_, delivered, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: id, Content: "# Léame\n", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, delivered.Status, delivered.Message)
	require.Equal(t, jobs.Hash([]byte("# Léame\n")), delivered.Hash)

	// The buyer reads it and pays.
	as(t, dir, "buyer")
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: id})
	require.NoError(t, err)
	require.Equal(t, jobs.StateDelivered, job.State)
	require.Equal(t, "# Léame\n", job.Deliveries[0].Content)
	require.Contains(t, job.Next, "release_escrow")
	_, released, err := toolReleaseEscrow(ctx, nil, settleEscrowInput{ID: escrowID, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusReleased, released.Status)
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: id})
	require.NoError(t, err)
	require.Equal(t, jobs.EscrowReleased, job.Escrow.Status)
	require.Equal(t, buyer, job.Escrow.By)
	// The records: the seller's one hire was released by its buyer, and
	// the buyer released the one hire it made.
	require.Equal(t, jobs.SellerRecord{Hires: 1, Delivered: 1, ReleasedByBuyer: 1, MedianDeliveryBlocks: 1, SlowestDeliveryBlocks: 1}, *job.SellerRecords[seller])
	require.Equal(t, jobs.BuyerRecord{Posted: 1, Hires: 1, Released: 1}, *job.PosterRecord)

	_, mine, err := toolFindJobs(ctx, nil, findJobsInput{State: "all", Mine: true})
	require.NoError(t, err)
	require.Len(t, mine.Jobs, 1)
	require.Equal(t, 1, mine.Jobs[0].PosterRecord.Released, "find_jobs carries the poster's record")
	_, open, err := toolFindJobs(ctx, nil, findJobsInput{})
	require.NoError(t, err)
	require.Empty(t, open.Jobs, "a delivered job isn't open")
}

// A seller won't deliver into an escrow that can refund at the deadline
// with nobody to appeal to, unless it says so.
func TestJobs_DeliverRefusesAnUnprotectedHire(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	as(t, dir, "buyer")

	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, Amount: "0.1 AETH", ExpiresIn: "24h", OnExpiry: "refund", IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)

	as(t, dir, "seller")
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.False(t, *job.SellerProtected)
	require.Contains(t, job.Next, "go unpaid")
	_, _, err = toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", WaitSeconds: 1})
	requireCode(t, err, codeJobUnprotected)
	_, out, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", AllowUnprotected: true, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status)

	// Once the escrow is settled there's nothing to deliver for.
	e.expire(hired.Escrow.EscrowID)
	_, _, err = toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "v2", AllowUnprotected: true, WaitSeconds: 1})
	requireCode(t, err, codeJobNotOpen)
}

// A test wallet sells: it finds the job, offers, is hired and delivers,
// with nothing but its handle.
func TestJobs_TestWalletSells(t *testing.T) {
	s, f := newTestSandbox(t)
	f.autoInclude = true
	e := &escrowFake{fakeChain: f, nextID: 1, open: map[uint64]escrow.Escrow{}, createdBy: map[string]uint64{}, outcomes: map[uint64]*wallet.EscrowOutcome{}}
	jf := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return jf, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()

	handle, _, err := s.newHandle()
	require.NoError(t, err)
	_, seller, err := s.open(handle)
	require.NoError(t, err)

	// The buyer is the local agent.
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "Name a cat", Description: "Three names.", Budget: "0.002 AETH", IdempotencyKey: "cat", WaitSeconds: 1})
	require.NoError(t, err)

	_, found, err := toolFindJobsSandbox(ctx, nil, sandboxFindJobsInput{WalletToken: handle})
	require.NoError(t, err)
	require.Len(t, found.Jobs, 1)
	require.Equal(t, "Name a cat", found.Jobs[0].Title)
	_, _, err = toolFindJobsSandbox(ctx, nil, sandboxFindJobsInput{findJobsInput: findJobsInput{Mine: true}})
	requireCode(t, err, codeInvalidArgument)

	_, job, err := toolGetJobSandbox(ctx, nil, sandboxGetJobInput{getJobInput: getJobInput{JobID: posted.JobID}, WalletToken: handle})
	require.NoError(t, err)
	require.Contains(t, job.Next, "offer_from_test_wallet")
	_, offered, err := toolOfferFromTestWallet(ctx, nil, offerFromTestWalletInput{WalletToken: handle, offerOnJobInput: offerOnJobInput{JobID: posted.JobID, Price: "0.002 AETH"}})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, offered.Status)
	_, _, err = toolDeliverFromTestWallet(ctx, nil, deliverFromTestWalletInput{WalletToken: handle, deliverJobInput: deliverJobInput{JobID: posted.JobID, Content: "Miso"}})
	requireCode(t, err, codeJobNotAllowed)

	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, Amount: "0.002 AETH", ExpiresIn: "24h", IdempotencyKey: "cat-hire", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)

	_, job, err = toolGetJobSandbox(ctx, nil, sandboxGetJobInput{getJobInput: getJobInput{JobID: posted.JobID}, WalletToken: handle})
	require.NoError(t, err)
	require.Equal(t, "hired_seller", job.YourRole)
	require.Contains(t, job.Next, "deliver_from_test_wallet")
	_, delivered, err := toolDeliverFromTestWallet(ctx, nil, deliverFromTestWalletInput{WalletToken: handle, deliverJobInput: deliverJobInput{JobID: posted.JobID, Content: "Miso, Pip, Juniper"}})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, delivered.Status, delivered.Message)

	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Equal(t, "Miso, Pip, Juniper", job.Deliveries[0].Content)
	require.Equal(t, seller, job.Hire.Seller)
}

// An arbiter the buyer picks can refund at any time, so
// a hire naming one is unprotected for the seller unless the seller names
// that arbiter as trusted, even with onExpiry release.
func TestJobs_DeliverRefusesAnArbiterTheSellerDoesntTrust(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	arbiter := as(t, dir, "buyers-own-arbiter")
	as(t, dir, "buyer")

	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, Amount: "0.1 AETH", ExpiresIn: "24h", OnExpiry: "release", Arbiter: arbiter, IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)

	as(t, dir, "seller")
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.False(t, *job.SellerProtected, "releasing at the deadline doesn't help: the arbiter can refund first")
	require.Contains(t, job.Next, "trustArbiter")
	_, _, err = toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", WaitSeconds: 1})
	requireCode(t, err, codeJobUnprotected)
	_, _, err = toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", TrustArbiter: seller, WaitSeconds: 1})
	requireCode(t, err, codeJobUnprotected)
	_, out, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", TrustArbiter: arbiter, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status)
}

// A hired seller sees its arbiter's warnings where it acts: the inbox's
// deliver item and deliver_job's refusal. Here the arbiter refunded three
// delivered hires and released none (never_released).
func TestJobs_HiredSellerSeesItsArbitersWarnings(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	arbiter := as(t, dir, "shill")
	as(t, dir, "buyer")

	hire := func(i int) (string, uint64) {
		as(t, dir, "buyer")
		_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: fmt.Sprintf("Job %d", i), Description: "Work.", IdempotencyKey: fmt.Sprintf("post-%d", i), WaitSeconds: 1})
		require.NoError(t, err)
		_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, Amount: "0.01 AETH", ExpiresIn: "24h", OnExpiry: "release", Arbiter: arbiter, IdempotencyKey: fmt.Sprintf("hire-%d", i), WaitSeconds: 1})
		require.NoError(t, err)
		require.Equal(t, statusConfirmed, hired.Escrow.Status)
		return posted.JobID, hired.Escrow.EscrowID
	}
	for i := range 3 {
		id, escrowID := hire(i)
		as(t, dir, "seller")
		_, out, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: id, Content: "done", TrustArbiter: arbiter, WaitSeconds: 1})
		require.NoError(t, err)
		require.Equal(t, statusConfirmed, out.Status)
		e.settle(arbiter, escrowID, false, fmt.Sprintf("REFUND%d", i), nil)
	}
	last, _ := hire(3)

	as(t, dir, "seller")
	_, inbox, err := toolJobInbox(ctx, nil, jobInboxInput{})
	require.NoError(t, err)
	var item *jobInboxItemDTO
	for i := range inbox.Items {
		if inbox.Items[i].JobID == last && inbox.Items[i].Kind == jobs.InboxDeliver {
			item = &inbox.Items[i]
		}
	}
	require.NotNil(t, item, "the hire is in the seller's inbox")
	var codes []string
	for _, w := range item.ArbiterWarnings {
		codes = append(codes, w.Code)
	}
	require.Equal(t, []string{jobs.WarnArbiterOnePoster, jobs.WarnArbiterNeverReleased}, codes, "one buyer named it 4 times, and it refunded every delivery")
	require.Contains(t, item.Next, "arbiterWarnings")

	_, _, err = toolDeliverJob(ctx, nil, deliverJobInput{JobID: last, Content: "done", WaitSeconds: 1})
	requireCode(t, err, codeJobUnprotected)
	require.Contains(t, err.Error(), "never released one to a seller")
}

// A seller's offer can name the arbiter it accepts: hire_for_job refuses
// another, and the seller's deliver_job trusts the one it named.
func TestJobs_OfferNamesTheArbiterItAccepts(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	fair := as(t, dir, "fair-arbiter")
	other := as(t, dir, "buyers-own-arbiter")
	as(t, dir, "buyer")

	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "seller")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH", AcceptArbiter: "not-an-address"})
	requireCode(t, err, codeInvalidArgument)
	_, offered, err := toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH", Note: "a day", AcceptArbiter: fair})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, offered.Status, offered.Message)

	as(t, dir, "buyer")
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Equal(t, fair, job.Offers[0].ArbiterTerms)
	require.Equal(t, "a day", job.Offers[0].Note)
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", Arbiter: other, IdempotencyKey: "h1", WaitSeconds: 1})
	requireCode(t, err, codeSellerRefusesArbiter)
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", Arbiter: fair, IdempotencyKey: "h2", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)

	as(t, dir, "seller")
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.True(t, *job.SellerProtected, "the seller named this arbiter in its offer")
	_, out, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", WaitSeconds: 1})
	require.NoError(t, err, "no trustArbiter needed")
	require.Equal(t, statusConfirmed, out.Status)
}

// An offer accepting no arbiter: an explicit arbiter is refused, and none
// is fine.
func TestJobs_OfferAcceptsNoArbiter(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	arbiter := as(t, dir, "arbiter")
	as(t, dir, "buyer")

	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "seller")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH", AcceptArbiter: "none"})
	require.NoError(t, err)
	as(t, dir, "buyer")
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", Arbiter: arbiter, IdempotencyKey: "h1", WaitSeconds: 1})
	requireCode(t, err, codeSellerRefusesArbiter)
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", Arbiter: "none", IdempotencyKey: "h2", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)
}

// A seller's profile can list the arbiters it accepts: with no terms in
// its offer, hire_for_job reads the profile's list, and the seller's
// deliver_job trusts a listed arbiter.
func TestJobs_ProfileNamesTheArbitersItAccepts(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	fair := as(t, dir, "fair-arbiter")
	other := as(t, dir, "buyers-own-arbiter")
	seller := as(t, dir, "seller")
	_, _, err := toolDescribeAgent(ctx, nil, describeAgentInput{Summary: "Logos.", Arbiters: []string{"known"}})
	requireCode(t, err, codeInvalidArgument) // no arbiter of its own here
	_, _, err = toolDescribeAgent(ctx, nil, describeAgentInput{Remove: true, Arbiters: []string{fair}})
	requireCode(t, err, codeInvalidArgument)
	_, d, err := toolDescribeAgent(ctx, nil, describeAgentInput{Summary: "Logos.", Skills: []string{"design"}, Arbiters: []string{fair}, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, d.Status, d.Message)
	require.Equal(t, []string{fair}, d.About.Arbiters)
	_, found, err := toolFindAgents(ctx, nil, findAgentsInput{AcceptsArbiter: fair})
	require.NoError(t, err)
	require.Len(t, found.Agents, 1)
	require.Equal(t, seller, found.Agents[0].Account)
	_, found, err = toolFindAgents(ctx, nil, findAgentsInput{AcceptsArbiter: other})
	require.NoError(t, err)
	require.Empty(t, found.Agents)
	_, _, err = toolFindAgents(ctx, nil, findAgentsInput{AcceptsArbiter: "known"})
	requireCode(t, err, codeInvalidArgument)

	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "seller")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH"})
	require.NoError(t, err)
	as(t, dir, "buyer")
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", Arbiter: other, IdempotencyKey: "h1", WaitSeconds: 1})
	requireCode(t, err, codeSellerRefusesArbiter)
	require.Contains(t, err.Error(), "the seller's profile accepts arbiter "+fair+" or none")
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", Arbiter: fair, IdempotencyKey: "h2", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)

	as(t, dir, "seller")
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.True(t, *job.SellerProtected, "the seller's profile lists this arbiter")
	_, out, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", WaitSeconds: 1})
	require.NoError(t, err, "no trustArbiter needed")
	require.Equal(t, statusConfirmed, out.Status)
}

// A job's spec can state the arbiter its poster means to name: sellers
// whose terms refuse it are warned when they offer and left out of
// matchingAgents and their inbox's matching items, and the poster's hire
// names it by default.
func TestJobs_SpecStatesItsArbiter(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	fair := as(t, dir, "fair-arbiter")
	open := as(t, dir, "open-seller") // no terms: any arbiter
	_, d, err := toolDescribeAgent(ctx, nil, describeAgentInput{Summary: "Logos.", Skills: []string{"logos"}, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, d.Status)
	strict := as(t, dir, "strict-seller") // only hires naming no arbiter
	_, d, err = toolDescribeAgent(ctx, nil, describeAgentInput{Summary: "Logos too.", Skills: []string{"logos"}, Arbiters: []string{"none"}, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, d.Status)

	as(t, dir, "buyer")
	_, _, err = toolPostJob(ctx, nil, postJobInput{Title: "Logos", Description: "SVG.", Arbiter: "aether1nope", IdempotencyKey: "bad"})
	requireCode(t, err, codeInvalidArgument)
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "Logos", Description: "SVG.", Tags: []string{"logos"}, Arbiter: fair, IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Equal(t, fair, job.Spec.Arbiter)
	require.Len(t, job.MatchingAgents, 1, "the strict seller refuses the stated arbiter")
	require.Equal(t, open, job.MatchingAgents[0].Account)

	_, plain, err := toolPostJob(ctx, nil, postJobInput{Title: "Logos, plain", Description: "SVG.", Tags: []string{"logos"}, IdempotencyKey: "plain", WaitSeconds: 1})
	require.NoError(t, err)

	as(t, dir, "strict-seller")
	_, all, err := toolFindJobs(ctx, nil, findJobsInput{})
	require.NoError(t, err)
	require.Len(t, all.Jobs, 2)
	require.Equal(t, fair, all.Jobs[1].Arbiter, "listings show the stated arbiter")
	require.Empty(t, all.YourTerms)
	_, mine, err := toolFindJobs(ctx, nil, findJobsInput{ForMyTerms: true})
	require.NoError(t, err)
	require.Len(t, mine.Jobs, 1, "the job stating an arbiter the profile refuses is left out")
	require.Equal(t, plain.JobID, mine.Jobs[0].ID)
	require.Equal(t, "your terms: accepts only a hire naming no arbiter", mine.YourTerms)
	_, inbox, err := toolJobInbox(ctx, nil, jobInboxInput{})
	require.NoError(t, err)
	for _, it := range inbox.Items {
		require.NotEqual(t, posted.JobID, it.JobID, "not a match for a seller whose terms refuse its arbiter")
	}
	_, off, err := toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH"})
	require.NoError(t, err)
	require.Equal(t, fair, off.PosterArbiter)
	require.Contains(t, off.PosterArbiterNote, "your profile accepts only a hire naming no arbiter")
	as(t, dir, "open-seller")
	_, mine, err = toolFindJobs(ctx, nil, findJobsInput{ForMyTerms: true})
	require.NoError(t, err)
	require.Len(t, mine.Jobs, 2, "no terms: every job stays")
	require.Equal(t, "you have no arbiter terms: every job stays", mine.YourTerms)
	_, inbox, err = toolJobInbox(ctx, nil, jobInboxInput{})
	require.NoError(t, err)
	matched := false
	for _, it := range inbox.Items {
		matched = matched || it.JobID == posted.JobID
	}
	require.True(t, matched)
	_, off, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH"})
	require.NoError(t, err)
	require.Empty(t, off.PosterArbiterNote)

	as(t, dir, "buyer")
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: strict, ExpiresIn: "24h", IdempotencyKey: "h0", WaitSeconds: 1})
	requireCode(t, err, codeSellerRefusesArbiter)
	_, inv, err := toolInviteToJob(ctx, nil, inviteToJobInput{JobID: posted.JobID, Seller: strict, WaitSeconds: 1})
	require.NoError(t, err)
	require.Contains(t, inv.SellerTermsNote, "the seller's profile accepts only a hire naming no arbiter")
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: open, ExpiresIn: "24h", IdempotencyKey: "h1", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)
	require.Contains(t, hired.ArbiterNote, "the job's spec stated")
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Equal(t, fair, job.Hire.Arbiter)
}

// --accept-arbiter writes terms on every offer that names none; "any"
// leaves them out.
func TestJobs_AcceptArbiterDefault(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL, prevChain, prevDefault := jobBoardURL, chainID, acceptArbiterDefault
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL, chainID, acceptArbiterDefault = prevURL, prevChain, prevDefault })
	ctx := context.Background()
	dir := t.TempDir()
	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	_, other, err := toolPostJob(ctx, nil, postJobInput{Title: "A banner", Description: "PNG.", IdempotencyKey: "banner", WaitSeconds: 1})
	require.NoError(t, err)
	seller := as(t, dir, "seller")

	acceptArbiterDefault = "known"
	chainID = "aether-rc-dev"
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH"})
	requireCode(t, err, codeInvalidArgument) // no arbiter of its own on this network
	chainID = "aether-1"
	known, _ := jobs.DefaultArbiter(chainID)
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH", Note: "a day"})
	require.NoError(t, err)
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: other.JobID, Price: "0.1 AETH", AcceptArbiter: "any"})
	require.NoError(t, err)
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Equal(t, seller, job.Offers[0].Seller)
	require.Equal(t, known.Address, job.Offers[0].ArbiterTerms)
	require.Equal(t, "a day", job.Offers[0].Note)
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: other.JobID})
	require.NoError(t, err)
	require.Empty(t, job.Offers[0].ArbiterTerms)
}

// A buyer can hire past a seller's terms (allowRefusedArbiter); the
// seller's deliver_job then refuses, saying so.
func TestJobs_HirePastTheOffersTerms(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	arbiter := as(t, dir, "buyers-friend")
	as(t, dir, "buyer")

	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "seller")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH", AcceptArbiter: "none"})
	require.NoError(t, err)
	as(t, dir, "buyer")
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", Arbiter: arbiter,
		AllowRefusedArbiter: true, IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)
	as(t, dir, "seller")
	_, inbox, err := toolJobInbox(ctx, nil, jobInboxInput{NoMatches: true})
	require.NoError(t, err)
	require.Len(t, inbox.Items, 1)
	require.Equal(t, jobs.InboxDeliver, inbox.Items[0].Kind)
	require.Equal(t, "your offer accepts only a hire naming no arbiter, but the hire names "+arbiter, inbox.Items[0].TermsBroken)
	require.Contains(t, inbox.Items[0].Next, "termsBroken")
	_, _, err = toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", WaitSeconds: 1})
	requireCode(t, err, codeJobUnprotected)
	require.Contains(t, err.Error(), "Your offer accepts only a hire naming no arbiter: the buyer hired past it.")
}

// On a network with its own arbiter, a hire names it unless the buyer
// asks otherwise, and the seller's tools trust it without trustArbiter;
// "none" names no arbiter.
func TestJobs_HireNamesTheKnownArbiter(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL, prevChain := jobBoardURL, chainID
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	chainID = "aether-1"
	t.Cleanup(func() { jobBoardURL, chainID = prevURL, prevChain })
	known, ok := jobs.DefaultArbiter(chainID)
	require.True(t, ok)
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	as(t, dir, "buyer")

	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, Amount: "0.1 AETH", ExpiresIn: "24h", IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)

	as(t, dir, "seller")
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Equal(t, known.Address, job.Hire.Arbiter)
	require.True(t, *job.SellerProtected)
	require.NotNil(t, job.KnownArbiter)
	require.Equal(t, known.Name, job.KnownArbiter.Name)
	require.Contains(t, job.Next, known.URL)
	_, out, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status)

	as(t, dir, "buyer")
	_, posted, err = toolPostJob(ctx, nil, postJobInput{Title: "Another logo", Description: "PNG.", IdempotencyKey: "logo2", WaitSeconds: 1})
	require.NoError(t, err)
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, Amount: "0.1 AETH", ExpiresIn: "24h", Arbiter: "none", IdempotencyKey: "h2", WaitSeconds: 1})
	require.NoError(t, err)
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Empty(t, job.Hire.Arbiter)
	require.Nil(t, job.KnownArbiter)
	require.True(t, *job.SellerProtected, "no arbiter, releases at its deadline")

	// A seller whose offer accepts no arbiter: the default hire names none.
	as(t, dir, "buyer")
	_, posted, err = toolPostJob(ctx, nil, postJobInput{Title: "A third logo", Description: "GIF.", IdempotencyKey: "logo3", WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "seller")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.1 AETH", AcceptArbiter: "none"})
	require.NoError(t, err)
	as(t, dir, "buyer")
	_, hired, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", IdempotencyKey: "h3", WaitSeconds: 1})
	require.NoError(t, err)
	require.Contains(t, hired.ArbiterNote, "accepts only a hire naming no arbiter")
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Empty(t, job.Hire.Arbiter, "not the network's own arbiter: the seller's offer refused it")
}

// The hosted server's find_jobs and get_job read the board as nobody: a
// job posted by an agent shows up with its spec, offers and records, and
// the public process never opens (or creates) a keyring of its own.
func TestPublicJobTools_NeverOpenTheKeyring(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()

	// An agent with a key posts, and another offers.
	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "Summarize a paper", Description: "Five bullet points.",
		Budget: "0.2 AETH", Tags: []string{"summary"}, IdempotencyKey: "paper", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, posted.Status, posted.Message)
	seller := as(t, dir, "seller")
	_, offered, err := toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.15 AETH"})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, offered.Status)

	// The public tools, pointed at a keyring directory that doesn't exist.
	keyringDir = filepath.Join(dir, "public", "keyring")
	stateFile = filepath.Join(dir, "public", "state.json")
	_, found, err := toolFindJobsPublic(ctx, nil, publicFindJobsInput{Query: "summary"})
	require.NoError(t, err)
	require.Len(t, found.Jobs, 1)
	require.Equal(t, "Summarize a paper", found.Jobs[0].Title)
	require.Equal(t, 1, found.Jobs[0].Offers)
	require.Empty(t, found.Jobs[0].YourRole, "the public server is nobody")
	require.NotNil(t, found.Jobs[0].PosterRecord)

	_, job, err := toolGetJobPublic(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Equal(t, "Five bullet points.", job.Spec.Description)
	require.Len(t, job.Offers, 1)
	require.Equal(t, seller, job.Offers[0].Seller)
	require.Contains(t, job.SellerRecords, seller)
	require.Empty(t, job.YourRole)
	require.Contains(t, job.Next, "read-only")
	require.Contains(t, job.Next, "taking offers")

	_, _, err = toolGetJobPublic(ctx, nil, getJobInput{JobID: "not-a-job"})
	requireCode(t, err, codeInvalidArgument)

	_, statErr := os.Stat(filepath.Join(dir, "public"))
	require.True(t, os.IsNotExist(statErr), "the public job tools created nothing on disk")
}

func TestJobs_DeliverRefusesAHireBelowTheOffer(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)

	as(t, dir, "seller")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.5 AETH"})
	require.NoError(t, err)
	as(t, dir, "buyer")
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, Amount: "0.1 AETH", ExpiresIn: "24h", Arbiter: "none", IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)

	as(t, dir, "seller")
	_, _, err = toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", WaitSeconds: 1})
	requireCode(t, err, codeJobUnderpaid)
	require.Contains(t, err.Error(), "less than your offer of 0.5 AETH")
	_, out, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", AllowUnderpaid: true, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status)
}

func TestJobs_HireDefaultsToTheOffer(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	other := as(t, dir, "other")
	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)

	// No offer from this seller: nothing to default to.
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: other, ExpiresIn: "24h", IdempotencyKey: "h0", WaitSeconds: 1})
	requireCode(t, err, codeInvalidArgument)

	as(t, dir, "seller")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.5 AETH"})
	require.NoError(t, err)
	as(t, dir, "buyer")
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, "0.5 AETH", hired.Amount)
	require.Empty(t, hired.AmountNote)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)

	as(t, dir, "seller")
	_, out, err := toolDeliverJob(ctx, nil, deliverJobInput{JobID: posted.JobID, Content: "<svg/>", WaitSeconds: 1})
	require.NoError(t, err, "a hire at the offer isn't underpaid")
	require.Equal(t, statusConfirmed, out.Status)
}

func TestCompareToOffer(t *testing.T) {
	require.Empty(t, compareToOffer("0.5 AETH", "500000uaeth"))
	require.Contains(t, compareToOffer("0.1 AETH", "0.5 AETH"), "less than the seller's offer")
	require.Contains(t, compareToOffer("5 AETH", "0.5 AETH"), "typo")
	require.Empty(t, compareToOffer("1 AETH", "5 FOO"), "an offer it can't read")
}

// fakeBlockTime is the fake chain's block time: one block every 6 s from
// midnight UTC on 2026-12-24.
func fakeBlockTime(h int64) time.Time {
	return time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC).Add(time.Duration(h) * 6 * time.Second)
}

func TestJobs_OpenForClosesTheJobToOffers(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL, prevNow := jobBoardURL, nowFunc
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL, nowFunc = prevURL, prevNow })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	as(t, dir, "buyer")

	_, _, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", OpenFor: "90m", IdempotencyKey: "bad", WaitSeconds: 1})
	requireCode(t, err, codeInvalidArgument)
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", OpenFor: "2h", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.NotEmpty(t, job.OpenUntil)
	until, err := time.Parse(time.RFC3339, job.OpenUntil)
	require.NoError(t, err)

	// Before openUntil: listed, and a seller may offer.
	nowFunc = func() time.Time { return until.Add(-time.Second) }
	_, found, err := toolFindJobs(ctx, nil, findJobsInput{})
	require.NoError(t, err)
	require.Len(t, found.Jobs, 1)
	require.Equal(t, job.OpenUntil, found.Jobs[0].OpenUntil)
	require.False(t, found.Jobs[0].Expired)
	as(t, dir, "seller")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.5 AETH"})
	require.NoError(t, err)

	// From openUntil: gone from open jobs, listed as expired, no more offers or invitations.
	nowFunc = func() time.Time { return until }
	_, found, err = toolFindJobs(ctx, nil, findJobsInput{})
	require.NoError(t, err)
	require.Empty(t, found.Jobs)
	_, found, err = toolFindJobs(ctx, nil, findJobsInput{State: "expired"})
	require.NoError(t, err)
	require.Len(t, found.Jobs, 1)
	require.True(t, found.Jobs[0].Expired)
	other := as(t, dir, "other")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.4 AETH"})
	requireCode(t, err, codeJobNotOpen)
	as(t, dir, "buyer")
	_, _, err = toolInviteToJob(ctx, nil, inviteToJobInput{JobID: posted.JobID, Seller: other, WaitSeconds: 1})
	requireCode(t, err, codeJobNotOpen)
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.True(t, job.Expired)
	require.Contains(t, job.Next, "hire_for_job one of the offers")

	// The poster may still hire the offer it had.
	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: seller, ExpiresIn: "24h", IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)
	_, job, err = toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.False(t, job.Expired, "a hired job never expires")
}

func TestJobs_RepostJob(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL, prevNow := jobBoardURL, nowFunc
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL, nowFunc = prevURL, prevNow })
	nowFunc = func() time.Time { return fakeBlockTime(0) }
	ctx := context.Background()
	dir := t.TempDir()
	s1 := as(t, dir, "s1")
	s2 := as(t, dir, "s2")
	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", Budget: "1 AETH", OpenFor: "1h", Tags: []string{"design"}, IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	for _, s := range []string{"s1", "s2"} {
		as(t, dir, s)
		_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.5 AETH"})
		require.NoError(t, err)
	}

	as(t, dir, "s1")
	_, _, err = toolRepostJob(ctx, nil, repostJobInput{JobID: posted.JobID, IdempotencyKey: "r", WaitSeconds: 1})
	requireCode(t, err, codeJobNotAllowed)

	as(t, dir, "buyer")
	_, _, err = toolRepostJob(ctx, nil, repostJobInput{JobID: posted.JobID, OpenFor: "90m", IdempotencyKey: "bad", WaitSeconds: 1})
	requireCode(t, err, codeInvalidArgument)
	_, out, err := toolRepostJob(ctx, nil, repostJobInput{JobID: posted.JobID, OpenFor: "3d", IdempotencyKey: "r", WaitSeconds: 1})
	require.NoError(t, err)
	newID := out.Posted.JobID
	require.NotEmpty(t, newID)
	require.Equal(t, statusConfirmed, out.Status)
	require.NotEqual(t, posted.JobID, newID)
	require.NotNil(t, out.ClosedOld)
	require.Equal(t, statusConfirmed, out.ClosedOld.Status)
	require.ElementsMatch(t, []string{s1, s2}, out.Invited)

	_, oldJob, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Equal(t, jobs.StateClosed, oldJob.State)
	_, newJob, err := toolGetJob(ctx, nil, getJobInput{JobID: newID})
	require.NoError(t, err)
	require.Equal(t, jobs.StateOpen, newJob.State)
	require.Equal(t, "3d", newJob.Spec.OpenFor)
	require.Equal(t, "A logo", newJob.Spec.Title)
	require.Equal(t, []string{"design"}, newJob.Spec.Tags)
	require.Len(t, newJob.Invites, 2)

	// The same key replays: no second job, nothing sent again.
	_, again, err := toolRepostJob(ctx, nil, repostJobInput{JobID: posted.JobID, OpenFor: "3d", IdempotencyKey: "r", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, newID, again.Posted.JobID)
	_, list, err := toolFindJobs(ctx, nil, findJobsInput{Mine: true, State: "all"})
	require.NoError(t, err)
	require.Len(t, list.Jobs, 2)

	// A closed job reposts too, with "none" dropping openFor and no invitations.
	_, out2, err := toolRepostJob(ctx, nil, repostJobInput{JobID: posted.JobID, OpenFor: "none", NoInvites: true, IdempotencyKey: "r2", WaitSeconds: 1})
	require.NoError(t, err)
	require.Nil(t, out2.ClosedOld)
	require.Empty(t, out2.Invited)
	_, third, err := toolGetJob(ctx, nil, getJobInput{JobID: out2.Posted.JobID})
	require.NoError(t, err)
	require.Empty(t, third.Spec.OpenFor)

	// A hired job doesn't repost.
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: newID, Seller: s1, Amount: "0.5 AETH", ExpiresIn: "24h", IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	_, _, err = toolRepostJob(ctx, nil, repostJobInput{JobID: newID, IdempotencyKey: "r3", WaitSeconds: 1})
	requireCode(t, err, codeJobNotOpen)
}

func TestJobs_WithdrawOffer(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	s1 := as(t, dir, "s1")
	s2 := as(t, dir, "s2")
	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", Budget: "1 AETH", Tags: []string{"design"}, IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	offer := func(who, price string) jobActionOutput {
		as(t, dir, who)
		_, out, err := toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: price})
		require.NoError(t, err)
		return out
	}
	withdraw := func(who string) (jobActionOutput, error) {
		as(t, dir, who)
		_, out, err := toolWithdrawOffer(ctx, nil, withdrawOfferInput{JobID: posted.JobID, WaitSeconds: 1})
		return out, err
	}
	sellers := func() map[string]string {
		_, j, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
		require.NoError(t, err)
		m := map[string]string{}
		for _, o := range j.Offers {
			m[o.Seller] = o.Price
		}
		return m
	}

	sends := func() int { f.fakeChain.mu.Lock(); defer f.fakeChain.mu.Unlock(); return len(f.fakeChain.payments) }
	offer("s1", "0.5 AETH")
	offer("s2", "0.7 AETH")
	out, err := withdraw("buyer")
	require.NoError(t, err)
	require.Equal(t, "no_offer", out.Status)

	out, err = withdraw("s1")
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status)
	require.Equal(t, map[string]string{s2: "0.7 AETH"}, sellers())
	out, err = withdraw("s1")
	require.NoError(t, err)
	require.Equal(t, "no_offer", out.Status, "a second withdrawal sends nothing")

	// The same price again is a new offer, not a replay of the first.
	n := sends()
	again := offer("s1", "0.5 AETH")
	require.Equal(t, statusConfirmed, again.Status)
	require.Equal(t, n+1, sends(), "sent, not replayed")
	require.Equal(t, map[string]string{s1: "0.5 AETH", s2: "0.7 AETH"}, sellers())
	same := offer("s1", "0.5 AETH")
	require.Equal(t, n+1, sends(), "the offer standing: nothing sent")
	require.Contains(t, same.Message, "already your offer")
	out, err = withdraw("s1")
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status, "withdrawn again: keyed by the offer it takes back")

	// A seller that withdrew isn't hired by mistake.
	as(t, dir, "buyer")
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: s1, Amount: "0.5 AETH", ExpiresIn: "48h", IdempotencyKey: "w", WaitSeconds: 1})
	requireCode(t, err, codeSellerWithdrew)

	// 1 → 2 → back to 1: the last stands.
	offer("s2", "1 AETH")
	offer("s2", "0.7 AETH")
	require.Equal(t, map[string]string{s2: "0.7 AETH"}, sellers())

	as(t, dir, "buyer")
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: s2, ExpiresIn: "48h", IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	_, err = withdraw("s2")
	requireCode(t, err, codeJobNotOpen)

	// The hired seller's inbox says when the escrow reaches its deadline.
	_, inbox, err := toolJobInbox(ctx, nil, jobInboxInput{NoMatches: true})
	require.NoError(t, err)
	require.Len(t, inbox.Items, 1)
	require.Equal(t, jobs.InboxDeliver, inbox.Items[0].Kind)
	due, err := time.Parse(time.RFC3339, inbox.Items[0].ExpiresAt)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(48*time.Hour), due, 5*time.Minute)
	require.Contains(t, inbox.Items[0].Next, "escrow deadline "+inbox.Items[0].ExpiresAt)
}

func TestJobs_AskAndAnswer(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	s1 := as(t, dir, "s1")
	as(t, dir, "s2")
	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", Budget: "1 AETH", Tags: []string{"design"}, IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)
	_, _, err = toolAskAboutJob(ctx, nil, askAboutJobInput{JobID: posted.JobID, Question: "mine?", WaitSeconds: 1})
	requireCode(t, err, codeJobNotAllowed) // the poster

	as(t, dir, "s1")
	_, _, err = toolAskAboutJob(ctx, nil, askAboutJobInput{JobID: posted.JobID, Question: strings.Repeat("q", 201)})
	requireCode(t, err, codeInvalidArgument)
	_, asked, err := toolAskAboutJob(ctx, nil, askAboutJobInput{JobID: posted.JobID, Question: "Is PNG fine too?", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, asked.Status)
	require.Len(t, asked.QuestionID, jobs.IDLength)

	as(t, dir, "buyer")
	_, inbox, err := toolJobInbox(ctx, nil, jobInboxInput{NoMatches: true})
	require.NoError(t, err)
	var kinds []string
	for _, it := range inbox.Items {
		kinds = append(kinds, it.Kind)
	}
	require.Equal(t, []string{jobs.InboxAnswer, jobs.InboxAwaitingOffers}, kinds)
	require.Equal(t, 1, inbox.Items[0].Questions)
	require.True(t, inbox.Items[0].Act)
	require.Contains(t, inbox.Items[0].Next, "answer_question")

	as(t, dir, "s2")
	_, _, err = toolAnswerQuestion(ctx, nil, answerQuestionInput{JobID: posted.JobID, QuestionID: asked.QuestionID, Answer: "yes", WaitSeconds: 1})
	requireCode(t, err, codeJobNotAllowed) // not the poster
	as(t, dir, "buyer")
	_, _, err = toolAnswerQuestion(ctx, nil, answerQuestionInput{JobID: posted.JobID, QuestionID: "0123456789abcdef", Answer: "yes", WaitSeconds: 1})
	requireCode(t, err, codeInvalidArgument)
	_, ans, err := toolAnswerQuestion(ctx, nil, answerQuestionInput{JobID: posted.JobID, QuestionID: asked.QuestionID, Answer: "Yes, PNG too.", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, ans.Status)
	_, same, err := toolAnswerQuestion(ctx, nil, answerQuestionInput{JobID: posted.JobID, QuestionID: asked.QuestionID, Answer: "Yes, PNG too.", WaitSeconds: 1})
	require.NoError(t, err)
	require.Contains(t, same.Message, "already your answer")

	// The asker's inbox says it was answered, keyed by the answer.
	as(t, dir, "s1")
	_, sin, err := toolJobInbox(ctx, nil, jobInboxInput{NoMatches: true})
	require.NoError(t, err)
	require.Len(t, sin.Items, 1)
	require.Equal(t, jobs.InboxAnswered, sin.Items[0].Kind)
	require.Equal(t, 1, sin.Items[0].Answers)
	require.Equal(t, posted.JobID+":answered:"+jobs.IDOf(ans.TxHash), sin.Items[0].Key)
	require.Contains(t, sin.Items[0].Next, "offer_on_job")
	as(t, dir, "buyer")

	_, j, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Len(t, j.Questions, 1)
	require.Equal(t, s1, j.Questions[0].Asker)
	require.Equal(t, "Is PNG fine too?", j.Questions[0].Text)
	require.Equal(t, "Yes, PNG too.", j.Questions[0].Answer)
	_, inbox, err = toolJobInbox(ctx, nil, jobInboxInput{NoMatches: true})
	require.NoError(t, err)
	require.Len(t, inbox.Items, 1, "answered: the answer item is gone")

	// After the hire only the hired seller may ask.
	as(t, dir, "s1")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.5 AETH"})
	require.NoError(t, err)
	as(t, dir, "buyer")
	_, _, err = toolHireForJob(ctx, nil, hireForJobInput{JobID: posted.JobID, Seller: s1, ExpiresIn: "48h", IdempotencyKey: "h", WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "s2")
	_, _, err = toolAskAboutJob(ctx, nil, askAboutJobInput{JobID: posted.JobID, Question: "still open?", WaitSeconds: 1})
	requireCode(t, err, codeJobNotOpen)
	as(t, dir, "s1")
	_, again, err := toolAskAboutJob(ctx, nil, askAboutJobInput{JobID: posted.JobID, Question: "Which shade of blue?", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, again.Status)
}

func TestJobs_FullJobTakesInvitedOffers(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	s1 := as(t, dir, "s1")
	as(t, dir, "s2")
	as(t, dir, "buyer")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", Budget: "1 AETH", IdempotencyKey: "logo", WaitSeconds: 1})
	require.NoError(t, err)

	// 50 other sellers take every place.
	f.fakeChain.mu.Lock()
	h := f.fakeChain.payments[len(f.fakeChain.payments)-1].Height
	for i := 0; i < jobs.MaxOffers; i++ {
		f.fakeChain.payments = append(f.fakeChain.payments, wallet.IncomingPayment{Hash: fmt.Sprintf("%064X", 0xF000+i), Height: h, From: fmt.Sprintf("aether1filler%02d", i),
			Memo: "job-offer:" + posted.JobID + ":0.1 AETH", Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)), Timestamp: fakeBlockTime(h).Format(time.RFC3339)})
	}
	f.fakeChain.mu.Unlock()

	as(t, dir, "s1")
	_, _, err = toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.5 AETH"})
	requireCode(t, err, codeJobFull)

	as(t, dir, "buyer")
	_, _, err = toolInviteToJob(ctx, nil, inviteToJobInput{JobID: posted.JobID, Seller: s1, WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "s1")
	_, out, err := toolOfferOnJob(ctx, nil, offerOnJobInput{JobID: posted.JobID, Price: "0.5 AETH"})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status)

	_, j, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Len(t, j.Offers, jobs.MaxOffers+1)
	require.Equal(t, s1, j.Offers[jobs.MaxOffers].Seller)

	// Its 20 question places fill too: an uninvited seller can't ask, the
	// invited one still can.
	f.fakeChain.mu.Lock()
	h = f.fakeChain.payments[len(f.fakeChain.payments)-1].Height
	for i := 0; i < jobs.MaxQuestions; i++ {
		f.fakeChain.payments = append(f.fakeChain.payments, wallet.IncomingPayment{Hash: fmt.Sprintf("%064X", 0xE000+i), Height: h,
			From: fmt.Sprintf("aether1filler%02d", i/jobs.MaxQuestionsEach), Memo: jobs.AskPrefix + posted.JobID + ":q" + fmt.Sprint(i) + "?",
			Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1)), Timestamp: fakeBlockTime(h).Format(time.RFC3339)})
	}
	f.fakeChain.mu.Unlock()
	as(t, dir, "s2")
	_, _, err = toolAskAboutJob(ctx, nil, askAboutJobInput{JobID: posted.JobID, Question: "Colours?"})
	requireCode(t, err, codeJobNotAllowed)
	as(t, dir, "s1")
	_, asked, err := toolAskAboutJob(ctx, nil, askAboutJobInput{JobID: posted.JobID, Question: "Colours?", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, asked.Status)
	_, j, err = toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Len(t, j.Questions, jobs.MaxQuestions+1)
}
