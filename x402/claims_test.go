package x402

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// ledger is one chain that several nodes (Chains) front: what a node
// accepts goes into a shared mempool, and mine includes it in sequence
// order, so two facilitators broadcasting through two nodes race as they
// would on Aether.
type ledger struct {
	mu       sync.Mutex
	number   uint64
	seq      uint64
	height   int64
	pool     map[string][]byte
	included map[string]bool
}

func newLedger(number, seq uint64) *ledger {
	return &ledger{number: number, seq: seq, height: 100, pool: map[string][]byte{}, included: map[string]bool{}}
}

func (l *ledger) mine() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for hash, b := range l.pool {
		_, seq, _, err := txFacts(b)
		if err == nil && seq == l.seq {
			l.included[hash] = true
			delete(l.pool, hash)
			l.seq++
			l.height++
		}
	}
}

// useSequence spends the payer's next sequence on some other transaction.
func (l *ledger) useSequence() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	l.height++
}

// miner includes what's in the mempool every few milliseconds until the
// test ends.
func (l *ledger) miner(t *testing.T) {
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				l.mine()
			}
		}
	}()
}

// node is one RPC node in front of the ledger.
type node struct {
	l         *ledger
	mu        sync.Mutex
	broadcast int
}

func (n *node) Account(context.Context, string) (uint64, uint64, error) {
	n.l.mu.Lock()
	defer n.l.mu.Unlock()
	return n.l.number, n.l.seq, nil
}
func (n *node) LatestHeight(context.Context) (int64, error) {
	n.l.mu.Lock()
	defer n.l.mu.Unlock()
	return n.l.height, nil
}
func (n *node) Simulate(context.Context, []byte) (uint64, error) { return 100000, nil }
func (n *node) Broadcast(_ context.Context, b []byte) (string, uint32, string, error) {
	n.mu.Lock()
	n.broadcast++
	n.mu.Unlock()
	hash := TxHash(b)
	n.l.mu.Lock()
	defer n.l.mu.Unlock()
	if n.l.included[hash] {
		return hash, 19, "tx already exists in cache", nil
	}
	if _, ok := n.l.pool[hash]; ok {
		return hash, 19, "tx already in mempool", nil
	}
	if _, seq, _, err := txFacts(b); err != nil || seq < n.l.seq {
		return hash, 32, "account sequence mismatch: incorrect account sequence", nil
	}
	n.l.pool[hash] = b
	return hash, 0, "", nil
}
func (n *node) TxResult(_ context.Context, hash string) (bool, uint32, string, error) {
	n.l.mu.Lock()
	defer n.l.mu.Unlock()
	return n.l.included[hash], 0, "", nil
}

// instance is a settling facilitator on its own node, with its own handle
// on the shared claim directory (as a separate process would have).
func instance(t *testing.T, l *ledger, dir string) (*Facilitator, *node) {
	t.Helper()
	claims, err := OpenFileClaims(dir)
	require.NoError(t, err)
	n := &node{l: l}
	f := NewFacilitator(testChain, n)
	f.Claims = claims
	f.PollInterval = 2 * time.Millisecond
	f.SettleTimeout = 5 * time.Second
	f.RebroadcastEvery = 20 * time.Millisecond
	return f, n
}

type conformanceSetup struct {
	l    *ledger
	dir  string
	req  PaymentRequirements
	tx   []byte
	pay  PaymentPayload
	hash string
}

func setup(t *testing.T) conformanceSetup {
	s := newSigner(t)
	l := newLedger(7, 3)
	req := requirement()
	tx := s.sign(t, []sdk.Msg{send(s.addr, payTo, sdk.NewCoins(sdk.NewInt64Coin("uaeth", 500)))}, 7, 3, 0)
	return conformanceSetup{l: l, dir: t.TempDir(), req: req, tx: tx, pay: payloadFor(req, tx), hash: TxHash(tx)}
}

// Conformance 1: the same payment settled concurrently on two instances
// under two settlement ids: exactly one succeeds, the other is refused and
// names no transaction, before and after inclusion.
func TestConformance_ConcurrentCallers(t *testing.T) {
	c := setup(t)
	c.l.miner(t)
	a, _ := instance(t, c.l, c.dir)
	b, _ := instance(t, c.l, c.dir)

	var wg sync.WaitGroup
	results := make([]SettleResponse, 2)
	for i, f := range []*Facilitator{a, b} {
		wg.Add(1)
		go func(i int, f *Facilitator) {
			defer wg.Done()
			results[i] = f.Settle(context.Background(), c.pay, WithSettlementID(c.req, fmt.Sprintf("caller-%d", i)))
		}(i, f)
	}
	wg.Wait()

	wins := 0
	for i, r := range results {
		if r.Success {
			wins++
			require.Equal(t, c.hash, r.Transaction)
			// After inclusion, the loser's id is still refused, naming nothing.
			loser := 1 - i
			again := []*Facilitator{a, b}[loser].Settle(context.Background(), c.pay, WithSettlementID(c.req, fmt.Sprintf("caller-%d", loser)))
			require.Equal(t, ReasonSettlementClaimed, again.ErrorReason)
			require.Empty(t, again.Transaction)
		} else {
			require.Equal(t, ReasonSettlementClaimed, r.ErrorReason)
			require.Empty(t, r.Transaction, "a refused settlement names no transaction")
		}
	}
	require.Equal(t, 1, wins, "exactly one settlement of one payment succeeds")
}

// Conformance 2: the same settlement id on both instances at once: both
// return the claim's outcome, and only it.
func TestConformance_OneCallerTwoInstances(t *testing.T) {
	c := setup(t)
	c.l.miner(t)
	a, _ := instance(t, c.l, c.dir)
	b, _ := instance(t, c.l, c.dir)

	var wg sync.WaitGroup
	results := make([]SettleResponse, 2)
	for i, f := range []*Facilitator{a, b} {
		wg.Add(1)
		go func(i int, f *Facilitator) {
			defer wg.Done()
			results[i] = f.Settle(context.Background(), c.pay, WithSettlementID(c.req, "the-request"))
		}(i, f)
	}
	wg.Wait()
	for _, r := range results {
		require.True(t, r.Success, r.ErrorReason)
		require.Equal(t, c.hash, r.Transaction)
	}
}

// pendingClaim is what an instance that stopped right after claiming
// leaves behind.
func pendingClaim(t *testing.T, c conformanceSetup, id string) {
	t.Helper()
	claims, err := OpenFileClaims(c.dir)
	require.NoError(t, err)
	intent, err := Intent(WithSettlementID(c.req, id))
	require.NoError(t, err)
	_, created, err := claims.Create(context.Background(), Claim{
		Network: Network(testChain), TxHash: c.hash, SettlementID: id, Intent: intent, State: ClaimPending,
	})
	require.NoError(t, err)
	require.True(t, created)
}

// Conformance 3: an instance stops after claiming, before the broadcast.
// A retry with the original id (on another instance) returns the chain's
// outcome; any other id is refused throughout.
func TestConformance_CrashBeforeBroadcast(t *testing.T) {
	c := setup(t)
	c.l.miner(t)
	pendingClaim(t, c, "original")
	b, _ := instance(t, c.l, c.dir)

	refused := b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "intruder"))
	require.Equal(t, ReasonSettlementClaimed, refused.ErrorReason)
	require.Empty(t, refused.Transaction)

	got := b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "original"))
	require.True(t, got.Success, got.ErrorReason)
	require.Equal(t, c.hash, got.Transaction)

	require.Equal(t, ReasonSettlementClaimed, b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "intruder")).ErrorReason)
}

// Conformance 3, after inclusion: the instance broadcast, the transaction
// landed, and the instance stopped before recording it. The retry finds
// it in a block.
func TestConformance_CrashAfterInclusion(t *testing.T) {
	c := setup(t)
	pendingClaim(t, c, "original")
	n := &node{l: c.l}
	_, code, _, _ := n.Broadcast(context.Background(), c.tx)
	require.Zero(t, code)
	c.l.mine()

	b, bn := instance(t, c.l, c.dir)
	require.Equal(t, ReasonSettlementClaimed, b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "intruder")).ErrorReason)
	got := b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "original"))
	require.True(t, got.Success, got.ErrorReason)
	require.Zero(t, bn.broadcast, "already in a block: nothing to broadcast")
}

// The chain's outcome is failure when the claim's transaction can no
// longer be included: the payer's sequence moved past it while the claim
// waited. The retry reports it, and the claim stays failed.
func TestConformance_CrashThenSequenceUsed(t *testing.T) {
	c := setup(t)
	pendingClaim(t, c, "original")
	c.l.useSequence()

	b, _ := instance(t, c.l, c.dir)
	got := b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "original"))
	require.False(t, got.Success)
	require.Equal(t, ReasonSequence, got.ErrorReason)
	again := b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "original"))
	require.Equal(t, ReasonSequence, again.ErrorReason, "the outcome is final")
	require.Equal(t, ReasonSettlementClaimed, b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "intruder")).ErrorReason)
}

// Conformance 4: a settled claim is still settled after every instance
// restarts, and the payment can't be settled again.
func TestConformance_Durability(t *testing.T) {
	c := setup(t)
	c.l.miner(t)
	a, _ := instance(t, c.l, c.dir)
	require.True(t, a.Settle(context.Background(), c.pay, WithSettlementID(c.req, "first")).Success)

	// Every instance restarts: fresh processes, the same directory.
	b, bn := instance(t, c.l, c.dir)
	got := b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "first"))
	require.True(t, got.Success, got.ErrorReason)
	require.Zero(t, bn.broadcast)
	require.Equal(t, ReasonSettlementClaimed, b.Settle(context.Background(), c.pay, WithSettlementID(c.req, "second")).ErrorReason)

	claims, err := OpenFileClaims(c.dir)
	require.NoError(t, err)
	cl, ok, err := claims.Get(context.Background(), Network(testChain), c.hash)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, ClaimSettled, cl.State)
	require.Equal(t, "first", cl.SettlementID)
}

// A different requirement under the same settlement id is a different
// settlement (the intent differs): refused.
func TestClaimIsBoundToTheIntent(t *testing.T) {
	c := setup(t)
	c.l.miner(t)
	a, _ := instance(t, c.l, c.dir)
	require.True(t, a.Settle(context.Background(), c.pay, WithSettlementID(c.req, "id")).Success)
	other := c.req
	other.MaxTimeoutSeconds = 30
	got := a.Settle(context.Background(), payloadFor(other, c.tx), WithSettlementID(other, "id"))
	require.Equal(t, ReasonSettlementClaimed, got.ErrorReason)
}

// Several real processes race to create the same claim: exactly one wins.
// (The test binary re-runs itself as each process.)
func TestFileClaims_AtomicAcrossProcesses(t *testing.T) {
	if os.Getenv("X402_CLAIM_HELPER_DIR") != "" {
		t.Skip("helper")
	}
	dir := t.TempDir()
	hash := strings.Repeat("AB", 32)
	const n = 8
	outs := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestFileClaimsHelper$")
			cmd.Env = append(os.Environ(), "X402_CLAIM_HELPER_DIR="+dir, "X402_CLAIM_HELPER_HASH="+hash, fmt.Sprintf("X402_CLAIM_HELPER_ID=p%d", i))
			out, _ := cmd.CombinedOutput()
			outs[i] = string(out)
		}(i)
	}
	wg.Wait()
	created := 0
	for _, o := range outs {
		if strings.Contains(o, "CREATED") {
			created++
		} else {
			require.Contains(t, o, "EXISTS", o)
		}
	}
	require.Equal(t, 1, created)
}

func TestFileClaimsHelper(t *testing.T) {
	dir := os.Getenv("X402_CLAIM_HELPER_DIR")
	if dir == "" {
		t.Skip("run by TestFileClaims_AtomicAcrossProcesses")
	}
	claims, err := OpenFileClaims(dir)
	require.NoError(t, err)
	_, created, err := claims.Create(context.Background(), Claim{
		Network: "cosmos:aether-1", TxHash: os.Getenv("X402_CLAIM_HELPER_HASH"),
		SettlementID: os.Getenv("X402_CLAIM_HELPER_ID"), Intent: "i", State: ClaimPending,
	})
	require.NoError(t, err)
	if created {
		fmt.Println("CREATED")
	} else {
		fmt.Println("EXISTS")
	}
}

func TestFileClaims_FinalStateIsFinal(t *testing.T) {
	claims, err := OpenFileClaims(t.TempDir())
	require.NoError(t, err)
	ctx := context.Background()
	hash := strings.Repeat("0F", 32)
	_, ok, err := claims.Create(ctx, Claim{Network: "cosmos:aether-1", TxHash: hash, SettlementID: "s", State: ClaimPending})
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, claims.SetState(ctx, "cosmos:aether-1", hash, ClaimSettled, ""))
	require.NoError(t, claims.SetState(ctx, "cosmos:aether-1", hash, ClaimFailed, "late"))
	c, _, err := claims.Get(ctx, "cosmos:aether-1", hash)
	require.NoError(t, err)
	require.Equal(t, ClaimSettled, c.State)

	_, _, err = claims.Create(ctx, Claim{Network: "cosmos:aether-1", TxHash: "../../etc/passwd"})
	require.Error(t, err, "a claim key is a transaction hash, never a path")
}

// RFC 8785's own examples, and the ordering and escaping rules.
func TestCanonicalize(t *testing.T) {
	for in, want := range map[string]string{
		`{"b":2,"a":1}`:                           `{"a":1,"b":2}`,
		`{ "x" : [ 1 , true , null ] }`:           `{"x":[1,true,null]}`,
		`[1e30, 4.50, 0.000001, 1e-7, -0]`:        `[1e+30,4.5,0.000001,1e-7,0]`,
		`{"a":"<&>","b":"é\n\u001f"}`:             `{"a":"<&>","b":"é\n\u001f"}`,
		`{"€":1,"\r":2,"1":3,"Z":4}`:              `{"\r":2,"1":3,"Z":4,"€":1}`,
		`{"amount":"500","maxTimeoutSeconds":60}`: `{"amount":"500","maxTimeoutSeconds":60}`,
	} {
		got, err := Canonicalize([]byte(in))
		require.NoError(t, err, in)
		require.Equal(t, want, string(got), in)
	}
}
