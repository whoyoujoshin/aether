package x402

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"sync"
	"time"

	"cosmossdk.io/math"
)

// RunUptoSettler collects accrued upto vouchers until ctx ends.
func (e *UptoEngine) RunUptoSettler(ctx context.Context) {
	if e.Collector == nil || e.Store == nil {
		return
	}
	every := e.SettleEvery
	if every <= 0 {
		every = time.Duration(UptoDefaultSettleEvery) * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		e.SettleAll()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

var uptoSettleMu sync.Mutex

// SettleAll makes one collection pass over every payer with something
// to collect.
func (e *UptoEngine) SettleAll() {
	if e.Collector == nil || e.Store == nil {
		return
	}
	accounts, err := e.Store.Collectable()
	if err != nil {
		log.Printf("x402 upto: listing accounts: %v", err)
		return
	}
	for _, a := range accounts {
		if err := e.settleOne(a); err != nil {
			log.Printf("x402 upto: collecting from %s: %v", a, err)
		}
	}
}

func newUptoCollectionID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (e *UptoEngine) settleOne(account string) error {
	uptoSettleMu.Lock()
	defer uptoSettleMu.Unlock()
	c, ok, err := e.Store.OpenCollection(account, newUptoCollectionID(), e.now())
	if err != nil || !ok {
		return err
	}
	if c.Status == uptoCollectReserved {
		amt, parsed := math.NewIntFromString(c.Amount)
		if !parsed {
			return fmt.Errorf("unreadable collection amount %q", c.Amount)
		}
		bz, seq, err := e.Collector.SignCollect(account, amt, uptoMemoPrefix+c.ID)
		if err != nil {
			return fmt.Errorf("signing collection %s: %w", c.ID, err)
		}
		c.TxBytes, c.Sequence, c.TxHash = bz, seq, TxHash(bz)
		c.Status = uptoCollectPending
		if err := e.Store.SaveCollection(c); err != nil {
			return err
		}
	}
	status, lg, err := e.Collector.Submit(c.TxBytes, c.Sequence)
	if err != nil {
		return err
	}
	switch status {
	case UptoCollectConfirmed:
		return e.Store.CloseCollection(account, true)
	case UptoCollectPending:
		return nil
	case UptoCollectFailed:
		log.Printf("x402 upto: collecting %s from %s failed: %s", c.Amount, account, lg)
		return e.Store.CloseCollection(account, false)
	default:
		return fmt.Errorf("unexpected collection state %q", status)
	}
}

// UptoMemoPrefix starts a batch settlement's memo: x402-upto:<id>.
const UptoMemoPrefix = uptoMemoPrefix
