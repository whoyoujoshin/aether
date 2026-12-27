package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/osmo"
	"github.com/whoyoujoshin/aether/wallet"
)

// USDC → AETH (docs/AETHER-PAY.md "Buy AETH with USDC"): the wallet keeps
// an Osmosis account beside its Aether accounts, in its own encrypted
// keyring (<keyring-dir>/osmosis) under the same password. USDC sent to
// it buys AETH in the AETH/USDC pool on Osmosis, and the AETH comes home
// to an Aether account over the transfer channel. Aether itself holds no
// USDC: its inflow cap lists none.

// osmoCfg is mainnet's Osmosis, pool and channel unless the flags say
// otherwise (a devnet).
var osmoCfg = osmo.Mainnet()

func registerOsmosisFlags() {
	flag.Func("osmosis-rest", "Osmosis REST endpoints for the USDC account, comma-separated (default mainnet's public ones)", func(s string) error {
		osmoCfg.REST = nil
		for _, u := range strings.Split(s, ",") {
			if u = strings.TrimSpace(u); u != "" {
				osmoCfg.REST = append(osmoCfg.REST, u)
			}
		}
		return nil
	})
	flag.StringVar(&osmoCfg.ChainID, "osmosis-chain-id", osmoCfg.ChainID, "the Osmosis chain the USDC account is on")
	flag.Uint64Var(&osmoCfg.Pool, "osmosis-pool", osmoCfg.Pool, "the AETH/USDC pool on Osmosis that Buy AETH swaps in (0: no USDC account)")
	flag.StringVar(&osmoCfg.USDC, "osmosis-usdc", osmoCfg.USDC, "the pool's USDC denom on Osmosis")
	flag.StringVar(&osmoCfg.Channel, "osmosis-counterparty-channel", osmoCfg.Channel, "Osmosis's end of the Aether transfer channel (AETH's denom on Osmosis comes from it)")
}

func sdkCoin(denom string, amt sdkmath.Int) sdk.Coin { return sdk.Coin{Denom: denom, Amount: amt} }

// osmoEnabled is whether this wallet offers the Osmosis account: it needs
// the channel to Osmosis and a pool.
func osmoEnabled() bool { return osmosisChannel != "" && osmoCfg.Pool != 0 }

func osmoDir() string { return filepath.Join(keyringDir, "osmosis") }

// osmoKeyring opens the Osmosis key's keyring as openWallet opens the
// Aether one: with the typed password, the service's passphrase file, or
// unencrypted where the wallet itself is. Like openWallet it counts as
// use for the auto-lock; readOsmoKeyring is for a request that only
// reads.
func osmoKeyring() (keyring.Keyring, error) { return osmoKeyringFor(true) }

// readOsmoKeyring is osmoKeyring for GET /api/osmosis, which the window
// polls every 20 to 60 seconds: it doesn't count as use.
func readOsmoKeyring() (keyring.Keyring, error) { return osmoKeyringFor(false) }

func osmoKeyringFor(use bool) (keyring.Keyring, error) {
	if !encrypted() {
		return osmo.OpenTest(osmoDir())
	}
	if f := os.Getenv(wallet.KeyringPassphraseFileEnv); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		return osmo.Open(osmoDir(), strings.TrimRight(string(b), "\r\n"))
	}
	pass := currentPass()
	if pass == "" {
		return nil, errLocked
	}
	if use {
		used()
	}
	return osmo.Open(osmoDir(), pass)
}

func osmoClient() *osmo.Client { return osmo.NewClient(osmoCfg) }

// osmosisPoolInfo is what GET /api/network adds about the pool.
func osmosisPoolInfo(m map[string]string) {
	if m == nil || !osmoEnabled() {
		return
	}
	m["pool"] = strconv.FormatUint(osmoCfg.Pool, 10)
	m["usdc"] = osmoCfg.USDC
	m["aethDenom"] = osmoCfg.AETHDenom()
}

func requireOsmo(w http.ResponseWriter) bool {
	if !osmoEnabled() {
		writeError(w, http.StatusConflict, errors.New("this wallet has no Osmosis pool to buy AETH in"))
		return false
	}
	return true
}

// GET /api/osmosis -> {address, balances: {usdc, osmo, aeth}, pool} or
// {address: ""} before the account is made.
func handleOsmosis(w http.ResponseWriter, r *http.Request) {
	if !requireOsmo(w) {
		return
	}
	kr, err := readOsmoKeyring() // polled: not use
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := map[string]any{"chainId": osmoCfg.ChainID, "pool": osmoCfg.Pool, "address": ""}
	addr, err := osmo.Address(kr, osmoCfg.Prefix)
	if errors.Is(err, osmo.ErrNoKey) {
		writeJSON(w, http.StatusOK, out)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out["address"] = addr
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	c := osmoClient()
	if held, err := c.Balances(ctx, addr); err == nil {
		out["balances"] = map[string]string{
			"usdc": held.AmountOf(osmoCfg.USDC).String(),
			"osmo": held.AmountOf("uosmo").String(),
			"aeth": held.AmountOf(osmoCfg.AETHDenom()).String(),
		}
	} else {
		out["balancesError"] = "Osmosis didn't answer: " + err.Error()
	}
	if p, err := c.ReadPool(ctx); err == nil {
		out["reserves"] = map[string]string{"aeth": p.AETH.String(), "usdc": p.USDC.String(), "swapFee": p.SwapFee}
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/osmosis/create -> {address, mnemonic}: the words are shown
// once and are the account's only backup (they also open it in Keplr).
func handleOsmosisCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	if !requireOsmo(w) {
		return
	}
	kr, err := osmoKeyring()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	addr, words, err := osmo.Create(kr, osmoCfg.Prefix)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"address": addr, "mnemonic": words})
}

// POST /api/osmosis/recover {"mnemonic"} -> {address}
func handleOsmosisRecover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	if !requireOsmo(w) {
		return
	}
	var req struct {
		Mnemonic string `json:"mnemonic"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	kr, err := osmoKeyring()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	addr, err := osmo.Recover(kr, osmoCfg.Prefix, strings.Join(strings.Fields(req.Mnemonic), " "))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"address": addr})
}

// defaultSlippage is how far under Osmosis's estimate a buy may fill
// before it fails (and the USDC stays put).
const defaultSlippage = 1.0

// minOut is est less slippagePercent.
func minOut(est sdkmath.Int, slippagePercent float64) sdkmath.Int {
	bps := int64(slippagePercent * 100)
	if bps < 0 {
		bps = 0
	}
	if bps > 5000 {
		bps = 5000
	}
	return est.MulRaw(10_000 - bps).QuoRaw(10_000)
}

// The floor (audit3 WAL-1). The window shows a quote and "at least N";
// N has to reach the signer. Before this, Buy and Sell asked the Osmosis
// REST node again inside the job and signed 99% of whatever it answered,
// so a lying node (or, for a sell, a trader who moved the pool while the
// AETH was on its way) set the minimum. Now every swap request names the
// minimum its user was shown (minAeth for a buy, minUsdc for a sell):
//
//   - a request without one, or with one that isn't a positive whole
//     number in base 10, is refused. There is no fallback to the node's
//     estimate: the window and walletapi ship in one installer, so a
//     window that doesn't send the floor is not a case to serve;
//   - if Osmosis's estimate at trade time is under the floor, nothing is
//     signed;
//   - the signed token_out_min_amount is the larger of the floor and the
//     fresh estimate less slippage, so never under the floor.

// parseMicro reads a positive whole number of base units, strictly in
// base 10 (sdkmath.NewIntFromString guesses the base from a prefix, so
// "0x10" would be 16 and "010" 8). what names the field in the error.
func parseMicro(s, what string) (sdkmath.Int, error) {
	if s == "" {
		return sdkmath.Int{}, fmt.Errorf("%s is missing", what)
	}
	if len(s) > 40 {
		return sdkmath.Int{}, fmt.Errorf("%s: too long to be an amount", what)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return sdkmath.Int{}, fmt.Errorf("%s: %q isn't a whole number of base units", what, s)
		}
	}
	n, ok := sdkmath.NewIntFromString(strings.TrimLeft(s, "0"))
	if !ok || !n.IsPositive() {
		return sdkmath.Int{}, fmt.Errorf("%s: must be more than zero", what)
	}
	return n, nil
}

// errUnderFloor is a swap not made because Osmosis now pays less than the
// user was shown.
var errUnderFloor = errors.New("under the minimum you were shown")

// swapMinimum is the token_out_min_amount to sign: never under floor (what
// the user was shown), and nothing at all when Osmosis's fresh estimate
// est is already under it. unit names the output for the error ("uaeth").
func swapMinimum(est, floor sdkmath.Int, slippage float64, unit string) (sdkmath.Int, error) {
	if floor.IsNil() || !floor.IsPositive() {
		return sdkmath.Int{}, errors.New("no minimum was given for this swap: nothing was signed")
	}
	if est.IsNil() || est.LT(floor) {
		got := "nothing"
		if !est.IsNil() {
			got = est.String() + " " + unit
		}
		return sdkmath.Int{}, fmt.Errorf("Osmosis now estimates %s, %w (%s %s): nothing was signed. Ask for a new quote", got, errUnderFloor, floor, unit)
	}
	min := minOut(est, slippage)
	if min.LT(floor) {
		min = floor
	}
	return min, nil
}

// GET /api/osmosis/quote?usdc=<micro USDC>[&slippage=1] -> {usdc, aeth,
// min, minAeth}; ?aeth=<uaeth> -> {aeth, usdc, min, minUsdc}. min (also
// under the name the buy or sell request takes it by) is what the window
// shows as "at least" and sends back with the trade.
func handleOsmosisQuote(w http.ResponseWriter, r *http.Request) {
	if !requireOsmo(w) {
		return
	}
	slip := defaultSlippage
	if s := r.URL.Query().Get("slippage"); s != "" {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			slip = f
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	// ?aeth= quotes a sell (AETH in, USDC out); ?usdc= a buy.
	if a := r.URL.Query().Get("aeth"); a != "" {
		aeth, ok := sdkmath.NewIntFromString(a)
		if !ok || !aeth.IsPositive() {
			writeError(w, http.StatusBadRequest, errors.New("aeth: an amount in uaeth"))
			return
		}
		est, err := osmoClient().Quote(ctx, sdkCoin(osmoCfg.AETHDenom(), aeth), osmoCfg.USDC)
		if err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		min := minOut(est, slip).String()
		writeJSON(w, http.StatusOK, map[string]string{"aeth": aeth.String(), "usdc": est.String(), "min": min, "minUsdc": min})
		return
	}
	usdc, ok := sdkmath.NewIntFromString(r.URL.Query().Get("usdc"))
	if !ok || !usdc.IsPositive() {
		writeError(w, http.StatusBadRequest, errors.New("pass ?usdc=<amount in millionths of a USDC> or ?aeth=<uaeth>"))
		return
	}
	est, err := osmoClient().Quote(ctx, sdkCoin(osmoCfg.USDC, usdc), osmoCfg.AETHDenom())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	min := minOut(est, slip).String()
	writeJSON(w, http.StatusOK, map[string]string{"usdc": usdc.String(), "aeth": est.String(), "min": min, "minAeth": min})
}

// --- buying: a job that swaps, sends home and follows the packet ---

type buyJob struct {
	mu        sync.Mutex
	ID        string `json:"id"`
	Kind      string `json:"kind"`   // buy or sell
	Status    string `json:"status"` // buy: quoting, swapping, sending, in_flight, arrived, refunded, failed; sell: sending, in_flight, swapping, sold, refunded, failed
	USDC      string `json:"usdc"`   // a buy's spend, a sell's proceeds
	MinAETH   string `json:"minAeth,omitempty"`
	MinUSDC   string `json:"minUsdc,omitempty"`
	AETH      string `json:"aeth,omitempty"` // what the swap bought
	To        string `json:"to"`
	SwapTx    string `json:"swapTx,omitempty"`
	SendTx    string `json:"sendTx,omitempty"`
	Sequence  uint64 `json:"sequence,omitempty"`
	Error     string `json:"error,omitempty"`
	StartedAt int64  `json:"startedAt"`
}

func (j *buyJob) set(f func(*buyJob)) {
	j.mu.Lock()
	f(j)
	j.mu.Unlock()
}

func (j *buyJob) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	b, _ := json.Marshal(j)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

var (
	buyMu   sync.Mutex
	buyJobs = map[string]*buyJob{}
	// buyBusy: one buy or send at a time, since each signs with the
	// Osmosis account's next sequence.
	buyBusy bool
)

// POST /api/osmosis/buy {"usdc": "<micro>", "to": "<account name>",
// "minAeth": "<uaeth>", "slippage": 1} -> {id}: the job's progress is
// GET /api/osmosis/buy/status?id=. minAeth is the minimum the window
// showed (the quote's min) and is required: see swapMinimum.
func handleOsmosisBuy(w http.ResponseWriter, r *http.Request) {
	startOsmoJob(w, r, false)
}

// POST /api/osmosis/send-home {"to": "<account name>"}: sends all the AETH
// the Osmosis account holds home (after a buy whose send didn't arrive).
// No swap, so no minimum: it moves the same AETH to the wallet's own
// account.
func handleOsmosisSendHome(w http.ResponseWriter, r *http.Request) {
	startOsmoJob(w, r, true)
}

func startOsmoJob(w http.ResponseWriter, r *http.Request, homeOnly bool) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	if !requireOsmo(w) {
		return
	}
	var req struct {
		USDC     string  `json:"usdc"`
		To       string  `json:"to"`
		MinAETH  string  `json:"minAeth"`
		Slippage float64 `json:"slippage"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	var usdc, floor sdkmath.Int
	if !homeOnly {
		var err error
		if usdc, err = parseMicro(req.USDC, "usdc (an amount in millionths of a USDC)"); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if floor, err = parseMicro(req.MinAETH, "minAeth (the least AETH, in uaeth, the quote showed)"); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
	}
	if req.Slippage == 0 {
		req.Slippage = defaultSlippage
	}
	wal, err := newWallet()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	to, err := wal.GetAccount(req.To)
	if err != nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("account %q not found", req.To))
		return
	}
	kr, err := osmoKeyring()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if _, err := osmo.Address(kr, osmoCfg.Prefix); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	buyMu.Lock()
	if buyBusy {
		buyMu.Unlock()
		writeError(w, http.StatusConflict, errors.New("a buy is already under way: wait for it to finish"))
		return
	}
	buyBusy = true
	buyMu.Unlock()
	if !homeOnly {
		// Refuse now, with the reason, what the job would refuse anyway.
		if err := floorStillMet(r.Context(), sdkCoin(osmoCfg.USDC, usdc), osmoCfg.AETHDenom(), floor, req.Slippage, "uaeth"); err != nil {
			buyMu.Lock()
			buyBusy = false
			buyMu.Unlock()
			writeError(w, floorStatus(err), err)
			return
		}
	}
	buyMu.Lock()
	id := newJobID()
	job := &buyJob{ID: id, Kind: "buy", Status: "quoting", To: to.Address, StartedAt: time.Now().Unix()}
	if !homeOnly {
		job.USDC = usdc.String()
	}
	buyJobs[id] = job
	buyMu.Unlock()

	go func() {
		defer func() { buyMu.Lock(); buyBusy = false; buyMu.Unlock() }()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
		defer cancel()
		runBuy(ctx, osmoClient(), kr, job, usdc, floor, req.Slippage, homeOnly)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

// floorStillMet asks Osmosis what in buys now and answers an error if that
// is under floor: the check a swap job makes again just before signing,
// made first where the caller can still be told at once (and, for a sell,
// before any AETH leaves Aether).
func floorStillMet(ctx context.Context, in sdk.Coin, outDenom string, floor sdkmath.Int, slippage float64, unit string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	est, err := osmoClient().Quote(ctx, in, outDenom)
	if err != nil {
		return err
	}
	_, err = swapMinimum(est, floor, slippage, unit)
	return err
}

func floorStatus(err error) int {
	if errors.Is(err, errUnderFloor) {
		return http.StatusConflict
	}
	return http.StatusBadGateway
}

func newJobID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// runBuy is one buy: quote, swap, send the AETH home, follow the packet.
// floor is the least AETH the user was shown; the swap is never signed
// for less (swapMinimum).
func runBuy(ctx context.Context, c *osmo.Client, kr keyring.Keyring, job *buyJob, usdc, floor sdkmath.Int, slippage float64, homeOnly bool) {
	fail := func(err error) { job.set(func(j *buyJob) { j.Status, j.Error = "failed", err.Error() }) }
	var aeth sdkmath.Int
	if homeOnly {
		addr, _ := osmo.Address(kr, c.Cfg.Prefix)
		held, err := c.Balances(ctx, addr)
		if err != nil {
			fail(err)
			return
		}
		if aeth = held.AmountOf(c.Cfg.AETHDenom()); !aeth.IsPositive() {
			fail(errors.New("the Osmosis account holds no AETH to send home"))
			return
		}
	} else {
		est, err := c.Quote(ctx, sdkCoin(c.Cfg.USDC, usdc), c.Cfg.AETHDenom())
		if err != nil {
			fail(err)
			return
		}
		min, err := swapMinimum(est, floor, slippage, "uaeth")
		if err != nil {
			fail(fmt.Errorf("%w (your USDC is untouched)", err))
			return
		}
		job.set(func(j *buyJob) { j.Status, j.MinAETH = "swapping", min.String() })
		r, out, err := c.Swap(ctx, kr, usdc, min)
		if err != nil {
			job.set(func(j *buyJob) { j.SwapTx = r.Hash })
			fail(err)
			return
		}
		aeth = out
		job.set(func(j *buyJob) { j.SwapTx, j.AETH = r.Hash, out.String() })
	}
	job.set(func(j *buyJob) { j.Status, j.AETH = "sending", aeth.String() })
	r, seq, err := c.SendHome(ctx, kr, aeth, job.To)
	if err != nil {
		job.set(func(j *buyJob) { j.SendTx = r.Hash })
		fail(fmt.Errorf("bought %s AETH, but sending it home failed: %w (it is in the Osmosis account: Send home tries again)", wallet.FormatAeth(aeth), err))
		return
	}
	job.set(func(j *buyJob) { j.Status, j.SendTx, j.Sequence = "in_flight", r.Hash, seq })
	addr, _ := osmo.Address(kr, c.Cfg.Prefix)
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(6 * time.Second):
		}
		pending, err := c.PacketPending(ctx, seq)
		if err != nil || pending {
			continue
		}
		// Settled: either it arrived, or it timed out and the AETH is
		// back in the Osmosis account.
		held, err := c.Balances(ctx, addr)
		if err == nil && held.AmountOf(c.Cfg.AETHDenom()).GTE(aeth) {
			job.set(func(j *buyJob) {
				j.Status, j.Error = "refunded", "it didn't reach Aether: the AETH is back in the Osmosis account (Send home tries again)"
			})
			return
		}
		job.set(func(j *buyJob) { j.Status = "arrived" })
		return
	}
	job.set(func(j *buyJob) {
		if j.Status == "in_flight" {
			j.Error = "still on its way after 40 minutes: check the Aether account's balance"
		}
	})
}

// --- selling: send AETH to the Osmosis account, then swap it for USDC ---

// POST /api/osmosis/sell {"aeth": "<uaeth>", "from": "<account name>",
// "minUsdc": "<micro USDC>", "slippage": 1} sends AETH from an Aether
// account to the wallet's Osmosis account over the channel, then sells it
// in the pool; the USDC stays in the Osmosis account (Withdraw takes it
// elsewhere). {"waiting": true, "aeth", "minUsdc"} instead sells that much
// of the AETH already waiting in the Osmosis account. minUsdc is the
// minimum the window showed for aeth (the quote's min) and is required
// either way, as is aeth: the floor belongs to one amount. Progress at
// GET /api/osmosis/buy/status?id=.
func handleOsmosisSell(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	if !requireOsmo(w) {
		return
	}
	var req struct {
		AETH     string  `json:"aeth"`
		From     string  `json:"from"`
		MinUSDC  string  `json:"minUsdc"`
		Slippage float64 `json:"slippage"`
		Waiting  bool    `json:"waiting"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	aeth, err := parseMicro(req.AETH, "aeth (an amount in uaeth)")
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	floor, err := parseMicro(req.MinUSDC, "minUsdc (the least USDC, in millionths, the quote showed)")
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Slippage == 0 {
		req.Slippage = defaultSlippage
	}
	kr, err := osmoKeyring()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	osmoAddr, err := osmo.Address(kr, osmoCfg.Prefix)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if !req.Waiting {
		wal, err := newWallet()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if _, err := wal.GetAccount(req.From); err != nil {
			writeError(w, http.StatusNotFound, fmt.Errorf("account %q not found", req.From))
			return
		}
	}
	buyMu.Lock()
	if buyBusy {
		buyMu.Unlock()
		writeError(w, http.StatusConflict, errors.New("a buy or sell is already under way: wait for it to finish"))
		return
	}
	buyBusy = true
	buyMu.Unlock()
	// Before any AETH leaves Aether: if Osmosis already pays less than
	// the user was shown, refuse here rather than strand the AETH on
	// Osmosis with a swap that won't be signed.
	if err := floorStillMet(r.Context(), sdkCoin(osmoCfg.AETHDenom(), aeth), osmoCfg.USDC, floor, req.Slippage, "millionths of a USDC"); err != nil {
		buyMu.Lock()
		buyBusy = false
		buyMu.Unlock()
		writeError(w, floorStatus(err), err)
		return
	}
	buyMu.Lock()
	id := newJobID()
	job := &buyJob{ID: id, Kind: "sell", Status: "sending", To: osmoAddr, AETH: aeth.String(), StartedAt: time.Now().Unix()}
	if req.Waiting {
		job.Status = "swapping"
	}
	buyJobs[id] = job
	buyMu.Unlock()

	go func() {
		defer func() { buyMu.Lock(); buyBusy = false; buyMu.Unlock() }()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
		defer cancel()
		runSell(ctx, osmoClient(), kr, job, req.From, osmoAddr, aeth, floor, req.Slippage, req.Waiting)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

// runSell is one sell: send the AETH over, follow the packet, swap.
// floor is the least USDC the user was shown for aeth; the swap is never
// signed for less (swapMinimum). The pool can move while the AETH is on
// its way (the transfer is public before the swap), which is what the
// floor is for: the AETH then waits in the Osmosis account.
func runSell(ctx context.Context, c *osmo.Client, kr keyring.Keyring, job *buyJob, from, osmoAddr string, aeth, floor sdkmath.Int, slippage float64, waiting bool) {
	fail := func(err error) { job.set(func(j *buyJob) { j.Status, j.Error = "failed", err.Error() }) }
	if waiting {
		held, err := c.Balances(ctx, osmoAddr)
		if err != nil {
			fail(err)
			return
		}
		if have := held.AmountOf(c.Cfg.AETHDenom()); have.LT(aeth) {
			fail(fmt.Errorf("the Osmosis account holds %s AETH, less than the %s to sell: nothing was signed", wallet.FormatAeth(have), wallet.FormatAeth(aeth)))
			return
		}
	} else {
		hash, code, rawLog, _, err := sendToOsmosis(ctx, from, osmoAddr, aeth)
		if err != nil {
			fail(err)
			return
		}
		if code != 0 {
			fail(fmt.Errorf("Aether refused the transfer: %s (code %d)", rawLog, code))
			return
		}
		job.set(func(j *buyJob) { j.Status, j.SendTx = "in_flight", hash })
		if err := waitArrived(ctx, c, job, hash, osmoAddr, aeth); err != nil {
			return // waitArrived set the job's state
		}
	}
	est, err := c.Quote(ctx, sdkCoin(c.Cfg.AETHDenom(), aeth), c.Cfg.USDC)
	if err != nil {
		fail(fmt.Errorf("%w (the AETH is in the Osmosis account: Sell waiting AETH tries again, Send home brings it back)", err))
		return
	}
	min, err := swapMinimum(est, floor, slippage, "millionths of a USDC")
	if err != nil {
		fail(fmt.Errorf("%w (the AETH is in the Osmosis account: Sell waiting AETH asks for a new quote, Send home brings it back)", err))
		return
	}
	job.set(func(j *buyJob) { j.Status, j.MinUSDC = "swapping", min.String() })
	r, out, err := c.Sell(ctx, kr, aeth, min)
	if err != nil {
		job.set(func(j *buyJob) { j.SwapTx = r.Hash })
		fail(fmt.Errorf("%w (the AETH is in the Osmosis account: Sell waiting AETH tries again, Send home brings it back)", err))
		return
	}
	job.set(func(j *buyJob) { j.Status, j.SwapTx, j.USDC = "sold", r.Hash, out.String() })
}

// waitArrived follows a transfer to Osmosis until it is acknowledged and
// the AETH shows in the Osmosis account, or comes back.
func waitArrived(ctx context.Context, c *osmo.Client, job *buyJob, hash, osmoAddr string, aeth sdkmath.Int) error {
	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		job.set(func(j *buyJob) { j.Status, j.Error = "failed", err.Error() })
		return err
	}
	defer client.Close()
	var seq uint64
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
		if seq == 0 {
			if seq, err = client.SentPacketSequence(ctx, hash, osmosisChannel); err != nil {
				seq = 0
				// In a block but with no packet: the chain took the
				// transaction and then refused the transfer (CheckTx had
				// passed, so sendToOsmosis saw code 0). Without this the
				// sale read "in flight" for 40 minutes and held the
				// one-job-at-a-time lock all that while.
				if !errors.Is(err, wallet.ErrTransactionNotFound) {
					if e := refusedInBlock(client.GetTransactionByHash, hash); e != nil {
						job.set(func(j *buyJob) { j.Status, j.Error = "failed", e.Error() })
						return e
					}
				}
				continue // not in a block yet
			}
			job.set(func(j *buyJob) { j.Sequence = seq })
		}
		out, err := client.SentPacketOutcome(ctx, "transfer", osmosisChannel, seq)
		if err != nil || out.Status == wallet.PacketInFlight {
			continue
		}
		if out.Status == wallet.PacketFailed || out.Status == wallet.PacketTimedOut {
			e := errors.New("it didn't reach Osmosis: the AETH came back to your Aether account")
			job.set(func(j *buyJob) { j.Status, j.Error = "refunded", e.Error() })
			return e
		}
		// Acknowledged: wait for it to show in the Osmosis account.
		for i := 0; i < 20 && ctx.Err() == nil; i++ {
			if held, err := c.Balances(ctx, osmoAddr); err == nil && held.AmountOf(c.Cfg.AETHDenom()).GTE(aeth) {
				return nil
			}
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		}
		e := errors.New("Osmosis acknowledged the transfer but the AETH doesn't show in the Osmosis account yet: check it on Osmosis")
		job.set(func(j *buyJob) { j.Status, j.Error = "failed", e.Error() })
		return e
	}
	e := errors.New("still on its way to Osmosis after 40 minutes")
	job.set(func(j *buyJob) { j.Status, j.Error = "failed", e.Error() })
	return e
}

// refusedInBlock is the error for a transfer whose transaction is in a
// block and failed there (the channel is closed, the balance was spent in
// between): nil while it can't be read or if it succeeded.
func refusedInBlock(lookup func(hash string) (*wallet.TransactionDetail, error), hash string) error {
	d, err := lookup(hash)
	if err != nil || d == nil || d.Code == 0 {
		return nil
	}
	return fmt.Errorf("Aether refused the transfer in its block: %s (code %d). The AETH is still in your Aether account, less the fee", d.RawLog, d.Code)
}

// GET /api/osmosis/buy/status?id=
func handleOsmosisBuyStatus(w http.ResponseWriter, r *http.Request) {
	buyMu.Lock()
	job := buyJobs[r.URL.Query().Get("id")]
	buyMu.Unlock()
	if job == nil {
		writeError(w, http.StatusNotFound, errors.New("no such buy"))
		return
	}
	writeJSON(w, http.StatusOK, job.snapshot())
}

// POST /api/osmosis/withdraw {"to": "osmo1…", "asset": "usdc"|"osmo", "amount": "<micro>"}
// takes USDC or OSMO out of the Osmosis account to another Osmosis address.
func handleOsmosisWithdraw(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, errors.New("use POST"))
		return
	}
	if !requireOsmo(w) {
		return
	}
	var req struct {
		To     string `json:"to"`
		Asset  string `json:"asset"`
		Amount string `json:"amount"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := validOsmosisAddress(req.To); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	denom := map[string]string{"usdc": osmoCfg.USDC, "osmo": "uosmo"}[req.Asset]
	amt, ok := sdkmath.NewIntFromString(req.Amount)
	if denom == "" || !ok || !amt.IsPositive() {
		writeError(w, http.StatusBadRequest, errors.New("asset usdc or osmo, and an amount in millionths"))
		return
	}
	kr, err := osmoKeyring()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	buyMu.Lock()
	if buyBusy {
		buyMu.Unlock()
		writeError(w, http.StatusConflict, errors.New("a buy is under way: wait for it to finish"))
		return
	}
	buyBusy = true
	buyMu.Unlock()
	defer func() { buyMu.Lock(); buyBusy = false; buyMu.Unlock() }()
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	res, err := osmoClient().SendTo(ctx, kr, req.To, sdkCoin(denom, amt))
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "tx_hash": res.Hash})
}
