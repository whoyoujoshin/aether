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
// unencrypted where the wallet itself is.
func osmoKeyring() (keyring.Keyring, error) {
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
	passMu.Lock()
	lastUse = time.Now()
	passMu.Unlock()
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
	kr, err := osmoKeyring()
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

// GET /api/osmosis/quote?usdc=<micro USDC>[&slippage=1] -> {aeth, min}
func handleOsmosisQuote(w http.ResponseWriter, r *http.Request) {
	if !requireOsmo(w) {
		return
	}
	usdc, ok := sdkmath.NewIntFromString(r.URL.Query().Get("usdc"))
	if !ok || !usdc.IsPositive() {
		writeError(w, http.StatusBadRequest, errors.New("pass ?usdc=<amount in millionths of a USDC>"))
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
	est, err := osmoClient().Quote(ctx, sdkCoin(osmoCfg.USDC, usdc), osmoCfg.AETHDenom())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"usdc": usdc.String(), "aeth": est.String(), "min": minOut(est, slip).String()})
}

// --- buying: a job that swaps, sends home and follows the packet ---

type buyJob struct {
	mu        sync.Mutex
	ID        string `json:"id"`
	Status    string `json:"status"` // quoting, swapping, sending, in_flight, arrived, refunded, failed
	USDC      string `json:"usdc"`
	MinAETH   string `json:"minAeth,omitempty"`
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

// POST /api/osmosis/buy {"usdc": "<micro>", "to": "<account name>", "slippage": 1}
// -> {id}: the job's progress is GET /api/osmosis/buy/status?id=.
func handleOsmosisBuy(w http.ResponseWriter, r *http.Request) {
	startOsmoJob(w, r, false)
}

// POST /api/osmosis/send-home {"to": "<account name>"}: sends all the AETH
// the Osmosis account holds home (after a buy whose send didn't arrive).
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
		Slippage float64 `json:"slippage"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	usdc, ok := sdkmath.NewIntFromString(req.USDC)
	if !homeOnly && (!ok || !usdc.IsPositive()) {
		writeError(w, http.StatusBadRequest, errors.New("usdc: an amount in millionths of a USDC"))
		return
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
	id := newJobID()
	job := &buyJob{ID: id, Status: "quoting", To: to.Address, StartedAt: time.Now().Unix()}
	if !homeOnly {
		job.USDC = usdc.String()
	}
	buyJobs[id] = job
	buyMu.Unlock()

	go func() {
		defer func() { buyMu.Lock(); buyBusy = false; buyMu.Unlock() }()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
		defer cancel()
		runBuy(ctx, osmoClient(), kr, job, usdc, req.Slippage, homeOnly)
	}()
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

func newJobID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// runBuy is one buy: quote, swap, send the AETH home, follow the packet.
func runBuy(ctx context.Context, c *osmo.Client, kr keyring.Keyring, job *buyJob, usdc sdkmath.Int, slippage float64, homeOnly bool) {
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
		min := minOut(est, slippage)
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
