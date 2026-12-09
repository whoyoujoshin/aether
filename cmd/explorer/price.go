package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/wallet"
)

// --- GET /api/price ---
//
// AETH's price in the AETH/USDC pool on Osmosis (docs/OSMOSIS-MAINNET.md,
// step 9): a balancer pool, read from an Osmosis REST endpoint. Off until
// --osmosis-pool names the pool; the pool's number exists only once it's
// created. One upstream read serves every visitor for priceTTL, so the
// page polling Osmosis's public endpoints never scales with traffic.
//
// It is the pool's spot price, not a market price: the pool is small, so
// one trade moves it, and the page says so.

const (
	priceTTL      = 30 * time.Second
	priceKeepLast = time.Hour // serve the last good read, marked stale, this long
	osmosisMain   = "osmosis-1"
)

var (
	osmosisPoolID      uint64
	osmosisRESTFlag    string
	osmosisChannelFlag string
	quoteSymbol        string
	quoteDecimals      uint

	priceHTTP = &http.Client{Timeout: 10 * time.Second}
	prices    = &priceCache{}
)

func registerPriceFlags(fs *flag.FlagSet) {
	fs.Uint64Var(&osmosisPoolID, "osmosis-pool", 0, "the AETH pool on Osmosis whose price /api/price and the Overview show (0: off; set once the pool exists)")
	fs.StringVar(&osmosisRESTFlag, "osmosis-rest", "https://lcd.osmosis.zone", "Osmosis REST endpoints, comma-separated, tried in order")
	fs.StringVar(&osmosisChannelFlag, "osmosis-channel", "channel-111112", "Osmosis's end of the Aether transfer channel (aether-1's channel-0 is channel-111112 there, opened 2026-12-08): AETH's denom on Osmosis is derived from it")
	fs.StringVar(&quoteSymbol, "osmosis-quote-symbol", "USDC", "the pool's other token, as the page names it")
	fs.UintVar(&quoteDecimals, "osmosis-quote-decimals", 6, "the other token's decimals (USDC: 6)")
}

// checkPriceFlags refuses a pool without the channel that names AETH in it.
func checkPriceFlags() error {
	if osmosisPoolID == 0 {
		return nil
	}
	if !strings.HasPrefix(osmosisChannelFlag, "channel-") {
		return fmt.Errorf("--osmosis-pool needs --osmosis-channel channel-N (Osmosis's end of the Aether channel)")
	}
	if len(osmosisRESTs()) == 0 {
		return fmt.Errorf("--osmosis-pool needs --osmosis-rest")
	}
	if quoteDecimals > 18 {
		return fmt.Errorf("--osmosis-quote-decimals %d is too large", quoteDecimals)
	}
	return nil
}

func osmosisRESTs() []string {
	var out []string
	for _, u := range strings.Split(osmosisRESTFlag, ",") {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// aethDenomOnOsmosis is AETH's IBC denom on Osmosis over channel.
func aethDenomOnOsmosis(channel string) string {
	return fmt.Sprintf("ibc/%X", sha256.Sum256([]byte("transfer/"+channel+"/"+wallet.BaseDenom)))
}

type priceReservesDTO struct {
	AETH  string `json:"aeth"`
	Quote string `json:"quote"`
}

type priceDTO struct {
	// Enabled is false until the explorer is given the pool; nothing else
	// is set then.
	Enabled bool   `json:"enabled"`
	Chain   string `json:"chain,omitempty"`
	Pool    uint64 `json:"pool,omitempty"`
	Pair    string `json:"pair,omitempty"`
	// Price is the pool's spot price: quote per AETH, before fees.
	Price    string            `json:"price,omitempty"`
	Reserves *priceReservesDTO `json:"reserves,omitempty"`
	// Liquidity is the pool's whole value in the quote token at Price.
	Liquidity      string `json:"liquidity,omitempty"`
	SwapFeePercent string `json:"swapFeePercent,omitempty"`
	PoolURL        string `json:"poolUrl,omitempty"`
	PoolExplorer   string `json:"poolExplorerUrl,omitempty"`
	UpdatedAt      string `json:"updatedAt,omitempty"`
	// Stale: Osmosis didn't answer the latest read; this is the last good
	// one, at most an hour old.
	Stale bool   `json:"stale,omitempty"`
	Error string `json:"error,omitempty"`
	Note  string `json:"note,omitempty"`
}

func handlePrice(w http.ResponseWriter, r *http.Request) {
	if osmosisPoolID == 0 {
		writeJSON(w, http.StatusOK, priceDTO{Enabled: false})
		return
	}
	writeJSON(w, http.StatusOK, prices.get(r.Context(), time.Now()))
}

// priceCache holds the last good read and when it was tried.
type priceCache struct {
	mu      sync.Mutex
	last    *priceDTO
	lastAt  time.Time
	tried   time.Time
	lastErr string
	fetch   func(ctx context.Context) (*priceDTO, error) // tests replace it
}

func (c *priceCache) get(ctx context.Context, now time.Time) priceDTO {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.tried) >= priceTTL {
		c.tried = now
		fetch := c.fetch
		if fetch == nil {
			fetch = fetchPrice
		}
		fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		p, err := fetch(fctx)
		cancel()
		if err == nil {
			c.last, c.lastAt, c.lastErr = p, now, ""
		} else {
			c.lastErr = err.Error()
		}
	}
	if c.last != nil && now.Sub(c.lastAt) < priceKeepLast {
		out := *c.last
		out.Stale = c.lastErr != ""
		return out
	}
	return priceDTO{Enabled: true, Chain: osmosisMain, Pool: osmosisPoolID, Pair: "AETH/" + quoteSymbol,
		PoolURL: poolURL(osmosisPoolID), PoolExplorer: poolExplorerURL(osmosisPoolID),
		Error: "Osmosis didn't answer: " + c.lastErr}
}

func poolURL(id uint64) string { return fmt.Sprintf("https://app.osmosis.zone/pool/%d", id) }
func poolExplorerURL(id uint64) string {
	return fmt.Sprintf("https://celatone.osmosis.zone/osmosis-1/pools/%d", id)
}

func fetchPrice(ctx context.Context) (*priceDTO, error) {
	var last error
	for _, base := range osmosisRESTs() {
		p, err := fetchPriceFrom(ctx, base)
		if err == nil {
			return p, nil
		}
		last = err
	}
	if last == nil {
		last = errors.New("no --osmosis-rest")
	}
	return nil, last
}

type balancerPool struct {
	Pool struct {
		Type       string `json:"@type"`
		PoolParams struct {
			SwapFee string `json:"swap_fee"`
		} `json:"pool_params"`
		PoolAssets []struct {
			Token struct {
				Denom  string `json:"denom"`
				Amount string `json:"amount"`
			} `json:"token"`
			Weight string `json:"weight"`
		} `json:"pool_assets"`
	} `json:"pool"`
}

func fetchPriceFrom(ctx context.Context, base string) (*priceDTO, error) {
	u := fmt.Sprintf("%s/osmosis/poolmanager/v1beta1/pools/%d", base, osmosisPoolID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := priceHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", base, resp.StatusCode)
	}
	var p balancerPool
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", base, err)
	}
	return priceFromPool(p, aethDenomOnOsmosis(osmosisChannelFlag), time.Now())
}

// priceFromPool works out the spot price of a two-token balancer pool
// holding aethDenom: (Rq/Wq) / (Ra/Wa), each reserve in whole tokens.
func priceFromPool(p balancerPool, aethDenom string, at time.Time) (*priceDTO, error) {
	if p.Pool.Type != "/osmosis.gamm.v1beta1.Pool" {
		return nil, fmt.Errorf("pool %d is %q, not a balancer pool", osmosisPoolID, p.Pool.Type)
	}
	if len(p.Pool.PoolAssets) != 2 {
		return nil, fmt.Errorf("pool %d holds %d tokens, not 2", osmosisPoolID, len(p.Pool.PoolAssets))
	}
	var ra, wa, rq, wq *big.Int
	for _, pa := range p.Pool.PoolAssets {
		amt, ok1 := new(big.Int).SetString(pa.Token.Amount, 10)
		wt, ok2 := new(big.Int).SetString(pa.Weight, 10)
		if !ok1 || !ok2 || amt.Sign() <= 0 || wt.Sign() <= 0 {
			return nil, fmt.Errorf("pool %d: unreadable or empty %q", osmosisPoolID, pa.Token.Denom)
		}
		if pa.Token.Denom == aethDenom {
			ra, wa = amt, wt
		} else {
			rq, wq = amt, wt
		}
	}
	if ra == nil || rq == nil {
		return nil, fmt.Errorf("pool %d holds no AETH (%s): check --osmosis-channel", osmosisPoolID, aethDenom)
	}
	aethUnit := big.NewInt(1_000_000)
	quoteUnit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(quoteDecimals)), nil)
	aeth := new(big.Rat).SetFrac(ra, aethUnit)
	quote := new(big.Rat).SetFrac(rq, quoteUnit)
	price := new(big.Rat).Quo(
		new(big.Rat).Quo(quote, new(big.Rat).SetInt(wq)),
		new(big.Rat).Quo(aeth, new(big.Rat).SetInt(wa)),
	)
	liquidity := new(big.Rat).Add(quote, new(big.Rat).Mul(aeth, price))
	fee, ok := new(big.Rat).SetString(p.Pool.PoolParams.SwapFee)
	if !ok {
		return nil, fmt.Errorf("pool %d: unreadable swap fee %q", osmosisPoolID, p.Pool.PoolParams.SwapFee)
	}
	return &priceDTO{
		Enabled:        true,
		Chain:          osmosisMain,
		Pool:           osmosisPoolID,
		Pair:           "AETH/" + quoteSymbol,
		Price:          price.FloatString(6),
		Reserves:       &priceReservesDTO{AETH: trimDecimals(aeth.FloatString(6)), Quote: trimDecimals(quote.FloatString(6))},
		Liquidity:      liquidity.FloatString(2),
		SwapFeePercent: trimDecimals(new(big.Rat).Mul(fee, big.NewRat(100, 1)).FloatString(2)),
		PoolURL:        poolURL(osmosisPoolID),
		PoolExplorer:   poolExplorerURL(osmosisPoolID),
		UpdatedAt:      at.UTC().Format(time.RFC3339),
		Note: "The spot price in one small pool on Osmosis, not a market price: a single trade can move it a lot. " +
			"Osmosis's taker fee comes on top of the pool's swap fee.",
	}, nil
}

func trimDecimals(s string) string {
	if !strings.Contains(s, ".") {
		return s
	}
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}
