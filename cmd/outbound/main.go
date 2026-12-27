// cmd/outbound is the other half of Helicase: an unattended relayer that
// takes everything Aether sends onto another chain -- packets, the
// acknowledgements Aether wrote for that chain's packets, and timeouts
// for that chain's packets Aether never received -- keeping that chain's
// client of Aether fresh as it goes.
//
// It signs only on the other chain, with an ordinary key there (secp256k1
// on Noble or Osmosis); it reads Aether and never signs on it. Helicase,
// run by Aether's own validators, relays the opposite direction. Between
// them no relayer needs an Aether key once a path is open.
//
// It keeps no state of its own (package relayer/loop): every cycle it
// reads what's pending from both chains, so a restart or a second
// instance just picks up where things stand (a packet relayed twice is a
// no-op on the other chain). GET /healthz answers 200 while cycles
// succeed and the client isn't near expiry, 503 otherwise, with the
// details as JSON. cmd/inbound is the same loop in the other direction.
package main

import (
	"flag"
	"fmt"
	"github.com/whoyoujoshin/aether/relayer/dstplan"
	"github.com/whoyoujoshin/aether/relayer/guarded"
	"log"
	"os"
	"time"

	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/counterparty"
	"github.com/whoyoujoshin/aether/relayer"
	"github.com/whoyoujoshin/aether/relayer/loop"
	"github.com/whoyoujoshin/aether/wallet"
)

func main() {
	var (
		aetherRPC = flag.String("aether-rpc", "http://127.0.0.1:26657", "Aether RPC address (must index transactions)")

		cpartyRPC     = flag.String("cparty-rpc", "http://127.0.0.1:26557", "the other chain's RPC address (must index transactions)")
		cpartyGRPC    = flag.String("cparty-grpc", "127.0.0.1:9080", "the other chain's gRPC address, for account lookups and gas simulation")
		cpartyChainID = flag.String("cparty-chain-id", "counterparty", "the other chain's chain ID")
		cpartyHome    = flag.String("cparty-home", os.ExpandEnv("$HOME/.counterparty"), "keyring root dir for the other chain's key")
		cpartyKey     = flag.String("cparty-key", "relayer", "the key that signs on the other chain")
		cpartyBech32  = flag.String("cparty-bech32-prefix", counterparty.Bech32Prefix, "the other chain's address prefix, e.g. noble or osmo")
		cpartyGas     = flag.String("cparty-gas-prices", "", "gas prices on the other chain, e.g. 0.025uosmo; empty pays no fee (Noble waives it for relaying)")
		gasAdjustment = flag.Float64("gas-adjustment", 1.5, "multiplier on simulated gas")
		keyringBack   = flag.String("keyring-backend", "file", "keyring backend: file (encrypted, the default), os, or test (unencrypted; throwaway keys only)")
		passFile      = flag.String("keyring-passphrase-file", "", "file holding the file keyring's passphrase; same as "+wallet.KeyringPassphraseFileEnv+", which it overrides (use it where the environment can't be relied on, e.g. a Windows scheduled task)")

		clientID = flag.String("client-id", "07-tendermint-0", "the other chain's client of Aether")
		interval = flag.Duration("interval", 6*time.Second, "how often to look for work")
		maxWait  = flag.Duration("max-backoff", 10*time.Minute, "after failed cycles, wait up to this long between tries (the wait doubles from --interval with each failure in a row), so an expired client or a refusing RPC isn't hammered")
		refresh  = flag.Duration("refresh-after", time.Hour, "update the other chain's client of Aether at least this often, even with no packets: a transfer to Aether with a relative timeout (1,000 Aether blocks by default, ~1.5 h) counts from that client's latest height")
		maxMsgs  = flag.Int("max-msgs", 20, "most packets, acknowledgements and timeouts per transaction")
		maxGas   = flag.Uint64("max-gas", guarded.DefaultMaxGas, "most gas one transaction may be signed for: the gas limit, and so the fee, comes from the node's simulation, and nothing is signed above this")
		reserve  = flag.Int("fee-reserve-updates", 72, "keep this many client updates' fees back: once the signer's balance is down to that, only client updates are sent and packets wait (healthz then answers 503); 0 keeps nothing back")
		expiryAt = flag.Duration("expiry-warning", 24*time.Hour, "report unhealthy when the client expires sooner than this")
		listen   = flag.String("listen", "127.0.0.1:8095", "health endpoint address; empty disables it")
		once     = flag.Bool("once", false, "run one cycle and exit")
		copyTo   = flag.String("copy-key-to", "", "copy -cparty-key from -cparty-home's -keyring-backend keyring into an encrypted file keyring in this directory (its passphrase from "+wallet.KeyringPassphraseFileEnv+" or typed), check the address, and exit")
	)
	flag.Parse()
	if *passFile != "" {
		// KeyringInput reads the variable; wallet.NewKeyring then opens the
		// file keyring with it, never prompting on the console.
		if err := os.Setenv(wallet.KeyringPassphraseFileEnv, *passFile); err != nil {
			log.Fatalf("keyring: %v", err)
		}
	}
	if *copyTo != "" {
		copyKey(*cpartyBech32, *keyringBack, *cpartyHome, *cpartyKey, *copyTo)
		return
	}

	aetherEnc := app.MakeEncodingConfig()
	aether, err := relayer.NewReadOnlyChain("aether", *aetherRPC, "", aetherEnc.Codec, aetherEnc.TxConfig)
	if err != nil {
		log.Fatal(err)
	}
	cpartyEnc := counterparty.MakeEncodingConfig(*cpartyBech32)
	kin, err := wallet.KeyringInput(*keyringBack)
	if err != nil {
		log.Fatalf("keyring: %v", err)
	}
	kr, err := relayer.OpenCounterpartyKeyring(*keyringBack, *cpartyHome, kin, cpartyEnc.Codec)
	if err != nil {
		log.Fatalf("opening keyring: %v", err)
	}
	cparty, err := relayer.NewChain(*cpartyChainID, *cpartyRPC, *cpartyGRPC, *cpartyChainID, *cpartyBech32,
		cpartyEnc.Codec, cpartyEnc.TxConfig, kr, *cpartyKey, *cpartyGas)
	if err != nil {
		log.Fatal(err)
	}
	cparty.Factory = cparty.Factory.WithSimulateAndExecute(true).WithGasAdjustment(*gasAdjustment)
	// Every request to either node is bounded in time and in the size of
	// its answer.
	if err := guarded.Bound(aether, *aetherRPC, ""); err != nil {
		log.Fatal(err)
	}
	if err := guarded.Bound(cparty, *cpartyRPC, *cpartyGRPC); err != nil {
		log.Fatal(err)
	}
	log.Printf("relaying aether -> %s over %s as %s", *cpartyChainID, *clientID, cparty.FromAddrStr)

	r := &guarded.Runner{Src: aether, Dst: cparty, ClientID: *clientID, MaxMsgs: *maxMsgs, RefreshAfter: *refresh,
		MaxGas: *maxGas, ReserveUpdates: *reserve, Logf: log.Printf}
	r.PlanFunc = dstplan.For(r)
	dstplan.LogSends(r, log.Printf)
	loop.Run(loop.Config{Interval: *interval, MaxBackoff: *maxWait, ExpiryWarning: *expiryAt, Listen: *listen, Once: *once},
		func() (*guarded.Report, time.Time, error) { return cycle(r) })
}

// cycle relays what's pending once: up to --max-msgs packets,
// acknowledgements and timeouts in one transaction, behind a client
// update (guarded.Runner: a message the other chain refuses is set
// aside, and the client update goes out regardless).
func cycle(r *guarded.Runner) (*guarded.Report, time.Time, error) {
	rep, err := r.Cycle()
	if s := rep.Sent; s.Update || s.Packets+s.Acks+s.Timeouts > 0 {
		log.Printf("relayed onto %s at proof height %s: %d packets, %d acknowledgements, %d timeouts (client update: %v)",
			r.Dst.ChainID, s.ProofHeight, s.Packets, s.Acks, s.Timeouts, s.Update)
	}
	expiry, expErr := relayer.ClientExpiry(r.Dst, r.ClientID)
	if err == nil {
		err = expErr
	}
	return rep, expiry, err
}

// copyKey moves the relayer's key into an encrypted keyring
// (docs/SERVICE-KEYS.md step 6); outbound then runs with
// -keyring-backend file and -cparty-home dir.
func copyKey(bech32, backend, home, name, dir string) {
	cdc := counterparty.MakeEncodingConfig(bech32).Codec
	if dir == home && backend == keyring.BackendFile {
		log.Fatal("the destination is the source")
	}
	in, err := wallet.KeyringInput(backend)
	if err != nil {
		log.Fatalf("keyring: %v", err)
	}
	from, err := relayer.OpenCounterpartyKeyring(backend, home, in, cdc)
	if err != nil {
		log.Fatalf("opening %s: %v", home, err)
	}
	tin, err := wallet.KeyringInput(keyring.BackendFile)
	if err != nil {
		log.Fatalf("keyring: %v", err)
	}
	to, err := relayer.OpenCounterpartyKeyring(keyring.BackendFile, dir, tin, cdc)
	if err != nil {
		log.Fatalf("opening %s: %v", dir, err)
	}
	addr, err := relayer.CopyCounterpartyKey(name, from, to)
	if err != nil {
		log.Fatalf("%s: %v", name, err)
	}
	fmt.Printf("%s %s copied to the file keyring in %s\n", name, sdk.MustBech32ifyAddressBytes(bech32, addr), dir)
}
