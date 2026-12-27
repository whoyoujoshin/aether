// cmd/inbound is the unattended relayer onto Aether: it takes everything
// another chain sends to Aether -- packets, the acknowledgements that
// chain wrote for Aether's packets, and timeouts for Aether's packets it
// never received -- and delivers them to Aether, keeping Aether's client
// of that chain fresh as it goes.
//
// Helicase does the same from inside a validator, but its relay
// transactions reach a block only when that validator proposes. When the
// validator running Helicase is out of the set, nothing relays onto
// Aether: transfers to Aether wait, refunds of Aether's own transfers
// wait, and Aether's client of the other chain is left to expire (after
// which only governance can revive it). cmd/inbound signs an ordinary
// transaction with any funded Aether key, so it works whoever proposes.
// Run it next to cmd/outbound (the opposite direction) and keep Helicase
// too: a packet relayed by both is a no-op the second time.
//
// It signs only on Aether, with an ML-DSA key in an encrypted file
// keyring; it reads the other chain and never signs there. Like
// cmd/outbound it keeps no state (package relayer/loop), backs off after
// failures, and answers GET /healthz with 200 while cycles succeed and
// the client isn't near expiry, 503 otherwise.
package main

import (
	"errors"
	"flag"
	"fmt"
	"github.com/whoyoujoshin/aether/relayer/dstplan"
	"github.com/whoyoujoshin/aether/relayer/guarded"
	"log"
	"os"
	"time"

	"github.com/cosmos/cosmos-sdk/crypto/keyring"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/counterparty"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/relayer"
	"github.com/whoyoujoshin/aether/relayer/loop"
	"github.com/whoyoujoshin/aether/wallet"
)

func main() {
	var (
		aetherRPC     = flag.String("aether-rpc", "http://127.0.0.1:26657", "Aether RPC address")
		aetherGRPC    = flag.String("aether-grpc", "127.0.0.1:9090", "Aether gRPC address, for account lookups")
		aetherChainID = flag.String("aether-chain-id", "aether-1", "Aether's chain ID")
		aetherHome    = flag.String("aether-home", os.ExpandEnv("$HOME/.aether"), "keyring root dir for the Aether key")
		aetherKey     = flag.String("aether-key", "relayer", "the Aether key that signs relay transactions (any funded account)")
		aetherGas     = flag.String("aether-gas-prices", "0.0001uaeth", "gas prices on Aether (aether-1's minimum is 0.0001uaeth)")
		keyringBack   = flag.String("keyring-backend", "file", "keyring backend: file (encrypted, the default), os, or test (unencrypted; throwaway keys only)")
		passFile      = flag.String("keyring-passphrase-file", "", "file holding the file keyring's passphrase; same as "+wallet.KeyringPassphraseFileEnv+", which it overrides")

		cpartyRPC     = flag.String("cparty-rpc", "http://127.0.0.1:26557", "the other chain's RPC address (must index transactions)")
		cpartyChainID = flag.String("cparty-chain-id", "counterparty", "the other chain's chain ID")
		cpartyBech32  = flag.String("cparty-bech32-prefix", counterparty.Bech32Prefix, "the other chain's address prefix, e.g. osmo")

		clientID = flag.String("client-id", "07-tendermint-0", "Aether's client of the other chain")
		interval = flag.Duration("interval", 10*time.Second, "how often to look for work")
		maxWait  = flag.Duration("max-backoff", 10*time.Minute, "after failed cycles, wait up to this long between tries (the wait doubles from --interval with each failure in a row)")
		refresh  = flag.Duration("refresh-after", time.Hour, "update Aether's client of the other chain at least this often, even with no packets, so it never nears expiry")
		maxMsgs  = flag.Int("max-msgs", 20, "most packets, acknowledgements and timeouts per transaction")
		maxGas   = flag.Uint64("max-gas", guarded.DefaultMaxGas, "most gas one transaction may be signed for: the gas limit, and so the fee, comes from the node's simulation, and nothing is signed above this")
		reserve  = flag.Int("fee-reserve-updates", 72, "keep this many client updates' fees back: once the signer's balance is down to that, only client updates are sent and packets wait (healthz then answers 503); 0 keeps nothing back")
		gasAdj   = flag.Float64("gas-adjustment", 1.3, "multiplier on simulated gas: each transaction's gas is simulated first, so a large client update or a full batch never runs out")
		expiryAt = flag.Duration("expiry-warning", 24*time.Hour, "report unhealthy when the client expires sooner than this")
		listen   = flag.String("listen", "127.0.0.1:8096", "health endpoint address; empty disables it")
		once     = flag.Bool("once", false, "run one cycle and exit")
	)
	flag.Parse()
	if *passFile != "" {
		if err := os.Setenv(wallet.KeyringPassphraseFileEnv, *passFile); err != nil {
			log.Fatalf("keyring: %v", err)
		}
	}

	aetherEnc := app.MakeEncodingConfig()
	kin, err := wallet.KeyringInput(*keyringBack)
	if err != nil {
		log.Fatalf("keyring: %v", err)
	}
	kr, err := wallet.NewKeyring("aetherd", *keyringBack, *aetherHome, kin, aetherEnc.Codec, func(o *keyring.Options) {
		o.SupportedAlgos = append(o.SupportedAlgos, mldsa.Algo)
	})
	if err != nil {
		log.Fatalf("opening keyring: %v", err)
	}
	aether, err := relayer.NewChain("aether", *aetherRPC, *aetherGRPC, *aetherChainID, app.Bech32MainPrefix,
		aetherEnc.Codec, aetherEnc.TxConfig, kr, *aetherKey, *aetherGas)
	if err != nil {
		log.Fatalf("connecting to aether: %v", err)
	}
	// Simulate every transaction's gas. A fixed limit (relayer.NewChain's
	// 2,000,000) held a client update and 20 packets with 9% to spare on a
	// one-validator devnet; a client update of a chain with ~150
	// validators is far larger, and a transaction that runs out of gas
	// fails in its block, fee paid, and the next cycle tries the same.
	aether.Factory = aether.Factory.WithSimulateAndExecute(true).WithGasAdjustment(*gasAdj)
	cpartyEnc := counterparty.MakeEncodingConfig(*cpartyBech32)
	cparty, err := relayer.NewReadOnlyChain(*cpartyChainID, *cpartyRPC, *cpartyChainID, cpartyEnc.Codec, cpartyEnc.TxConfig)
	if err != nil {
		log.Fatalf("connecting to %s: %v", *cpartyChainID, err)
	}
	// Every request to either node is bounded in time and in the size of
	// its answer.
	if err := guarded.Bound(aether, *aetherRPC, *aetherGRPC); err != nil {
		log.Fatalf("connecting to aether: %v", err)
	}
	if err := guarded.Bound(cparty, *cpartyRPC, ""); err != nil {
		log.Fatalf("connecting to %s: %v", *cpartyChainID, err)
	}
	log.Printf("relaying %s -> aether over %s as %s", *cpartyChainID, *clientID, aether.FromAddrStr)

	r := &guarded.Runner{Src: cparty, Dst: aether, ClientID: *clientID, MaxMsgs: *maxMsgs, RefreshAfter: *refresh,
		MaxGas: *maxGas, ReserveUpdates: *reserve, Logf: log.Printf}
	r.PlanFunc = dstplan.For(r)
	dstplan.LogSends(r, log.Printf)
	loop.Run(loop.Config{Interval: *interval, MaxBackoff: *maxWait, ExpiryWarning: *expiryAt, Listen: *listen, Once: *once},
		func() (*guarded.Report, time.Time, error) { return cycle(r) })
}

// cycle relays what's pending once: up to maxMsgs packets,
// acknowledgements and timeouts in one Aether transaction, behind a
// client update.
// stalledAfter: with Aether's newest block older than this, no client
// update can land (a client refuses a header more than 10 minutes past
// the chain's own time), so a cycle reads nothing from the other chain.
const stalledAfter = 5 * time.Minute

// errAetherStalled is a cycle skipped because Aether has stopped.
var errAetherStalled = errors.New("aether has made no new block")

func cycle(r *guarded.Runner) (*guarded.Report, time.Time, error) {
	aether := r.Dst
	// While Aether is halted every update would fail ("header from the
	// future"), after reading headers and validator sets from the other
	// chain's RPC: on 2026-12-12, 2.5 hours of that got the relayer's
	// validator-set reads refused by publicnode (403), which also serves
	// cmd/outbound. Ask Aether first and wait without touching the other
	// chain.
	if t, err := aether.LatestBlockTime(); err == nil && time.Since(t) > stalledAfter {
		expiry, _ := relayer.ClientExpiry(aether, r.ClientID)
		return nil, expiry, fmt.Errorf("%w since %s; not reading the other chain until it does", errAetherStalled, t.UTC().Format(time.RFC3339))
	}
	rep, err := r.Cycle()
	if s := rep.Sent; s.Update || s.Packets+s.Acks+s.Timeouts > 0 {
		log.Printf("relayed onto aether at proof height %s: %d packets, %d acknowledgements, %d timeouts (client update: %v)",
			s.ProofHeight, s.Packets, s.Acks, s.Timeouts, s.Update)
	}
	expiry, expErr := relayer.ClientExpiry(aether, r.ClientID)
	if err == nil {
		err = expErr
	}
	return rep, expiry, err
}
