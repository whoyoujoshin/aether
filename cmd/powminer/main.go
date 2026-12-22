// cmd/powminer/main.go
//
// Brute-force PoW miner that queries REAL chain state before mining, since
// Phase 3's ancestor validation (see aether-randomness-beacon-design.md and
// the SubmitPoW hardening pass) rejects any submission whose Height/PrevHash
// don't match a real, recent block the chain actually produced.
//
// By default, prints a ready-to-run `aetherd tx pow submit` CLI command
// (the original behavior). With --auto-submit, signs and broadcasts the
// submission directly via the wallet library instead -- no CLI subprocess,
// and no risk of a gas limit too low for the find (--gas, 1,000,000 by
// default). With --loop (requires --auto-submit), mines and
// submits continuously, waiting for each submission to be confirmed before
// starting the next, until interrupted (Ctrl+C). With --duty below 1,
// it rests after each round in proportion to the time it spent hashing,
// so it mines at about that fraction of its full rate: a validator whose
// miner does more than a third of the work can bring its power, and so
// its power to halt the chain by going offline, below a third.
//
// Usage:
//
//	go run ./cmd/powminer --miner aether1... --rpc http://host:26657 --grpc host:9090
//	go run ./cmd/powminer --miner aether1... --from miner --auto-submit --loop \
//	  --rpc https://rpc.aethchain.org --grpc grpc.aethchain.org:443
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"flag"

	cometrpchttp "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"golang.org/x/crypto/scrypt"
	"google.golang.org/grpc"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/miner"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/pow"
)

func init() {
	app.SetAddressPrefixes()
}

// header mirrors pow.MiningHeader's field layout exactly, matching
// x/pow/keeper.go's headerToBytes byte-for-byte.
type header struct {
	Height       uint64
	Timestamp    int64
	PrevHash     []byte
	MerkleRoot   []byte
	Nonce        uint64
	Difficulty   uint64
	MinerAddress sdk.AccAddress
}

func headerToBytes(h header) []byte {
	buf := make([]byte, 0, 64)
	var tmp [8]byte
	putU64 := func(v uint64) {
		for i := 0; i < 8; i++ {
			tmp[i] = byte(v >> (8 * i))
		}
		buf = append(buf, tmp[:]...)
	}
	putU64(h.Height)
	putU64(uint64(h.Timestamp))
	buf = append(buf, h.PrevHash...)
	buf = append(buf, h.MerkleRoot...)
	putU64(h.Nonce)
	putU64(h.Difficulty)
	buf = append(buf, h.MinerAddress.Bytes()...)
	return buf
}

const (
	scryptN = 1024
	scryptR = 1
	scryptP = 1
)

func verify(h header) bool {
	if h.Difficulty == 0 {
		return false
	}
	data := headerToBytes(h)

	// Matches x/pow's keeper: scrypt(header, header, N, r, p, 32),
	// Litecoin's real parameters, not a lighter devnet-only variant.
	hash, err := scrypt.Key(data, data, scryptN, scryptR, scryptP, 32)
	if err != nil {
		return false
	}

	maxTarget := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	difficulty := new(big.Int).SetUint64(h.Difficulty)
	target := new(big.Int).Div(maxTarget, difficulty)

	return new(big.Int).SetBytes(hash).Cmp(target) < 0
}

// tip is the chain state a header is mined against.
type tip struct {
	height     int64
	hash       []byte
	difficulty uint64
	recency    int64 // RecencyWindowK: how far behind the tip a header may be
}

func readTip(rpcClient *cometrpchttp.HTTP, queryClient pow.QueryClient) (tip, error) {
	status, err := rpcClient.Status(context.Background())
	if err != nil {
		return tip{}, fmt.Errorf("querying chain status: %w", err)
	}
	height := status.SyncInfo.LatestBlockHeight
	block, err := rpcClient.Block(context.Background(), &height)
	if err != nil {
		return tip{}, fmt.Errorf("querying block at height %d: %w", height, err)
	}
	diffResp, err := queryClient.Difficulty(context.Background(), &pow.QueryDifficultyRequest{})
	if err != nil {
		return tip{}, fmt.Errorf("querying current difficulty: %w", err)
	}
	var difficulty uint64
	fmt.Sscanf(diffResp.Difficulty, "%d", &difficulty)
	recency := int64(60)
	if params, err := queryClient.Params(context.Background(), &pow.QueryParamsRequest{}); err == nil && params.RecencyWindowK > 0 {
		recency = params.RecencyWindowK
	}
	return tip{height: height, hash: block.BlockID.Hash.Bytes(), difficulty: difficulty, recency: recency}, nil
}

// refreshEvery is how many nonces mineOne tries between looks at the chain
// tip: about 20 seconds at the ~4,800 hashes/s x/pow is calibrated on.
const refreshEvery = 100_000

// mineOne mines a valid nonce against real chain state and returns the
// header and the height it was mined at.
//
// The chain refuses a header more than RecencyWindowK blocks behind its
// tip (about 7 minutes at 60 blocks), so mineOne checks the tip every
// refreshEvery nonces and starts a fresh header once the current one is
// half that window old, or when difficulty has dropped below the
// header's. Mining is memoryless, so a fresh header loses nothing; at a
// high difficulty, mining one header for the whole round would mostly
// produce shares the chain refuses as stale.
func mineOne(rpcAddr, grpcAddr, minerStr string, minerAddr sdk.AccAddress, maxAttempts uint64, threads int) (header, int64, error) {
	rpcClient, err := cometrpchttp.New(rpcAddr, "/websocket")
	if err != nil {
		return header{}, 0, fmt.Errorf("creating RPC client: %w", err)
	}
	// TLS for a ":443" endpoint (a public node behind Caddy), plaintext
	// otherwise, as every other client (wallet.GRPCCredentials).
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(wallet.GRPCCredentials(grpcAddr)))
	if err != nil {
		return header{}, 0, fmt.Errorf("connecting to gRPC: %w", err)
	}
	defer conn.Close()
	queryClient := pow.NewQueryClient(conn)

	t, err := readTip(rpcClient, queryClient)
	if err != nil {
		return header{}, 0, err
	}
	newHeader := func(t tip) header {
		return header{
			Height:       uint64(t.height),
			Timestamp:    time.Now().Unix(),
			PrevHash:     t.hash,
			MerkleRoot:   []byte("merkleplaceholder000000000000000000000000000000"[:32]),
			Difficulty:   t.difficulty,
			MinerAddress: minerAddr,
		}
	}
	h := newHeader(t)
	fmt.Printf("Real chain state: height=%d difficulty=%d (expected ~%d hashes on average)\n\n", t.height, t.difficulty, t.difficulty)
	start := time.Now()

	if threads < 1 {
		threads = 1
	}
	// Each batch is refreshEvery nonces shared by the threads (thread i
	// takes base+i, base+i+threads, ...), then a look at the tip.
	per := uint64(refreshEvery) / uint64(threads)
	if per == 0 {
		per = 1
	}
	var hashes atomic.Uint64
	base := uint64(0)
	for attempts := uint64(0); attempts < maxAttempts; {
		tries := per
		if left := (maxAttempts - attempts + uint64(threads) - 1) / uint64(threads); left < tries {
			tries = left
		}
		found, ok := searchBatch(h, base, tries, threads, &hashes)
		attempts += tries * uint64(threads)
		base += tries * uint64(threads)
		if ok {
			h.Nonce = found
			if !verify(h) { // the shared search and this header's bytes must agree
				return header{}, 0, fmt.Errorf("nonce %d found by the search doesn't verify against height %d", found, h.Height)
			}
			fmt.Printf("\nFound valid nonce: %d for height %d (%d attempts this round on %d threads, %s)\n\n", h.Nonce, h.Height, attempts, threads, time.Since(start).Round(time.Millisecond))
			return h, int64(h.Height), nil
		}
		next, err := readTip(rpcClient, queryClient)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  ...%d attempts; can't read the chain (%v), still mining height %d\n", attempts, err, h.Height)
			continue
		}
		rate := float64(hashes.Load()) / time.Since(start).Seconds()
		switch {
		case next.height-int64(h.Height) >= next.recency/2:
			fmt.Printf("  ...%d attempts (%.0f H/s); height %d is %d blocks old, fresh header at %d (difficulty %d)\n", attempts, rate, h.Height, next.height-int64(h.Height), next.height, next.difficulty)
			h = newHeader(next)
			base = 0
		case next.difficulty < h.Difficulty:
			fmt.Printf("  ...%d attempts (%.0f H/s); difficulty fell to %d, fresh header at %d\n", attempts, rate, next.difficulty, next.height)
			h = newHeader(next)
			base = 0
		default:
			fmt.Printf("  ...%d attempts (%.0f H/s, %s elapsed)\n", attempts, rate, time.Since(start).Round(time.Millisecond))
		}
	}
	return header{}, 0, fmt.Errorf("%w within %d attempts", errNoNonce, maxAttempts)
}

var errNoNonce = errors.New("no valid nonce found")

// searchBatch has threads goroutines try h's nonces from base, thread i
// taking base+i, base+i+threads, ..., tries each, and returns the first
// nonce found (the others stop).
func searchBatch(h header, base, tries uint64, threads int, hashes *atomic.Uint64) (uint64, bool) {
	mh := miner.Header{
		Height: h.Height, Timestamp: h.Timestamp, PrevHash: h.PrevHash, MerkleRoot: h.MerkleRoot,
		Nonce: h.Nonce, Difficulty: h.Difficulty, Miner: h.MinerAddress.Bytes(),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make(chan uint64, threads)
	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func(start uint64) {
			defer wg.Done()
			if f, ok := miner.Search(ctx, mh, start, uint64(threads), tries, hashes); ok {
				results <- f.Nonce
				cancel()
			}
		}(base + uint64(i))
	}
	wg.Wait()
	close(results)
	for n := range results {
		return n, true
	}
	return 0, false
}

// submitGas is the gas limit of a submission (--gas). A find pays a
// share of its reward to every active validator, so its gas grows with
// the validator set: at six validators it passed 400,000 (aether-1 from
// about block 207,000, refused "out of gas"). 1,000,000 is the most a
// lone native submission may ask for and still need no fee
// (app/mining_fee.go's miningSubmissionMaxGas).
var submitGas uint64 = 1_000_000

// feesFlag renders fees for aetherd's --fees, which needs a value even
// when they're zero (sdk.Coins drops zero amounts).
func feesFlag(fees sdk.Coins) string {
	if fees.IsZero() {
		return "0uaeth"
	}
	return fees.String()
}

// submitAndConfirm builds, signs, and broadcasts a real MsgSubmitPoW via
// the wallet library, then polls until it's genuinely included in a
// block (not just accepted at broadcast) -- the same discipline this
// project has used throughout for every real transaction.
func submitAndConfirm(wal *wallet.Wallet, client *wallet.Client, fromKey, minerStr, chainID string, fees sdk.Coins, h header) error {
	msg := &pow.MsgSubmitPoW{
		Miner: minerStr,
		Submission: &pow.MsgSubmitPoW_Native{
			Native: &pow.NativeSubmission{
				Height:     h.Height,
				Timestamp:  h.Timestamp,
				PrevHash:   h.PrevHash,
				MerkleRoot: h.MerkleRoot,
				Nonce:      h.Nonce,
				Difficulty: h.Difficulty,
			},
		},
	}

	accountNumber, sequence, err := client.GetAccountInfo(minerStr)
	if err != nil {
		return fmt.Errorf("fetching account info: %w", err)
	}

	signed, err := wal.BuildAndSignMsgTx(fromKey, msg, wallet.TxParams{
		ChainID:       chainID,
		AccountNumber: accountNumber,
		Sequence:      sequence,
		GasLimit:      submitGas,
		Fees:          fees,
	})
	if err != nil {
		return fmt.Errorf("building/signing tx: %w", err)
	}

	result, err := client.BroadcastTx(signed)
	if err != nil {
		return fmt.Errorf("broadcasting: %w", err)
	}
	if result.Code != 0 {
		return fmt.Errorf("rejected at broadcast: code %d: %s", result.Code, result.RawLog)
	}

	fmt.Printf("Broadcast accepted, tx %s -- waiting for real inclusion...\n", result.TxHash)

	// Poll for genuine on-chain confirmation, matching this project's
	// standing rule: a successful broadcast is not the same as a
	// successful, executed transaction. The find is looked up by its
	// hash, never by searching the miner's history: a validator's miner
	// address matches nearly every find on the chain, so a history search
	// on the validator's own node was the heaviest thing powminer did.
	return waitForInclusion(client, result.TxHash, confirmTries, confirmEvery)
}

// The wait for a find's inclusion: 15 lookups 5 s apart, as before.
const (
	confirmTries = 15
	confirmEvery = 5 * time.Second
)

// txLookup is the one call waitForInclusion makes; *wallet.Client has it.
type txLookup interface {
	GetTransactionByHash(hash string) (*wallet.TransactionDetail, error)
}

// waitForInclusion looks the transaction up by hash until the node has it
// (one GetTx each time, which the node answers from its index by key) and
// reports how it ended. Not found yet, or any other error, means try again.
func waitForInclusion(c txLookup, hash string, tries int, every time.Duration) error {
	for i := 0; i < tries; i++ {
		time.Sleep(every)
		d, err := c.GetTransactionByHash(hash)
		if err != nil {
			continue
		}
		if d.Code != 0 {
			return fmt.Errorf("included but failed on-chain: code %d", d.Code)
		}
		fmt.Printf("Confirmed at height %d: real reward minted and distributed.\n\n", d.Height)
		return nil
	}
	return fmt.Errorf("submitted but not confirmed within the wait window -- check manually")
}

func main() {
	minerStr := flag.String("miner", "", "bech32 miner address (required)")
	rpcAddr := flag.String("rpc", "http://127.0.0.1:26657", "CometBFT RPC address, for querying real chain height/hash")
	grpcAddr := flag.String("grpc", "localhost:9090", "gRPC address, for querying real current difficulty via x/pow's query service")
	chainID := flag.String("chain-id", "aether-1", "chain ID, printed in the submit command")
	maxAttempts := flag.Uint64("max-attempts", 10_000_000, "give up after this many nonce attempts")
	autoSubmit := flag.Bool("auto-submit", false, "sign and broadcast the submission directly via the wallet library, instead of just printing a CLI command")
	fromKey := flag.String("from", "", "keyring name of the miner account (required with --auto-submit)")
	keyringBackend := flag.String("keyring-backend", "test", "keyring backend the miner account is stored in")
	loop := flag.Bool("loop", false, "keep mining and submitting continuously (requires --auto-submit); runs until interrupted")
	threads := flag.Int("threads", 1, "CPU threads to hash on. On a machine that also runs a validator, leave cores for it (on a 4-vCPU validator, at most 2) and run the miner at low priority (nice, or systemd Nice=19)")
	duty := flag.Float64("duty", 1, "with --loop: the fraction of the time to spend hashing, above 0 and at most 1. After each round it rests for the hashing time x (1-duty)/duty, so it mines at about duty of its full rate. Seat work, and so voting power, follows its share of all the work: 0.6 takes a miner doing 42% of the work to about 30%")
	gas := flag.Uint64("gas", submitGas, "gas limit per submission. A find pays a share of its reward to every active validator, so its gas grows with the set; at most 1000000 to stay fee-free (a node refuses a fee-free submission asking for more)")
	feesStr := flag.String("fees", "0uaeth", "fee per submission; leave it at 0uaeth: a lone native submission needs no fee in any node's mempool (app/mining_fee.go), and any fee is taken from the miner's balance, which a new miner doesn't have")
	flag.Parse()

	if *gas == 0 {
		fmt.Fprintln(os.Stderr, "error: --gas must be positive")
		os.Exit(1)
	}
	submitGas = *gas

	fees, err := sdk.ParseCoinsNormalized(*feesStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: invalid --fees %q: %v\n", *feesStr, err)
		os.Exit(1)
	}

	if *minerStr == "" {
		fmt.Fprintln(os.Stderr, "error: --miner is required")
		os.Exit(1)
	}
	if !(*duty > 0 && *duty <= 1) {
		fmt.Fprintf(os.Stderr, "error: --duty must be above 0 and at most 1, got %v\n", *duty)
		os.Exit(1)
	}
	if *loop && !*autoSubmit {
		fmt.Fprintln(os.Stderr, "error: --loop requires --auto-submit")
		os.Exit(1)
	}
	if *autoSubmit && *fromKey == "" {
		fmt.Fprintln(os.Stderr, "error: --from is required with --auto-submit")
		os.Exit(1)
	}

	minerAddr, err := sdk.AccAddressFromBech32(*minerStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: invalid --miner address: %v\n", err)
		os.Exit(1)
	}

	var wal *wallet.Wallet
	var client *wallet.Client
	if *autoSubmit {
		registry := codectypes.NewInterfaceRegistry()
		mldsa.RegisterInterfaces(registry)
		cdc := codec.NewProtoCodec(registry)
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error determining home directory: %v\n", err)
			os.Exit(1)
		}
		wal, err = wallet.NewWallet("aetherd", *keyringBackend, home+"/.aether", cdc)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error opening wallet: %v\n", err)
			os.Exit(1)
		}
		client, err = wallet.NewClient(*grpcAddr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error connecting to gRPC: %v\n", err)
			os.Exit(1)
		}
		defer client.Close()
	}

	round := 1
	for {
		if *loop {
			fmt.Printf("=== Round %d ===\n", round)
		}

		started := time.Now()
		h, _, err := mineOne(*rpcAddr, *grpcAddr, *minerStr, minerAddr, *maxAttempts, *threads)
		hashing := time.Since(started)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			if !*loop {
				os.Exit(1)
			}
			// A miner that stops costs its validator the seat at the next
			// epoch boundary, so in --loop nothing here is fatal: an
			// unreachable node or an unlucky round just starts another.
			if !errors.Is(err, errNoNonce) {
				time.Sleep(10 * time.Second)
			} else {
				rest(hashing, *duty)
			}
			round++
			continue
		}

		if !*autoSubmit {
			fmt.Println("Submit with (note: this submission must be broadcast within the chain's")
			fmt.Println("RecencyWindowK blocks of the height below, or it will be rejected as stale):")
			fmt.Printf(
				"aetherd tx pow submit %d %d %s %s %d %d --from %s --chain-id %s --keyring-backend test --fees %s --gas %d -y\n",
				h.Height, h.Timestamp, hex.EncodeToString(h.PrevHash), hex.EncodeToString(h.MerkleRoot), h.Nonce, h.Difficulty, *minerStr, *chainID,
				feesFlag(fees), submitGas,
			)
			break
		}

		if err := submitAndConfirm(wal, client, *fromKey, *minerStr, *chainID, fees, h); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			if !*loop {
				os.Exit(1)
			}
			fmt.Println("Retrying next round...")
		}

		if !*loop {
			break
		}
		// After the submission, not before: a share held back goes stale.
		rest(hashing, *duty)
		round++
	}
}

// restFor is how long to rest after hashing for hashing at duty, so the
// miner hashes for duty of the time: hashing x (1-duty)/duty.
func restFor(hashing time.Duration, duty float64) time.Duration {
	if duty >= 1 || duty <= 0 || hashing <= 0 {
		return 0
	}
	return time.Duration(float64(hashing) * (1 - duty) / duty)
}

func rest(hashing time.Duration, duty float64) {
	d := restFor(hashing, duty)
	if d >= time.Second {
		fmt.Printf("Resting %s (--duty %g after %s hashing)\n\n", d.Round(time.Second), duty, hashing.Round(time.Second))
	}
	time.Sleep(d)
}
