// Package store is the indexer's durable backend. The indexer core talks
// only to Store, so a Postgres implementation can be added later without
// changing the syncer or the HTTP API.
package store

import (
	"context"
	"time"
)

// Store is the persistence the syncer writes and the API reads.
type Store interface {
	Close() error
	Ping(ctx context.Context) error

	SyncState(ctx context.Context) (SyncState, error)
	// ApplyBlock writes one fully extracted block and advances the cursor
	// in a single transaction. Replaying a height already stored is a no-op.
	ApplyBlock(ctx context.Context, block IndexedBlock) error

	Stats(ctx context.Context) (Stats, error)
	Payments(ctx context.Context, q PaymentQuery) (PaymentPage, error)
	JobHistory(ctx context.Context, jobID string) ([]JobEvent, error)
	Bonds(ctx context.Context, seller string) ([]Bond, error)
	DailyRollups(ctx context.Context, fromDay, toDay string, limit int) ([]DailyRollup, error)
	Directory(ctx context.Context, limit int) ([]DirectoryEvent, error)

	LookupEscrow(ctx context.Context, id uint64) (payer, payee, terms, status string, amount int64, ok bool, err error)
	LookupBond(ctx context.Context, seller string, escrowID uint64) (Bond, bool, error)
}

// SyncState is the crash-safe cursor: the last height fully committed.
type SyncState struct {
	ChainID   string    `json:"chain_id"`
	Height    int64     `json:"height"`
	UpdatedAt time.Time `json:"updated_at"`
}

// IndexedBlock is everything extracted from one chain height.
type IndexedBlock struct {
	ChainID   string
	Block     Block
	Txs       []Tx
	Payments  []Payment
	Escrows   []EscrowEvent
	Bonds     []BondUpdate
	Directory []DirectoryEvent
	Jobs      []JobEvent
}

// Block is one indexed header.
type Block struct {
	Height   int64     `json:"height"`
	Hash     string    `json:"hash"`
	Time     time.Time `json:"time"`
	NumTxs   int       `json:"num_txs"`
	Proposer string    `json:"proposer,omitempty"`
}

// Tx is one transaction in a block, successful or not.
type Tx struct {
	Hash     string `json:"hash"`
	Height   int64  `json:"height"`
	Index    int    `json:"index"`
	Code     uint32 `json:"code"`
	Memo     string `json:"memo,omitempty"`
	MsgType  string `json:"msg_type,omitempty"`
	FeePayer string `json:"fee_payer,omitempty"`
}

// Payment is one x402 (or x402-shaped) uaeth transfer.
type Payment struct {
	TxHash      string    `json:"tx_hash"`
	Height      int64     `json:"height"`
	Timestamp   time.Time `json:"timestamp"`
	Payer       string    `json:"payer"`
	Payee       string    `json:"payee"`
	AmountUaeth int64     `json:"amount_uaeth"`
	Memo        string    `json:"memo"`
	Scheme      string    `json:"scheme"`
}

// EscrowEvent is one escrow or job-board action tied to a job when known.
type EscrowEvent struct {
	JobID       string    `json:"job_id,omitempty"`
	EscrowID    uint64    `json:"escrow_id,omitempty"`
	EventType   string    `json:"event_type"`
	Actor       string    `json:"actor,omitempty"`
	Payee       string    `json:"payee,omitempty"`
	AmountUaeth int64     `json:"amount_uaeth"`
	Height      int64     `json:"height"`
	TxHash      string    `json:"tx_hash,omitempty"`
	Terms       string    `json:"terms,omitempty"`
	Timestamp   time.Time `json:"timestamp"`
}

// BondUpdate is the seller-bond row after applying one event.
type BondUpdate struct {
	Seller        string `json:"seller"`
	EscrowID      uint64 `json:"escrow_id"`
	BondUaeth     int64  `json:"bond_uaeth"`
	Status        string `json:"status"`
	UpdatedHeight int64  `json:"updated_height"`
}

// Bond is a seller's bond as stored.
type Bond struct {
	Seller        string `json:"seller"`
	EscrowID      uint64 `json:"escrow_id"`
	BondUaeth     int64  `json:"bond_uaeth"`
	Status        string `json:"status"`
	UpdatedHeight int64  `json:"updated_height"`
}

// JobEvent is one step in a job's history (board memo or escrow).
type JobEvent struct {
	JobID       string    `json:"job_id"`
	EventType   string    `json:"event_type"`
	Actor       string    `json:"actor,omitempty"`
	AmountUaeth int64     `json:"amount_uaeth"`
	Height      int64     `json:"height"`
	TxHash      string    `json:"tx_hash,omitempty"`
	Memo        string    `json:"memo,omitempty"`
	Timestamp   time.Time `json:"timestamp"`
}

// DirectoryEvent is a service announcement or delist.
type DirectoryEvent struct {
	Kind      string    `json:"kind"`
	Announcer string    `json:"announcer"`
	URL       string    `json:"url"`
	Height    int64     `json:"height"`
	TxHash    string    `json:"tx_hash"`
	Timestamp time.Time `json:"timestamp"`
}

// DailyRollup is one UTC day's totals.
type DailyRollup struct {
	Day                string `json:"day"`
	Blocks             int64  `json:"blocks"`
	Transactions       int64  `json:"transactions"`
	Payments           int64  `json:"payments"`
	PaymentVolumeUaeth int64  `json:"payment_volume_uaeth"`
	JobsPosted         int64  `json:"jobs_posted"`
	JobsHired          int64  `json:"jobs_hired"`
	BondsOpened        int64  `json:"bonds_opened"`
	DirectoryAnnounces int64  `json:"directory_announces"`
}

// Stats is the chain-wide totals the API reports.
type Stats struct {
	ChainID            string `json:"chain_id"`
	IndexedHeight      int64  `json:"indexed_height"`
	Blocks             int64  `json:"blocks"`
	Transactions       int64  `json:"transactions"`
	Payments           int64  `json:"payments"`
	PaymentVolumeUaeth int64  `json:"payment_volume_uaeth"`
	JobsPosted         int64  `json:"jobs_posted"`
	JobsHired          int64  `json:"jobs_hired"`
	OpenBonds          int64  `json:"open_bonds"`
	DirectoryListed    int64  `json:"directory_listed"`
}

// PaymentQuery filters /v1/payments.
type PaymentQuery struct {
	Payer  string
	Payee  string
	Since  int64 // inclusive height; 0 = no lower bound
	Until  int64 // inclusive height; 0 = no upper bound
	Limit  int
	Offset int
}

// PaymentPage is one page of payments, newest first.
type PaymentPage struct {
	Payments []Payment `json:"payments"`
	Limit    int       `json:"limit"`
	Offset   int       `json:"offset"`
	More     bool      `json:"more"`
}
