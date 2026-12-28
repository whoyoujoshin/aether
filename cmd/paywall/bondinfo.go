package main

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
)

// --bond-info (docs/JOBS.md, "Bonds"): the paywall reads its payee's
// bonds and the takes against them from the node and states them in
// every 402's Aether offers (extra.aether.bond) and in its manifest.
//
// Off unless asked for. Two reasons: it adds node reads to a process
// that otherwise makes none until a payment arrives (an escrow search
// and a take search, both through the wallet's scan cache so repeats ask
// only for what's new, every bondInfoEvery), and several paywalls often
// share one node; and a seller should choose to put a statement about
// itself in its offers. On, it states the bond either way: "no bond" is
// said, not left out.

const (
	// bondInfoEvery is how often the chain is read again.
	bondInfoEvery = 5 * time.Minute
	// bondInfoStale is how old a reading may be and still be stated: past
	// it (the node unreachable for that long) the offers say nothing
	// rather than repeat an old claim.
	bondInfoStale = 30 * time.Minute
	// bondInfoReadTimeout bounds one read.
	bondInfoReadTimeout = 20 * time.Second
)

// bondInfoCache holds the last reading.
type bondInfoCache struct {
	read func(ctx context.Context) (jobs.SellerBonds, error)
	now  func() time.Time

	mu   sync.Mutex
	info *paywall.BondInfo
}

// get is the last reading, or nil if there is none or it's stale.
func (c *bondInfoCache) get() *paywall.BondInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.info == nil || c.now().Sub(time.Unix(c.info.AsOf, 0)) > bondInfoStale {
		return nil
	}
	return c.info
}

// refresh reads the chain once; a failed read keeps the last reading.
func (c *bondInfoCache) refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, bondInfoReadTimeout)
	defer cancel()
	b, err := c.read(ctx)
	if err != nil {
		return err
	}
	info := paywall.BondInfoOf(b, c.now().Unix())
	c.mu.Lock()
	c.info = info
	c.mu.Unlock()
	return nil
}

// run refreshes every bondInfoEvery until ctx ends, logging a change of
// state once rather than every failure.
func (c *bondInfoCache) run(ctx context.Context) {
	failing := false
	t := time.NewTicker(bondInfoEvery)
	defer t.Stop()
	for {
		err := c.refresh(ctx)
		if err != nil && !failing {
			log.Printf("paywall: --bond-info: couldn't read the payee's bonds: %v (the offers keep the last reading for up to %s)", err, bondInfoStale)
		}
		if err == nil && failing {
			log.Printf("paywall: --bond-info: reading the payee's bonds again")
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// payeeBonds reads payee's bonds and the takes against them from client.
func payeeBonds(client *wallet.Client, payee string) func(ctx context.Context) (jobs.SellerBonds, error) {
	return func(ctx context.Context) (jobs.SellerBonds, error) {
		escrows, err := client.EscrowsCreatedWithTerms(ctx, jobs.BondTermsPrefix, 1, jobs.ScanLimit)
		if err != nil {
			return jobs.SellerBonds{}, err
		}
		takes, err := client.BondTakes(ctx, 1, jobs.ScanLimit)
		if err != nil {
			return jobs.SellerBonds{}, err
		}
		all, err := jobs.SellerBondsFor(escrows, takes, []string{payee}, time.Now(), func(id uint64) (sdk.Coins, bool, error) {
			e, err := client.Escrow(ctx, id)
			if errors.Is(err, wallet.ErrEscrowNotFound) {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			return e.Amount, true, nil
		})
		if err != nil {
			return jobs.SellerBonds{}, err
		}
		return all[payee], nil
	}
}
