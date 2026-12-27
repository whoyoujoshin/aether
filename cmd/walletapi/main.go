// cmd/walletapi/main.go
//
// A local-only HTTP JSON API wrapping the wallet library (wallet/),
// for a locally-running desktop wallet frontend ("Aether Pay
// Desktop"). Deliberately NOT meant to be exposed publicly or serve
// multiple untrusted users -- it holds a real local keyring and signs
// on the caller's behalf, which is only appropriate because the
// server and the person using it are the same, trusted machine.
// Defaults to aether-1's public node for chain queries/broadcasts, while
// signing always happens with keys that never leave this machine.
package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/wallet"
)

func init() {
	app.SetAddressPrefixes()
}

var (
	keyringDir     string
	keyringBackend string
	grpcEndpoint   string
	rpcEndpoint    string
	chainID        string
	port           string
	// assets are the tokens this wallet names: AETH, and USDC once
	// --usdc-channel or --usdc-path is set.
	assets, _ = wallet.NewAssets("")
)

func defaultHomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".aether"
	}
	return filepath.Join(home, ".aether")
}

func newWallet() (*wallet.Wallet, error) {
	return openWallet()
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	if errors.Is(err, errLocked) {
		writeJSON(w, http.StatusLocked, map[string]any{"error": err.Error(), "locked": true})
		return
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// TokenHeader carries the per-launch secret every request must present.
const TokenHeader = "X-Wallet-Token"

// apiToken is that secret. This server signs with the keys on this
// machine, and any web page the user visits can send requests to
// localhost: without the token -- which only the wallet window is
// given -- such a page could spend from, or grant away, the account.
var apiToken string

// maxRequestBody caps every request body (64 KiB).
const maxRequestBody = 64 << 10

// withCORS lets the wallet page (a file: URL, so a cross-origin caller)
// call the API, and refuses any request without the token or addressed
// to another host name (DNS rebinding).
func withCORS(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, "+TokenHeader)
		if !localHost(r.Host) {
			writeError(w, http.StatusForbidden, fmt.Errorf("this API only answers requests to localhost:%s", port))
			return
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(TokenHeader)), []byte(apiToken)) != 1 {
			writeError(w, http.StatusUnauthorized, fmt.Errorf("missing or wrong %s: open the wallet page with the ?token= this server printed at startup", TokenHeader))
			return
		}
		// No request this API takes comes near this; a bigger body is
		// refused while it is read instead of filling memory.
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		h(w, r)
	}
}

func localHost(host string) bool {
	return host == "localhost:"+port || host == "127.0.0.1:"+port || host == "[::1]:"+port
}

// GET /api/account?name=mywallet
func handleAccount(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("missing 'name' query parameter"))
		return
	}

	wal, err := readWallet() // a read: not use for the auto-lock
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	account, err := wal.GetAccount(name)
	if err != nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("account %q not found: %w", name, err))
		return
	}

	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer client.Close()

	balance, err := client.GetBalance(account.Address)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to fetch balance: %w", nodeError(err)))
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"name":    account.Name,
		"address": account.Address,
		"balance": balance.AmountOf("uaeth").String(),
	})
}

// GET /api/accounts
func handleAccounts(w http.ResponseWriter, r *http.Request) {
	wal, err := readWallet() // a read: not use for the auto-lock
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	accounts, err := wal.ListAccounts()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, accounts)
}

type sendRequest struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Amount string `json:"amount"` // base units of denom, as a plain integer string
	// Denom is what to send: "" or "uaeth" for AETH, or the denom of
	// another asset this wallet knows (USDC). Anything else is refused,
	// so a lookalike token is never sent by mistake.
	Denom string `json:"denom,omitempty"`
}

// sendDenom is the denom a send request names, if this wallet knows it.
func sendDenom(d string) (string, error) {
	if d == "" {
		return wallet.BaseDenom, nil
	}
	if _, ok := assets.ByDenom(d); !ok {
		return "", fmt.Errorf("unknown asset %q: this wallet sends %s", d, assetNames())
	}
	return d, nil
}

func assetNames() string {
	var names []string
	for _, a := range assets.List() {
		names = append(names, a.Symbol)
	}
	return strings.Join(names, " and ")
}

// parseUaeth reads a positive whole number of uaeth, strictly in base
// 10. math.NewIntFromString guesses the base from the prefix, so
// "010" would be octal 8 and "0x10" hex 16.
func parseUaeth(s string) (math.Int, error) { return wallet.ParseUaeth(s) }

// POST /api/send
func handleSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
		return
	}

	var req sendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	wal, err := newWallet()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	fromAccount, err := wal.GetAccount(req.From)
	if err != nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("sender account %q not found: %w", req.From, err))
		return
	}

	denom, err := sendDenom(req.Denom)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	amountInt, err := parseUaeth(req.Amount)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	amount := sdk.NewCoins(sdk.NewCoin(denom, amountInt))
	// BuildAndSignSendTx panics on a malformed address.
	to, err := sdk.AccAddressFromBech32(req.To)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid recipient address %q: %w", req.To, err))
		return
	}
	if err := signableRecipient(to); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer client.Close()

	accountNumber, sequence, err := client.GetAccountInfo(fromAccount.Address)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("failed to fetch sender account info: %w", err))
		return
	}

	feeDenom := wallet.BaseDenom
	if len(amount) == 1 {
		feeDenom = amount[0].Denom
	}
	fees, err := client.Fee(r.Context(), wallet.AutoFees, 400_000, feeDenom)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	signed, err := wal.BuildAndSignSendTx(req.From, fromAccount.Address, req.To, amount, wallet.TxParams{
		ChainID:       chainID,
		AccountNumber: accountNumber,
		Sequence:      sequence,
		GasLimit:      400_000,
		Fees:          fees,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("failed to build/sign transaction: %w", err))
		return
	}

	result, err := client.BroadcastTx(signed)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("failed to broadcast: %w", err))
		return
	}

	if result.Code != 0 {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": false,
			"code":    result.Code,
			"message": result.RawLog,
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"tx_hash": result.TxHash,
	})
}

// signableRecipient refuses a 20-byte address: the kind a secp256k1 key
// (Keplr, Leap) makes, which no Aether key can sign for, so what's sent
// there could never move. From app.RecipientGuardHeight the chain
// refuses it in the block, after the fee is paid; this refuses it before
// signing. Every Aether account's address is 32 bytes (ML-DSA-44).
func signableRecipient(to sdk.AccAddress) error {
	if len(to) == 20 {
		return fmt.Errorf("%s is a 20-byte address, the kind a Keplr or Leap (secp256k1) key makes: no Aether key can sign for it, so anything sent there could never be moved. Aether accounts' addresses are longer (32 bytes); ask the recipient for the address from Aether Pay or aetherd", to)
	}
	return nil
}

// GET /api/history?address=aether1...&limit=20
func handleHistory(w http.ResponseWriter, r *http.Request) {
	address := r.URL.Query().Get("address")
	if address == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("missing 'address' query parameter"))
		return
	}

	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer client.Close()

	txs, err := client.GetTransactionHistory(address, 20)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("failed to fetch history: %w", nodeError(err)))
		return
	}

	writeJSON(w, http.StatusOK, txs)
}

func main() {
	flag.StringVar(&keyringDir, "keyring-dir", defaultHomeDir(), "keyring storage directory")
	flag.StringVar(&keyringBackend, "keyring-backend", "file", `keyring backend (file|test|os); "file" (the default, and what the desktop app runs) is encrypted, its password typed into the wallet window; aether-1 refuses "test"`)
	flag.StringVar(&grpcEndpoint, "grpc", wallet.DefaultNetwork.GRPC, "node gRPC endpoint (defaults to aether-1's public node, over TLS)")
	flag.StringVar(&rpcEndpoint, "rpc", wallet.DefaultNetwork.RPC, "node RPC endpoint (defaults to aether-1's public node, over TLS)")
	flag.StringVar(&chainID, "chain-id", wallet.DefaultNetwork.ChainID, "chain ID (given alone, a devnet's: then nothing else is filled in)")
	flag.StringVar(&explorerURL, "explorer", mainnetExplorer, "explorer whose /api/mine/work the Mine tab mines on (one cached read for every miner); empty: read the work from --grpc")
	flag.StringVar(&openerURL, "opener", "", "the account opener's /request URL (cmd/faucet --opener), which opens a new account so its first mining find can land; defaults to the network's; empty with --chain-id: none")
	flag.StringVar(&osmosisChannel, "osmosis-channel", "", "this chain's transfer channel to Osmosis, for Send → Osmosis; defaults to mainnet's (none until the path is opened)")
	registerOsmosisFlags()
	flag.StringVar(&osmosisPrefix, "osmosis-prefix", "osmo", "the bech32 prefix an Osmosis send's recipient must have (another only for a devnet's counterparty chain)")
	flag.StringVar(&port, "port", "8090", "local HTTP port to listen on")
	flag.StringVar(&legacyKeyringDir, "legacy-keyring-dir", "", "another test keyring (e.g. the CLI's ~/.aether) whose keys can be brought over one at a time; empty: none")
	// Shows and sends that USDC. The desktop app can set it through the
	// environment instead.
	usdc := wallet.USDCFlags(flag.CommandLine, wallet.USDCSetting{
		Channel:   os.Getenv("AETHER_USDC_CHANNEL"),
		Path:      os.Getenv("AETHER_USDC_PATH"),
		BaseDenom: os.Getenv("AETHER_USDC_BASE_DENOM"),
		Issuer:    os.Getenv("AETHER_USDC_ISSUER"),
	})
	netName := flag.String("network", "", `"mainnet" (the default when --chain-id isn't given): its chain, public node, explorer and USDC unless given; it needs the encrypted keyring`)
	flag.DurationVar(&lockAfter, "lock-after", 15*time.Minute, "with the encrypted keyring, forget its password after this long unused (0: never; a running miner counts as use)")
	flag.Parse()
	if *netName == "" && !flagGiven(flag.CommandLine, "chain-id") {
		*netName = wallet.DefaultNetwork.Name
	}
	if err := applyNetwork(flag.CommandLine, *netName, usdc); err != nil {
		log.Fatal(err)
	}
	var err error
	if assets, err = wallet.NewAssetsFor(*usdc); err != nil {
		log.Fatal(err)
	}

	// The desktop app passes a fresh token in the environment (not the
	// command line, which other local users can read).
	apiToken = os.Getenv("AETHER_WALLET_TOKEN")
	if apiToken == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			log.Fatal(err)
		}
		apiToken = hex.EncodeToString(b)
		log.Printf("open web/aether-pay-desktop.html?token=%s in a browser to use this wallet", apiToken)
	}

	http.HandleFunc("/api/account", withCORS(handleAccount))
	http.HandleFunc("/api/accounts", withCORS(handleAccounts))
	http.HandleFunc("/api/accounts/create", withCORS(handleCreateAccount))
	http.HandleFunc("/api/accounts/recover", withCORS(handleRecoverAccount))
	http.HandleFunc("/api/accounts/bring-over", withCORS(handleBringOverAccount))
	http.HandleFunc("/api/accounts/open", withCORS(handleOpenAccount))
	http.HandleFunc("/api/legacy-accounts", withCORS(handleLegacyAccounts))
	http.HandleFunc("/api/balance", withCORS(handleBalance))
	http.HandleFunc("/api/chain", withCORS(handleChain))
	http.HandleFunc("/api/version", withCORS(handleVersion))
	http.HandleFunc("/api/send", withCORS(handleSend))
	http.HandleFunc("/api/history", withCORS(handleHistory))
	http.HandleFunc("/api/ibc/send", withCORS(handleIBCSend))
	http.HandleFunc("/api/ibc/status", withCORS(handleIBCStatus))
	http.HandleFunc("/api/osmosis", withCORS(handleOsmosis))
	http.HandleFunc("/api/osmosis/create", withCORS(handleOsmosisCreate))
	http.HandleFunc("/api/osmosis/recover", withCORS(handleOsmosisRecover))
	http.HandleFunc("/api/osmosis/quote", withCORS(handleOsmosisQuote))
	http.HandleFunc("/api/osmosis/buy", withCORS(handleOsmosisBuy))
	http.HandleFunc("/api/osmosis/buy/status", withCORS(handleOsmosisBuyStatus))
	http.HandleFunc("/api/osmosis/send-home", withCORS(handleOsmosisSendHome))
	http.HandleFunc("/api/osmosis/sell", withCORS(handleOsmosisSell))
	http.HandleFunc("/api/osmosis/withdraw", withCORS(handleOsmosisWithdraw))
	http.HandleFunc("/api/grants", withCORS(handleGrants))
	http.HandleFunc("/api/grants/revoke", withCORS(handleRevokeGrant))
	http.HandleFunc("/api/accountauth", withCORS(handleAccountAuth))
	http.HandleFunc("/api/accountauth/session-key", withCORS(handleRegisterSessionKey))
	http.HandleFunc("/api/accountauth/guardian-threshold", withCORS(handleRegisterGuardianThreshold))
	http.HandleFunc("/api/accountauth/revoke", withCORS(handleRevokeAuthenticator))
	http.HandleFunc("/api/accountauth/exec", withCORS(handleExecAuthenticated))
	http.HandleFunc("/api/mine/start", withCORS(handleMineStart))
	http.HandleFunc("/api/mine/stop", withCORS(handleMineStop))
	http.HandleFunc("/api/mine/status", withCORS(handleMineStatus))
	http.HandleFunc("/api/keyring", withCORS(handleKeyring))
	http.HandleFunc("/api/keyring/unlock", withCORS(handleUnlock))
	http.HandleFunc("/api/keyring/migrate", withCORS(handleMigrate))
	http.HandleFunc("/api/keyring/remove-unencrypted", withCORS(handleRemoveUnencrypted))
	http.HandleFunc("/api/keyring/activity", withCORS(handleActivity))
	http.HandleFunc("/api/keyring/lock", withCORS(handleLock))
	http.HandleFunc("/api/keyring/lock-after", withCORS(handleLockAfter))
	http.HandleFunc("/api/keyring/change-password", withCORS(handleChangePassword))
	http.HandleFunc("/api/network", withCORS(handleNetwork))
	http.HandleFunc("/api/location", withCORS(handleLocation))

	addr := "localhost:" + port
	log.Printf("Aether wallet API listening on %s (chain %s via gRPC %s)", addr, chainID, grpcEndpoint)
	log.Fatal(http.ListenAndServe(addr, nil))
}
