// cmd/relayer drives the minimal, purpose-built relayer in package
// relayer against two real, independently-running processes: Aether
// and a counterparty. The "counterparty" encoding config (package
// counterparty) registers nothing but standard Cosmos SDK + ibc-go
// modules, so -cparty-* flags can point it at either the standalone
// test chain (cmd/counterpartyd, the default) or any real external
// standard Cosmos SDK chain (e.g. Osmosis: -cparty-bech32-prefix osmo
// plus its real rpc/grpc/chain-id). It is still not a general-purpose
// relayer beyond that -- see relayer/chain.go's package doc.
package main

import (
	"flag"
	"fmt"
	"github.com/whoyoujoshin/aether/relayer/dstplan"
	"github.com/whoyoujoshin/aether/relayer/guarded"
	"io"
	"log"
	"os"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec/address"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/counterparty"
	"github.com/whoyoujoshin/aether/crypto/ethsecp256k1"
	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/relayer"
	"github.com/whoyoujoshin/aether/wallet"
)

func main() {
	var (
		aetherRPC      = flag.String("aether-rpc", "http://127.0.0.1:26657", "Aether RPC address")
		aetherGRPC     = flag.String("aether-grpc", "127.0.0.1:9090", "Aether gRPC address")
		aetherChainID  = flag.String("aether-chain-id", "aether", "Aether chain ID")
		aetherHome     = flag.String("aether-home", os.ExpandEnv("$HOME/.aether"), "Aether keyring root dir")
		aetherKey      = flag.String("aether-key", "relayer", "Name of the relayer's key in Aether's keyring")
		aetherGasPrice = flag.String("aether-gas-prices", "", "Aether gas prices (e.g. 0.0001uaeth), empty if none required")

		cpartyRPC      = flag.String("cparty-rpc", "http://127.0.0.1:26557", "Counterparty RPC address")
		cpartyGRPC     = flag.String("cparty-grpc", "127.0.0.1:9080", "Counterparty gRPC address")
		cpartyChainID  = flag.String("cparty-chain-id", "counterparty", "Counterparty chain ID")
		cpartyHome     = flag.String("cparty-home", os.ExpandEnv("$HOME/.counterparty"), "Counterparty keyring root dir")
		cpartyKey      = flag.String("cparty-key", "relayer", "Name of the relayer's key in the counterparty's keyring")
		cpartyGasPrice = flag.String("cparty-gas-prices", "", "Counterparty gas prices, empty if none required")
		cpartyBech32   = flag.String("cparty-bech32-prefix", counterparty.Bech32Prefix, "Counterparty chain's bech32 address prefix (e.g. \"osmo\" for Osmosis) -- counterparty's own encoding config is entirely standard Cosmos SDK + ibc-go otherwise, so any standard external chain works by just changing this and the endpoints/chain-id above")

		aetherPassFile = flag.String("aether-keyring-passphrase-file", "", "file holding the Aether file keyring's passphrase (0600, one line); empty: "+wallet.KeyringPassphraseFileEnv+" if set, else typed")
		cpartyPassFile = flag.String("cparty-keyring-passphrase-file", "", "file holding the counterparty file keyring's passphrase (0600, one line); empty: "+wallet.KeyringPassphraseFileEnv+" if set, else typed")
		keyringBackend = flag.String("keyring-backend", "file", "keyring backend for both chains: file (encrypted, the default), os, or test (unencrypted; throwaway keys only)")
		showAddresses  = flag.Bool("show-addresses", false, "print the relayer's address on each chain, to fund them, and exit without connecting")
		send           = flag.String("send", "", "instead of opening a path: send this amount (e.g. 1000000erc20:0x0C38... or 1000inj, or an ibc/... voucher of AETH to send it home) from the counterparty key over -send-channel and exit. Relaying it is left to whatever relays onto Aether (cmd/inbound, Helicase, or -relay-onto-aether); needs no Aether connection")
		sendChannel    = flag.String("send-channel", "", "with -send: the counterparty's channel to Aether, e.g. channel-123")
		sendTo         = flag.String("send-to", "", "with -send: the Aether address to receive it; with it no Aether keyring is opened. Empty means -aether-key's address, read from the Aether keyring")
		sendTimeout    = flag.Duration("send-timeout", time.Hour, "with -send: refund the transfer if it isn't received on Aether within this long")
		updateClient   = flag.String("update-client", "", "instead of opening a path: bring this Aether client of the counterparty (e.g. 07-tendermint-2) up to the counterparty's tip, signing each update with -aether-key, and exit. Steps through intermediate heights when the counterparty's validators have changed too much for one jump. Needs no counterparty key; -cparty-grpc and -cparty-key are unused")
		updateSteps    = flag.Int("update-max-steps", 30, "with -update-client: most updates to send")
		relayOnto      = flag.String("relay-onto-aether", "", "instead of opening a path: relay everything pending from the counterparty onto Aether over this Aether client of it (e.g. 07-tendermint-0) -- a client update, then packets, acknowledgements and timeouts, each with its proof -- signed with -aether-key as an ordinary transaction, then exit. What Helicase does, from any machine with a funded Aether key, whoever proposes the blocks. Needs no counterparty key; -cparty-grpc and -cparty-key are unused")
		relayDryRun    = flag.Bool("relay-dry-run", false, "with -relay-onto-aether: say what would be relayed, and sign and send nothing")
		relayMaxMsgs   = flag.Int("relay-max-msgs", 60, "with -relay-onto-aether: most packets, acknowledgements and timeouts per transaction")
		preflightOnly  = flag.Bool("preflight", false, "instead of opening a path: read both chains and report whether the path can be opened (the right chain IDs, caught up, history kept, transactions indexed, IBC clients and transfers allowed on the counterparty, its gas price, and any path to it Aether already has), then exit; signs nothing and opens no keyring. Exits 1 if any check fails")
		newCpartyKey   = flag.Bool("new-cparty-key", false, "instead of opening a path: make -cparty-key in -cparty-home's -keyring-backend keyring (refusing one that exists), print its address and exit. Its words are never shown: back up the keyring directory, which is encrypted")
		cpartyKeyAlgo  = flag.String("cparty-key-algo", "secp256k1", "with -new-cparty-key: secp256k1 (coin type 118: Osmosis and most Cosmos chains) or eth_secp256k1 (coin type 60: Injective)")
	)
	flag.Parse()

	if *preflightOnly {
		runPreflight(*aetherRPC, *aetherChainID, *cpartyRPC, *cpartyGRPC, *cpartyChainID, *cpartyBech32)
		return
	}
	if *newCpartyKey {
		cpartyIn, err := keyringInput(*keyringBackend, *cpartyPassFile)
		if err != nil {
			log.Fatalf("counterparty keyring: %v", err)
		}
		cpartyEnc := counterparty.MakeEncodingConfig(*cpartyBech32)
		kr, err := relayer.OpenCounterpartyKeyring(*keyringBackend, *cpartyHome, cpartyIn, cpartyEnc.Codec)
		if err != nil {
			log.Fatalf("opening counterparty keyring: %v", err)
		}
		if _, err := newCounterpartyKey(kr, *cpartyKey, *cpartyKeyAlgo); err != nil {
			log.Fatalf("new-cparty-key: %v", err)
		}
		printAddress("counterparty", kr, *cpartyKey, *cpartyBech32)
		return
	}

	if *send != "" && *sendTo != "" {
		// Signed on the counterparty only: no Aether keyring or connection.
		if _, err := checkSendArgs(*send, *sendChannel, *sendTo); err != nil {
			log.Fatal(err)
		}
		sendToAether(connectCounterparty(*keyringBackend, *cpartyPassFile, *cpartyHome, *cpartyBech32,
			*cpartyRPC, *cpartyGRPC, *cpartyChainID, *cpartyKey, *cpartyGasPrice), *send, *sendChannel, *sendTo, *sendTimeout)
		return
	}

	aetherEnc := app.MakeEncodingConfig()
	aetherIn, err := keyringInput(*keyringBackend, *aetherPassFile)
	if err != nil {
		log.Fatalf("aether keyring: %v", err)
	}
	aetherKr, err := wallet.NewKeyring("aetherd", *keyringBackend, *aetherHome, aetherIn, aetherEnc.Codec, func(o *keyring.Options) {
		o.SupportedAlgos = append(o.SupportedAlgos, mldsa.Algo)
	})
	if err != nil {
		log.Fatalf("opening aether keyring: %v", err)
	}

	cpartyEnc := counterparty.MakeEncodingConfig(*cpartyBech32)
	if *relayOnto != "" {
		relayOntoAether(aetherKr, aetherEnc, cpartyEnc, *aetherRPC, *aetherGRPC, *aetherChainID, *aetherKey, *aetherGasPrice,
			*cpartyRPC, *cpartyChainID, *relayOnto, *relayMaxMsgs, *relayDryRun)
		return
	}
	if *updateClient != "" {
		updateClientOnAether(aetherKr, aetherEnc, cpartyEnc, *aetherRPC, *aetherGRPC, *aetherChainID, *aetherKey, *aetherGasPrice,
			*cpartyRPC, *cpartyChainID, *updateClient, *updateSteps)
		return
	}
	cpartyIn, err := keyringInput(*keyringBackend, *cpartyPassFile)
	if err != nil {
		log.Fatalf("counterparty keyring: %v", err)
	}
	cpartyKr, err := relayer.OpenCounterpartyKeyring(*keyringBackend, *cpartyHome, cpartyIn, cpartyEnc.Codec)
	if err != nil {
		log.Fatalf("opening counterparty keyring: %v", err)
	}
	if *showAddresses {
		printAddress("aether", aetherKr, *aetherKey, app.Bech32MainPrefix)
		printAddress("counterparty", cpartyKr, *cpartyKey, *cpartyBech32)
		return
	}

	aether, err := relayer.NewChain("aether", *aetherRPC, *aetherGRPC, *aetherChainID, app.Bech32MainPrefix,
		aetherEnc.Codec, aetherEnc.TxConfig, aetherKr, *aetherKey, *aetherGasPrice)
	if err != nil {
		log.Fatalf("connecting to aether: %v", err)
	}
	cparty, err := relayer.NewChain("counterparty", *cpartyRPC, *cpartyGRPC, *cpartyChainID, *cpartyBech32,
		cpartyEnc.Codec, cpartyEnc.TxConfig, cpartyKr, *cpartyKey, *cpartyGasPrice)
	if err != nil {
		log.Fatalf("connecting to counterparty: %v", err)
	}
	if *send != "" {
		sendToAether(cparty, *send, *sendChannel, aether.FromAddrStr, *sendTimeout)
		return
	}

	aetherHeight, err := aether.LatestHeight()
	if err != nil {
		log.Fatalf("aether: %v", err)
	}
	cpartyHeight, err := cparty.LatestHeight()
	if err != nil {
		log.Fatalf("counterparty: %v", err)
	}
	fmt.Printf("aether tip: %d\ncounterparty tip: %d\n", aetherHeight, cpartyHeight)

	aetherUnbonding, err := relayer.AetherUnbondingPeriod(aether)
	if err != nil {
		log.Fatalf("querying aether's unbonding-period analog: %v", err)
	}
	fmt.Printf("aether unbonding period (bond cooldown x measured block time): %s\n", aetherUnbonding)

	cpartyUnbonding, err := relayer.StakingUnbondingPeriod(cparty)
	if err != nil {
		log.Fatalf("querying counterparty's staking unbonding period: %v", err)
	}
	fmt.Printf("counterparty unbonding period: %s\n", cpartyUnbonding)

	// A 07-tendermint client on the counterparty tracking Aether's
	// consensus state must trust Aether within Aether's own real
	// bond-cooldown window.
	clientOnCparty, err := relayer.CreateClient(aether, cparty, aetherUnbonding)
	if err != nil {
		log.Fatalf("creating client for aether on counterparty: %v", err)
	}
	fmt.Printf("created client %s on counterparty, tracking aether\n", clientOnCparty)

	// And symmetrically, a client on Aether tracking the counterparty
	// must trust it within the counterparty's real staking unbonding
	// period.
	clientOnAether, err := relayer.CreateClient(cparty, aether, cpartyUnbonding)
	if err != nil {
		log.Fatalf("creating client for counterparty on aether: %v", err)
	}
	fmt.Printf("created client %s on aether, tracking counterparty\n", clientOnAether)

	connAether, connCparty, err := relayer.OpenConnection(aether, cparty, clientOnAether, clientOnCparty)
	if err != nil {
		log.Fatalf("connection handshake: %v", err)
	}
	for _, side := range []struct {
		chain *relayer.Chain
		conn  string
	}{{aether, connAether}, {cparty, connCparty}} {
		state, err := relayer.ConnectionState(side.chain, side.conn)
		if err != nil {
			log.Fatalf("querying %s connection %s: %v", side.chain.Name, side.conn, err)
		}
		fmt.Printf("connection %s on %s: %s\n", side.conn, side.chain.Name, state)
	}

	chanAether, chanCparty, err := relayer.OpenTransferChannel(aether, cparty, clientOnAether, clientOnCparty, connAether, connCparty)
	if err != nil {
		log.Fatalf("channel handshake: %v", err)
	}
	for _, side := range []struct {
		chain *relayer.Chain
		ch    string
	}{{aether, chanAether}, {cparty, chanCparty}} {
		state, err := relayer.ChannelState(side.chain, transfertypes.PortID, side.ch)
		if err != nil {
			log.Fatalf("querying %s channel %s: %v", side.chain.Name, side.ch, err)
		}
		fmt.Printf("channel %s/%s on %s: %s\n", transfertypes.PortID, side.ch, side.chain.Name, state)
	}

	// Round trip: native uaeth out to the counterparty (escrowed on
	// Aether, minted as an IBC voucher there), then the voucher back
	// (burned there, unescrowed on Aether).
	amount := math.NewInt(12_345)
	voucher := transfertypes.ParseDenomTrace(transfertypes.GetPrefixedDenom(transfertypes.PortID, chanCparty, "uaeth")).IBCDenom()
	escrow, err := address.NewBech32Codec(app.Bech32MainPrefix).BytesToString(transfertypes.GetEscrowAddress(transfertypes.PortID, chanAether))
	if err != nil {
		log.Fatal(err)
	}

	packet, err := relayer.Transfer(aether, chanAether, sdk.NewCoin("uaeth", amount), cparty.FromAddrStr)
	if err != nil {
		log.Fatalf("transfer aether -> counterparty: %v", err)
	}
	fmt.Printf("sent packet %d: %s uaeth aether -> counterparty\n", packet.Sequence, amount)
	if err := relayer.RelayPacket(aether, cparty, clientOnAether, clientOnCparty, packet); err != nil {
		log.Fatalf("relaying packet %d: %v", packet.Sequence, err)
	}
	expect(aether, escrow, "uaeth", amount, "aether transfer escrow")
	expect(cparty, cparty.FromAddrStr, voucher, amount, "counterparty voucher ("+voucher+")")

	packet, err = relayer.Transfer(cparty, chanCparty, sdk.NewCoin(voucher, amount), aether.FromAddrStr)
	if err != nil {
		log.Fatalf("transfer counterparty -> aether: %v", err)
	}
	fmt.Printf("sent packet %d: %s voucher counterparty -> aether\n", packet.Sequence, amount)
	if err := relayer.RelayPacket(cparty, aether, clientOnCparty, clientOnAether, packet); err != nil {
		log.Fatalf("relaying packet %d: %v", packet.Sequence, err)
	}
	expect(aether, escrow, "uaeth", math.ZeroInt(), "aether transfer escrow")
	expect(cparty, cparty.FromAddrStr, voucher, math.ZeroInt(), "counterparty voucher")
	fmt.Println("round trip complete")
}

func expect(c *relayer.Chain, addr, denom string, want math.Int, what string) {
	got, err := relayer.Balance(c, addr, denom)
	if err != nil {
		log.Fatal(err)
	}
	if !got.Amount.Equal(want) {
		log.Fatalf("%s: got %s, want %s%s", what, got, want, denom)
	}
	fmt.Printf("  %s on %s: %s  ok\n", what, c.Name, got)
}

// printAddress prints key name's address in kr, in prefix's bech32.
func printAddress(chain string, kr keyring.Keyring, name, prefix string) {
	record, err := kr.Key(name)
	if err != nil {
		log.Fatalf("%s key %q: %v", chain, name, err)
	}
	addr, err := record.GetAddress()
	if err != nil {
		log.Fatalf("%s key %q: %v", chain, name, err)
	}
	s, err := address.NewBech32Codec(prefix).BytesToString(addr)
	if err != nil {
		log.Fatalf("%s key %q: %v", chain, name, err)
	}
	fmt.Printf("%s relayer: %s (%s key %q)\n", chain, s, record.PubKey.TypeUrl, name)
	if pk, err := record.GetPubKey(); err == nil && pk.Type() == ethsecp256k1.KeyType {
		fmt.Printf("%s relayer, Ethereum form: 0x%x\n", chain, addr.Bytes())
	}
}

// connectCounterparty opens the counterparty keyring and connects to it,
// signing with key.
func connectCounterparty(backend, passFile, home, bech32Prefix, rpc, grpc, chainID, key, gasPrices string) *relayer.Chain {
	in, err := keyringInput(backend, passFile)
	if err != nil {
		log.Fatalf("counterparty keyring: %v", err)
	}
	enc := counterparty.MakeEncodingConfig(bech32Prefix)
	kr, err := relayer.OpenCounterpartyKeyring(backend, home, in, enc.Codec)
	if err != nil {
		log.Fatalf("opening counterparty keyring: %v", err)
	}
	c, err := relayer.NewChain("counterparty", rpc, grpc, chainID, bech32Prefix, enc.Codec, enc.TxConfig, kr, key, gasPrices)
	if err != nil {
		log.Fatalf("connecting to counterparty: %v", err)
	}
	return c
}

// checkSendArgs refuses a -send that can't be what was meant: no channel,
// an amount that doesn't read back exactly, or a receiver that isn't an
// Aether address (Aether would refuse the packet, and the coins come back
// only after the refund is relayed).
func checkSendArgs(amount, channel, receiver string) (sdk.Coin, error) {
	if channel == "" {
		return sdk.Coin{}, fmt.Errorf("-send needs -send-channel")
	}
	coin, err := sdk.ParseCoinNormalized(amount)
	if err != nil {
		return sdk.Coin{}, fmt.Errorf("-send %q: %v", amount, err)
	}
	if coin.String() != amount || !coin.IsPositive() {
		return sdk.Coin{}, fmt.Errorf("-send %q reads as %s; give a positive amount and the denom exactly, with no spaces or decimals", amount, coin)
	}
	if _, err := address.NewBech32Codec(app.Bech32MainPrefix).StringToBytes(receiver); err != nil {
		return sdk.Coin{}, fmt.Errorf("-send-to %q is not an Aether address: %v", receiver, err)
	}
	return coin, nil
}

// sendToAether sends amount from cparty's key to receiver on Aether over
// channel, and prints the packet. It doesn't relay it.
func sendToAether(cparty *relayer.Chain, amount, channel, receiver string, timeout time.Duration) {
	coin, err := checkSendArgs(amount, channel, receiver)
	if err != nil {
		log.Fatal(err)
	}
	packet, err := relayer.TransferWithTimeout(cparty, channel, coin, receiver, timeout)
	if err != nil {
		log.Fatalf("send: %v", err)
	}
	fmt.Printf("sent packet %d over %s/%s: %s from %s to %s, timing out in %s; whatever relays onto Aether (cmd/inbound, Helicase or -relay-onto-aether) delivers it\n",
		packet.Sequence, transfertypes.PortID, channel, coin, cparty.FromAddrStr, receiver, timeout)
}

// updateClientOnAether is -update-client: one Aether client of the
// counterparty brought up to date from any machine, by any funded Aether
// key, reading the counterparty over RPC only.
func updateClientOnAether(aetherKr keyring.Keyring, aetherEnc app.EncodingConfig, cpartyEnc counterparty.EncodingConfig, aetherRPC, aetherGRPC, aetherChainID, aetherKey, aetherGas,
	cpartyRPC, cpartyChainID, clientID string, maxSteps int) {
	aether, err := relayer.NewChain("aether", aetherRPC, aetherGRPC, aetherChainID, app.Bech32MainPrefix,
		aetherEnc.Codec, aetherEnc.TxConfig, aetherKr, aetherKey, aetherGas)
	if err != nil {
		log.Fatalf("connecting to aether: %v", err)
	}
	cparty, err := relayer.NewReadOnlyChain("counterparty", cpartyRPC, cpartyChainID, cpartyEnc.Codec, cpartyEnc.TxConfig)
	if err != nil {
		log.Fatalf("connecting to counterparty: %v", err)
	}
	fmt.Printf("updating %s on aether, signed by %s\n", clientID, aether.FromAddrStr)
	err = relayer.UpdateClientToTip(cparty, aether, clientID, maxSteps, func(from, to uint64) {
		fmt.Printf("  %s: %d -> %d\n", clientID, from, to)
	})
	if err != nil {
		log.Fatalf("update-client: %v", err)
	}
	fmt.Printf("%s is at the counterparty's tip\n", clientID)
}

// relayOntoAether is -relay-onto-aether: one pass of what Helicase does,
// relayer.Plan from the counterparty onto Aether, sent as an ordinary
// transaction signed by any funded Aether key. Helicase's relay
// transactions reach a block only when a node running it proposes; this
// doesn't depend on who proposes. It repeats while there is more than
// fits in one transaction, then exits.
func relayOntoAether(aetherKr keyring.Keyring, aetherEnc app.EncodingConfig, cpartyEnc counterparty.EncodingConfig, aetherRPC, aetherGRPC, aetherChainID, aetherKey, aetherGas,
	cpartyRPC, cpartyChainID, clientID string, maxMsgs int, dryRun bool) {
	aether, err := relayer.NewChain("aether", aetherRPC, aetherGRPC, aetherChainID, app.Bech32MainPrefix,
		aetherEnc.Codec, aetherEnc.TxConfig, aetherKr, aetherKey, aetherGas)
	if err != nil {
		log.Fatalf("connecting to aether: %v", err)
	}
	cparty, err := relayer.NewReadOnlyChain("counterparty", cpartyRPC, cpartyChainID, cpartyEnc.Codec, cpartyEnc.TxConfig)
	if err != nil {
		log.Fatalf("connecting to counterparty: %v", err)
	}
	for round := 1; round <= 10; round++ {
		plan, err := dstplan.Plan(cparty, aether, clientID, aether.FromAddrStr, guarded.PlanOptions{MaxMsgs: maxMsgs})
		if err != nil {
			log.Fatalf("relay-onto-aether: %v", err)
		}
		for _, s := range plan.Skipped {
			fmt.Printf("left out: %s: %s\n", s.Item, s.Reason)
		}
		if plan.Packets+plan.Acks+plan.Timeouts == 0 {
			fmt.Printf("nothing pending from the counterparty onto aether over %s (aether tip %d)\n", clientID, plan.DstTip)
			return
		}
		fmt.Printf("pending over %s at proof height %s: %d packets, %d acknowledgements, %d timeouts (client update first: %v)\n",
			clientID, plan.ProofHeight, plan.Packets, plan.Acks, plan.Timeouts, plan.Update)
		if dryRun {
			fmt.Println("dry run: nothing signed or sent")
			return
		}
		if _, err := guarded.Send(aether, 0, plan.Msgs...); err != nil {
			log.Fatalf("relay-onto-aether: %v", err)
		}
		fmt.Printf("relayed in one transaction signed by %s\n", aether.FromAddrStr)
		if plan.Packets+plan.Acks+plan.Timeouts < maxMsgs {
			return
		}
	}
}

// keyringInput is where a keyring's passphrase comes from: the file given,
// else the file AETHER_KEYRING_PASSPHRASE_FILE names, else the console.
// The two keyrings can have different passphrases, so each has its flag.
func keyringInput(backend, passFile string) (io.Reader, error) {
	if passFile != "" {
		return wallet.KeyringInputFile(backend, passFile)
	}
	return wallet.KeyringInput(backend)
}
