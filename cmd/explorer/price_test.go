package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The live voucher Gitty's handshake made on 2026-12-08: AETH sent over
// Aether's channel-0 arrives on Osmosis as this denom (channel-111112).
const liveAethOnOsmosis = "ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87"

func TestAethDenomOnOsmosis_MatchesTheLiveVoucher(t *testing.T) {
	if got := aethDenomOnOsmosis("channel-111112"); got != liveAethOnOsmosis {
		t.Fatalf("got %s, want %s", got, liveAethOnOsmosis)
	}
}

func setPriceFlags(t *testing.T, pool uint64, rest string) {
	t.Helper()
	old := []any{osmosisPoolID, osmosisRESTFlag, osmosisChannelFlag, quoteSymbol, quoteDecimals}
	osmosisPoolID, osmosisRESTFlag, osmosisChannelFlag, quoteSymbol, quoteDecimals = pool, rest, "channel-111112", "USDC", 6
	t.Cleanup(func() {
		osmosisPoolID, osmosisRESTFlag, osmosisChannelFlag = old[0].(uint64), old[1].(string), old[2].(string)
		quoteSymbol, quoteDecimals = old[3].(string), old[4].(uint)
	})
}

func poolJSON(aethAmount, quoteAmount, weightA, weightQ string) string {
	return fmt.Sprintf(`{"pool":{"@type":"/osmosis.gamm.v1beta1.Pool","pool_params":{"swap_fee":"0.003000000000000000"},
"pool_assets":[{"token":{"denom":"%s","amount":"%s"},"weight":"%s"},
{"token":{"denom":"ibc/498A0751C798A0D9A389AA3691123DADA57DAA4FE165D5C75894505B876BA6E4","amount":"%s"},"weight":"%s"}]}}`,
		liveAethOnOsmosis, aethAmount, weightA, quoteAmount, weightQ)
}

func TestPrice_FromTheOpeningPool(t *testing.T) {
	// The planned opening: 1,000 AETH beside 500 USDC, 1:1 weights.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/osmosis/poolmanager/v1beta1/pools/42" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, poolJSON("1000000000", "500000000", "1073741824", "1073741824"))
	}))
	defer srv.Close()
	setPriceFlags(t, 42, "http://127.0.0.1:1,"+srv.URL) // the first endpoint refuses; the second answers

	p, err := fetchPrice(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.Price != "0.500000" || p.Reserves.AETH != "1000" || p.Reserves.Quote != "500" || p.Liquidity != "1000.00" {
		t.Fatalf("price %s reserves %+v liquidity %s", p.Price, *p.Reserves, p.Liquidity)
	}
	if p.SwapFeePercent != "0.3" || p.Pair != "AETH/USDC" || p.Chain != "osmosis-1" {
		t.Fatalf("fee %s pair %s chain %s", p.SwapFeePercent, p.Pair, p.Chain)
	}
	if p.PoolURL != "https://app.osmosis.zone/pool/42" || !strings.Contains(p.PoolExplorer, "/pools/42") {
		t.Fatalf("links %s %s", p.PoolURL, p.PoolExplorer)
	}
}

func TestPrice_WeightsCount(t *testing.T) {
	// 80/20 AETH/USDC: price = (Rq/Wq)/(Ra/Wa) = (100/20)/(1000/80) = 0.4.
	var pool balancerPool
	if err := json.Unmarshal([]byte(poolJSON("1000000000", "100000000", "80", "20")), &pool); err != nil {
		t.Fatal(err)
	}
	setPriceFlags(t, 7, "")
	p, err := priceFromPool(pool, liveAethOnOsmosis, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if p.Price != "0.400000" {
		t.Fatalf("price %s, want 0.400000", p.Price)
	}
}

func TestPrice_RefusesAPoolWithoutAETH(t *testing.T) {
	var pool balancerPool
	if err := json.Unmarshal([]byte(poolJSON("1000000000", "500000000", "1", "1")), &pool); err != nil {
		t.Fatal(err)
	}
	setPriceFlags(t, 7, "")
	if _, err := priceFromPool(pool, aethDenomOnOsmosis("channel-5"), time.Now()); err == nil || !strings.Contains(err.Error(), "no AETH") {
		t.Fatalf("want a refusal naming the missing AETH, got %v", err)
	}
	pool.Pool.Type = "/osmosis.concentratedliquidity.v1beta1.Pool"
	if _, err := priceFromPool(pool, liveAethOnOsmosis, time.Now()); err == nil {
		t.Fatal("a non-balancer pool must be refused")
	}
}

func TestPrice_CacheServesStaleThenGivesUp(t *testing.T) {
	setPriceFlags(t, 9, "x")
	good := &priceDTO{Enabled: true, Pool: 9, Price: "0.500000"}
	failing := false
	calls := 0
	c := &priceCache{fetch: func(context.Context) (*priceDTO, error) {
		calls++
		if failing {
			return nil, errors.New("down")
		}
		return good, nil
	}}
	t0 := time.Unix(1_000_000, 0)
	if p := c.get(context.Background(), t0); p.Price != "0.500000" || p.Stale {
		t.Fatalf("first read: %+v", p)
	}
	c.get(context.Background(), t0.Add(10*time.Second)) // inside the TTL: no upstream call
	if calls != 1 {
		t.Fatalf("%d upstream calls inside the TTL, want 1", calls)
	}
	failing = true
	if p := c.get(context.Background(), t0.Add(31*time.Second)); p.Price != "0.500000" || !p.Stale {
		t.Fatalf("after a failed read the last good one should show, stale: %+v", p)
	}
	if p := c.get(context.Background(), t0.Add(2*time.Hour)); p.Price != "" || p.Error == "" || !p.Enabled {
		t.Fatalf("past an hour the old price must not show: %+v", p)
	}
}

func TestPrice_OffUntilThePoolIsSet(t *testing.T) {
	setPriceFlags(t, 0, "")
	rec := httptest.NewRecorder()
	handlePrice(rec, httptest.NewRequest(http.MethodGet, "/api/price", nil))
	if strings.TrimSpace(rec.Body.String()) != `{"enabled":false}` {
		t.Fatalf("got %s", rec.Body.String())
	}
	if err := checkPriceFlags(); err != nil {
		t.Fatal(err)
	}
	osmosisPoolID, osmosisChannelFlag = 5, ""
	if err := checkPriceFlags(); err == nil {
		t.Fatal("a pool without --osmosis-channel must be refused")
	}
}
