package onramp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/osmo"
	"github.com/whoyoujoshin/aether/wallet"
)

const (
	priceTTL      = 30 * time.Second
	priceKeepLast = 5 * time.Minute
)

// Price is one AETH quote in USDC.
type Price struct {
	USDCPerAETH string    `json:"usdc_per_aeth"`
	Source      string    `json:"source"`
	Stale       bool      `json:"stale"`
	UpdatedAt   time.Time `json:"updated_at"`
	Error       string    `json:"error,omitempty"`
}

// PriceFeed reads Osmosis pool 3737 and falls back to a static price.
type PriceFeed struct {
	mu      sync.Mutex
	http    *http.Client
	osmosis osmo.Config
	static  string
	maxAge  time.Duration
	last    *Price
	lastAt  time.Time
	tried   time.Time
	fetch   func(ctx context.Context) (string, error)
	now     func() time.Time
}

// NewPriceFeed builds a feed. staticPrice is USDC per AETH, e.g. "0.50".
func NewPriceFeed(staticPrice string, maxAge time.Duration) *PriceFeed {
	if staticPrice == "" {
		staticPrice = "0.50"
	}
	if maxAge <= 0 {
		maxAge = 10 * time.Minute
	}
	cfg := osmo.Mainnet()
	return &PriceFeed{
		http:    &http.Client{Timeout: 10 * time.Second},
		osmosis: cfg,
		static:  staticPrice,
		maxAge:  maxAge,
		now:     time.Now,
	}
}

// Current returns a usable price or ErrStalePrice.
func (f *PriceFeed) Current(ctx context.Context) (Price, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if now.Sub(f.tried) >= priceTTL {
		f.tried = now
		fetch := f.fetch
		if fetch == nil {
			fetch = f.fetchOsmosis
		}
		fctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		p, err := fetch(fctx)
		cancel()
		if err == nil {
			if _, perr := parsePrice(p); perr == nil {
				f.last = &Price{USDCPerAETH: p, Source: "osmosis", UpdatedAt: now}
				f.lastAt = now
			} else {
				err = perr
			}
		}
		if err != nil {
			if f.last != nil && now.Sub(f.lastAt) <= f.maxAge {
				out := *f.last
				out.Stale = true
				out.Error = err.Error()
				return out, nil
			}
			if _, perr := parsePrice(f.static); perr == nil {
				return Price{USDCPerAETH: f.static, Source: "static", Stale: f.last != nil, UpdatedAt: now, Error: err.Error()}, nil
			}
			return Price{}, fmt.Errorf("%w: %v", ErrStalePrice, err)
		}
	}
	if f.last != nil && now.Sub(f.lastAt) <= f.maxAge {
		return *f.last, nil
	}
	if f.last != nil && now.Sub(f.lastAt) <= priceKeepLast {
		out := *f.last
		out.Stale = true
		return out, nil
	}
	if _, err := parsePrice(f.static); err == nil {
		return Price{USDCPerAETH: f.static, Source: "static", UpdatedAt: now}, nil
	}
	return Price{}, ErrStalePrice
}

func (f *PriceFeed) fetchOsmosis(ctx context.Context) (string, error) {
	var last error
	for _, base := range f.osmosis.REST {
		p, err := fetchPoolPrice(ctx, f.http, strings.TrimRight(base, "/"), f.osmosis)
		if err == nil {
			return p, nil
		}
		last = err
	}
	if last == nil {
		last = errors.New("no Osmosis REST endpoint")
	}
	return "", last
}

type balancerPool struct {
	Pool struct {
		Type       string `json:"@type"`
		PoolAssets []struct {
			Token struct {
				Denom  string `json:"denom"`
				Amount string `json:"amount"`
			} `json:"token"`
			Weight string `json:"weight"`
		} `json:"pool_assets"`
	} `json:"pool"`
}

func fetchPoolPrice(ctx context.Context, hc *http.Client, base string, cfg osmo.Config) (string, error) {
	u := fmt.Sprintf("%s/osmosis/poolmanager/v1beta1/pools/%d", base, cfg.Pool)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", base, resp.StatusCode)
	}
	var p balancerPool
	if err := json.Unmarshal(body, &p); err != nil {
		return "", err
	}
	return priceFromPool(p, cfg.AETHDenom())
}

func priceFromPool(p balancerPool, aethDenom string) (string, error) {
	if p.Pool.Type != "/osmosis.gamm.v1beta1.Pool" {
		return "", fmt.Errorf("pool is %q, not a balancer pool", p.Pool.Type)
	}
	if len(p.Pool.PoolAssets) != 2 {
		return "", fmt.Errorf("pool holds %d tokens, not 2", len(p.Pool.PoolAssets))
	}
	var ra, wa, rq, wq *big.Int
	for _, pa := range p.Pool.PoolAssets {
		amt, ok1 := new(big.Int).SetString(pa.Token.Amount, 10)
		wt, ok2 := new(big.Int).SetString(pa.Weight, 10)
		if !ok1 || !ok2 || amt.Sign() <= 0 || wt.Sign() <= 0 {
			return "", fmt.Errorf("unreadable reserve %q", pa.Token.Denom)
		}
		if pa.Token.Denom == aethDenom {
			ra, wa = amt, wt
		} else {
			rq, wq = amt, wt
		}
	}
	if ra == nil || rq == nil {
		return "", fmt.Errorf("pool holds no AETH (%s)", aethDenom)
	}
	aeth := new(big.Rat).SetFrac(ra, big.NewInt(1_000_000))
	quote := new(big.Rat).SetFrac(rq, big.NewInt(1_000_000))
	price := new(big.Rat).Quo(
		new(big.Rat).Quo(quote, new(big.Rat).SetInt(wq)),
		new(big.Rat).Quo(aeth, new(big.Rat).SetInt(wa)),
	)
	_ = wallet.BaseDenom
	return price.FloatString(8), nil
}

// AETHDenomOnOsmosis is the IBC denom of uaeth over channel.
func AETHDenomOnOsmosis(channel string) string {
	return fmt.Sprintf("ibc/%X", sha256.Sum256([]byte("transfer/"+channel+"/uaeth")))
}
