package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/paywall"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x402"
)

// `paywall preflight` checks a seller's setup from the outside, before
// `paywall list`: the public URL, the 402 it answers, the manifest the
// directory reads, the payee's account, both offers and the free /help
// path. It only reads. It opens a keyring, if given one, to learn the
// payee's address and for nothing else; it signs no transaction, sends
// nothing, pays nothing and settles nothing. (With --cdp-key-file it asks
// Coinbase's GET /supported, as `paywall check-cdp-key` does: a request
// authorized by the key that moves no money.)
//
//	paywall preflight --url https://api.example.com/weather --key payee --keyring-backend file --keyring-dir ./payee-key

const (
	pfPass = "PASS"
	pfWarn = "WARN"
	pfFail = "FAIL"
)

// pfCheck is one line of the report.
type pfCheck struct {
	Check  string `json:"check"`
	Status string `json:"status"` // PASS, WARN or FAIL
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// pfReport is what --json prints.
type pfReport struct {
	URL     string    `json:"url"`
	ChainID string    `json:"chainId"`
	OK      bool      `json:"ok"` // no FAIL
	Checks  []pfCheck `json:"checks"`
}

func (r *pfReport) add(check, status, detail, fix string) {
	r.Checks = append(r.Checks, pfCheck{Check: check, Status: status, Detail: detail, Fix: fix})
}

func (r *pfReport) count(status string) (n int) {
	for _, c := range r.Checks {
		if c.Status == status {
			n++
		}
	}
	return n
}

// chainReader is the little preflight asks a node: all of it queries.
// *wallet.Client is one.
type chainReader interface {
	GetAccountInfo(address string) (accountNumber, sequence uint64, err error)
	GetBalance(address string) (sdk.Coins, error)
	Fee(ctx context.Context, s wallet.FeeSetting, gas uint64, denom string) (sdk.Coins, error)
}

// preflight is one run's input.
type preflight struct {
	URL          string
	ChainID      string
	AllowPrivate bool   // devnets: a local or http URL
	Announcer    string // --key's address; "" without a key
	CDPKeyFile   string
	Facilitator  string // where the CDP key is tried

	HTTP     *http.Client      // reaches the seller's server
	Fetch    directory.Fetcher // reads the manifest, as `paywall list` and the directory do
	Chain    chainReader       // nil: ChainErr says why
	ChainErr error
	CDPHTTP  *http.Client
	Fees     wallet.FeeSetting
	GRPCName string // for messages
}

const pfChainTimeout = 20 * time.Second

func (p *preflight) run(ctx context.Context) *pfReport {
	rep := &pfReport{URL: p.URL, ChainID: p.ChainID}
	defer func() { rep.OK = rep.count(pfFail) == 0 }()

	// 1. The URL, and what an unpaid request gets.
	u, err := directory.NormalizeURL(p.URL)
	if err != nil {
		rep.add("url", pfFail, err.Error(), "Pass the paywall's --public-url, e.g. https://api.example.com/weather.")
		return rep
	}
	rep.URL = u
	switch {
	case strings.HasPrefix(u, "https://"):
		rep.add("url", pfPass, u, "")
	case p.AllowPrivate:
		rep.add("url", pfWarn, u+" is not HTTPS (allowed by --allow-private, for devnets)", "On aether-1, serve it over public HTTPS: put the paywall behind Caddy, nginx or a Cloudflare tunnel.")
	default:
		rep.add("url", pfFail, u+" is not HTTPS", "Serve it over public HTTPS (Caddy, nginx or a Cloudflare tunnel in front of the paywall) and pass that URL.")
	}
	body, header := p.checkUnpaid(ctx, rep, u)

	// 2. The manifest, by the directory's own code.
	manifest := p.checkManifest(ctx, rep, u)

	// 3. The payee.
	payee := p.Announcer
	if manifest != nil {
		payee = manifest.PayTo
	}
	p.checkPayee(ctx, rep, payee)

	// 4 and 5. The offers.
	p.checkAethOffer(rep, manifest, body, header)
	p.checkBaseOffer(rep, manifest, header)

	// 6. A free /help.
	p.checkHelp(ctx, rep, u)

	// 7. What can't be seen from outside.
	rep.add("settlement-claims", pfWarn, "preflight can't see the server's flags",
		"Every paywall paid to the same address needs the same --settlement-claims <dir> (each with its own --name), or one payment can buy a response from each. See \"Settlement claims\" in docs/SELL.md.")
	return rep
}

func (p *preflight) get(ctx context.Context, url string) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	resp, err := p.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	bz, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	return resp, bz, nil
}

func reachFix(err error) string {
	if errors.Is(err, directory.ErrPrivateAddress) {
		return "The host resolves to a local or private address, which the directory never reads. Use the public address (or --allow-private on a devnet)."
	}
	return "Start the paywall and check it is reachable from the internet at that URL (DNS, firewall, the reverse proxy in front of it)."
}

// checkUnpaid asks for the paid route without paying. It returns the
// 402's body and its PAYMENT-REQUIRED header, each nil if absent or
// unreadable.
func (p *preflight) checkUnpaid(ctx context.Context, rep *pfReport, u string) (*paywall.PaymentRequired, *x402.PaymentRequired) {
	resp, bz, err := p.get(ctx, u)
	if err != nil {
		rep.add("unpaid-request", pfFail, fmt.Sprintf("GET %s: %v", u, err), reachFix(err))
		return nil, nil
	}
	switch {
	case resp.StatusCode == http.StatusPaymentRequired:
	case resp.StatusCode == http.StatusOK:
		rep.add("unpaid-request", pfFail, "an unpaid request got HTTP 200: the route is served for free",
			"The URL must reach the paywall, not your API directly, and --free must not cover the paid path.")
		return nil, nil
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		rep.add("unpaid-request", pfFail, fmt.Sprintf("HTTP %d, a redirect to %q: the directory and buyers don't follow redirects", resp.StatusCode, resp.Header.Get("Location")),
			"Pass (and list) the final URL.")
		return nil, nil
	default:
		rep.add("unpaid-request", pfFail, fmt.Sprintf("an unpaid request got HTTP %d, not 402", resp.StatusCode),
			"The URL must reach the paywall's root: check the reverse proxy's route and the paywall's --listen.")
		return nil, nil
	}
	var body *paywall.PaymentRequired
	var b paywall.PaymentRequired
	if json.Unmarshal(bz, &b) == nil && len(b.Accepts) > 0 {
		body = &b
	}
	raw := resp.Header.Get(paywall.HeaderPaymentRequired)
	if raw == "" {
		rep.add("unpaid-request", pfWarn, "HTTP 402, but no "+paywall.HeaderPaymentRequired+" header: standard x402 v2 clients can't pay here",
			"Start the paywall without --exact=false (it sends the header whenever the exact scheme or USDC on Base is offered).")
		return body, nil
	}
	var h x402.PaymentRequired
	if err := paywall.DecodeHeader(raw, &h); err != nil {
		rep.add("unpaid-request", pfFail, "HTTP 402, but its "+paywall.HeaderPaymentRequired+" header doesn't parse (base64 of JSON): "+err.Error(),
			"Something between the buyer and the paywall rewrites the header: let the reverse proxy pass response headers through unchanged.")
		return body, nil
	}
	if h.X402Version != x402.Version || len(h.Accepts) == 0 {
		rep.add("unpaid-request", pfFail, fmt.Sprintf("HTTP 402, but its %s header is x402Version %d with %d offers (want version %d and at least one)", paywall.HeaderPaymentRequired, h.X402Version, len(h.Accepts), x402.Version),
			"Run a current `paywall` from the release archive.")
		return body, nil
	}
	rep.add("unpaid-request", pfPass, fmt.Sprintf("HTTP 402 with a v%d %s header, %d offer(s)", h.X402Version, paywall.HeaderPaymentRequired, len(h.Accepts)), "")
	if h.Resource != nil && h.Resource.URL != "" {
		if got := strings.TrimRight(h.Resource.URL, "/"); got != u {
			rep.add("resource-url", pfWarn, fmt.Sprintf("the 402 names its resource as %s, not %s", h.Resource.URL, u),
				"Start the paywall with --public-url "+u+" (a reverse proxy that strips the path hides it from the paywall). Catalogs such as Coinbase's Bazaar list the URL the 402 names.")
		}
	}
	return body, &h
}

// checkManifest reads the manifest and checks it with directory.Verify,
// exactly as `paywall list` does before sending and as every directory
// does before showing a listing.
func (p *preflight) checkManifest(ctx context.Context, rep *pfReport, u string) *paywall.Manifest {
	fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	m, err := p.Fetch(fctx, u)
	cancel()
	if err != nil {
		fix := "The paywall serves it itself: the reverse proxy must pass " + u + paywall.ManifestPath + " through to the paywall. Start the paywall first, reachable at that URL."
		if errors.Is(err, directory.ErrPrivateAddress) {
			fix = reachFix(err)
		}
		rep.add("manifest", pfFail, fmt.Sprintf("can't read %s%s: %v", u, paywall.ManifestPath, err), fix)
		return nil
	}
	announcer := p.Announcer
	if announcer == "" {
		announcer = m.PayTo // no key to compare with: check the rest
	}
	if err := directory.Verify(directory.Announcement{URL: u, Announcer: announcer}, m, p.ChainID); err != nil {
		fix := fmt.Sprintf("The paywall's --chain-id must be %s and its --price an amount in AETH or USDC.", p.ChainID)
		if p.Announcer != "" && m.PayTo != p.Announcer {
			fix = fmt.Sprintf("The manifest pays %s, but --key is %s. Only the payee's own key can list a service: start the paywall with --pay-to %s, or list with the key of %s.", m.PayTo, p.Announcer, p.Announcer, m.PayTo)
		}
		rep.add("manifest", pfFail, "the directory wouldn't list it: "+err.Error(), fix)
		return m
	}
	detail := fmt.Sprintf("%q, paid to %s, %s %s a request", m.Name, m.PayTo, m.Price, m.Denom())
	switch {
	case p.Announcer == "":
		detail += " (payee not compared with a key: pass --key and its keyring to check it is yours)"
	default:
		detail += " (--key's own account)"
	}
	if strings.TrimSpace(m.Name) == "" || strings.TrimSpace(m.Description) == "" {
		rep.add("manifest", pfWarn, detail+"; it has no name or no description",
			"Give the paywall --name and --description: they are what agents read in the directory.")
		return m
	}
	rep.add("manifest", pfPass, detail, "")
	return m
}

// onChain runs one node query under a deadline (the wallet client's
// queries take none).
func onChain[T any](f func() (T, error)) (T, error) {
	type res struct {
		v   T
		err error
	}
	ch := make(chan res, 1)
	go func() {
		v, err := f()
		ch <- res{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-time.After(pfChainTimeout):
		var zero T
		return zero, fmt.Errorf("no answer in %s", pfChainTimeout)
	}
}

// checkPayee: the address is one the chain can pay, its account exists,
// and it holds enough to list.
func (p *preflight) checkPayee(ctx context.Context, rep *pfReport, payee string) {
	const noPayee = "not checked: no manifest to read the payee from, and no --key"
	if payee == "" {
		rep.add("payee-address", pfWarn, noPayee, "")
		rep.add("payee-account", pfWarn, noPayee, "")
		rep.add("payee-balance", pfWarn, noPayee, "")
		return
	}
	newKey := "Make the payee with `aetherd keys add payee --keyring-backend file --keyring-dir ./payee-key` and start the paywall with --pay-to <its address>."
	addr, err := sdk.AccAddressFromBech32(payee)
	switch {
	case err != nil:
		rep.add("payee-address", pfFail, fmt.Sprintf("%q is not an aether1… address: %v", payee, err), newKey)
	case len(addr) == 20:
		rep.add("payee-address", pfFail, payee+" is a 20-byte address, the kind an Ethereum-style or other Cosmos wallet makes: aether-1 refuses every payment to it",
			"Aether accounts are post-quantum (ML-DSA-44) with 32-byte addresses. "+newKey)
	case len(addr) != 32:
		rep.add("payee-address", pfFail, fmt.Sprintf("%s is a %d-byte address; an Aether (ML-DSA-44) account's is 32 bytes", payee, len(addr)), newKey)
	default:
		rep.add("payee-address", pfPass, payee+" (32 bytes, ML-DSA-44)", "")
	}
	if err != nil || len(addr) != 32 {
		const bad = "not checked: the payee address is unusable"
		rep.add("payee-account", pfWarn, bad, "")
		rep.add("payee-balance", pfWarn, bad, "")
		return
	}
	if p.Chain == nil {
		detail := fmt.Sprintf("can't reach the node at %s: %v", p.GRPCName, p.ChainErr)
		fix := "Pass a node's gRPC endpoint with --grpc (aether-1's public one is " + wallet.DefaultNetwork.GRPC + ")."
		rep.add("payee-account", pfFail, detail, fix)
		rep.add("payee-balance", pfWarn, "not checked: no node", "")
		return
	}
	_, err = onChain(func() (struct{}, error) {
		_, _, err := p.Chain.GetAccountInfo(payee)
		return struct{}{}, err
	})
	switch {
	case status.Code(err) == codes.NotFound:
		rep.add("payee-account", pfFail, payee+" has no account on "+p.ChainID+" yet: nothing was ever sent to it",
			"Run `wallet open-account "+payee+"`: the account opener sends 0.001 AETH, once, to an address the chain has never seen.")
		rep.add("payee-balance", pfWarn, "not checked: no account", "")
		return
	case err != nil:
		rep.add("payee-account", pfFail, fmt.Sprintf("the node at %s didn't answer for the account: %v", p.GRPCName, err),
			"Check --grpc and --chain-id name a reachable "+p.ChainID+" node, then run preflight again.")
		rep.add("payee-balance", pfWarn, "not checked: no answer from the node", "")
		return
	}
	rep.add("payee-account", pfPass, "the account exists on "+p.ChainID, "")

	// What `paywall list` sends and pays: AnnounceAmount uaeth, and the fee
	// for listGas at the node's minimum price (or --gas-price and --tip).
	need := sdk.NewCoins(sdk.NewCoin(wallet.BaseDenom, math.NewInt(directory.AnnounceAmount)))
	fctx, cancel := context.WithTimeout(ctx, pfChainTimeout)
	fee, err := p.Chain.Fee(fctx, p.Fees, listGas, wallet.BaseDenom)
	cancel()
	if err != nil {
		rep.add("payee-balance", pfWarn, fmt.Sprintf("can't work out the listing's fee: %v", err), "Run preflight again; `paywall list` asks the node the same.")
		return
	}
	need = need.Add(fee...)
	bal, err := onChain(func() (sdk.Coins, error) { return p.Chain.GetBalance(payee) })
	if err != nil {
		rep.add("payee-balance", pfWarn, fmt.Sprintf("the node didn't answer for the balance: %v", err), "Run preflight again.")
		return
	}
	cost := fmt.Sprintf("%d uaeth plus a fee of %s for %d gas", directory.AnnounceAmount, coinsOrNone(fee), listGas)
	if !bal.IsAllGTE(need) {
		rep.add("payee-balance", pfFail, fmt.Sprintf("holds %s; a listing costs %s", coinsOrNone(bal), cost),
			"Send the payee a little AETH from an account you hold (0.001 AETH pays for about 24 listings). The opener won't: it answers account_exists for an address that already has an account.")
		return
	}
	rep.add("payee-balance", pfPass, fmt.Sprintf("holds %s uaeth; a listing costs %s", bal.AmountOf(wallet.BaseDenom), cost), "")
}

func coinsOrNone(c sdk.Coins) string {
	if c.IsZero() {
		return "nothing"
	}
	return c.String()
}

// checkAethOffer: what the 402 offers on Aether agrees with the manifest
// the directory lists: the same payee, network and price.
func (p *preflight) checkAethOffer(rep *pfReport, m *paywall.Manifest, body *paywall.PaymentRequired, header *x402.PaymentRequired) {
	if m == nil {
		rep.add("aeth-offer", pfWarn, "not checked: no manifest to compare the 402's offers with", "")
		return
	}
	if _, err := wallet.ParseUaeth(m.Price); err != nil { // as directory.Verify
		rep.add("aeth-offer", pfFail, fmt.Sprintf("the manifest's price %q doesn't parse: %v", m.Price, err), `Give the paywall a price with its unit, e.g. --price "0.001 AETH".`)
		return
	}
	if body == nil {
		rep.add("aeth-offer", pfWarn, "not checked: no readable 402 body from the paid route", "")
		return
	}
	var problems []string
	differ := func(offer, field, got, want string) {
		if got != want {
			problems = append(problems, fmt.Sprintf("the %s offer's %s is %q, the manifest's %q", offer, field, got, want))
		}
	}
	var memo *paywall.PaymentRequirements
	for i := range body.Accepts {
		if body.Accepts[i].Scheme == paywall.Scheme {
			memo = &body.Accepts[i]
		}
	}
	if memo == nil {
		problems = append(problems, "the 402's body has no "+paywall.Scheme+" offer")
	} else {
		differ(paywall.Scheme, "payTo", memo.PayTo, m.PayTo)
		differ(paywall.Scheme, "network", memo.Network, m.Network)
		differ(paywall.Scheme, "amount", memo.MaxAmountRequired, m.Price)
		differ(paywall.Scheme, "asset", memo.Asset, m.Denom())
		if memo.Extra.Memo == "" {
			problems = append(problems, "the "+paywall.Scheme+" offer names no extra.memo: this paywall predates the invoice-hash memo (GHSA-pvjr-prhw-f4xf)")
		}
	}
	exactSeen := false
	if header != nil {
		for _, a := range header.Accepts {
			if a.Scheme != x402.SchemeExact || !strings.HasPrefix(a.Network, "cosmos:") {
				continue
			}
			exactSeen = true
			differ("exact", "payTo", a.PayTo, m.PayTo)
			differ("exact", "network", a.Network, x402.Network(m.Network))
			differ("exact", "amount", a.Amount, m.Price)
			differ("exact", "asset", a.Asset, m.Denom())
		}
	}
	if len(problems) > 0 {
		rep.add("aeth-offer", pfFail, strings.Join(problems, "; "),
			"The URL and its manifest must be answered by the same, current paywall: check the reverse proxy sends both to it, and run `paywall` from the latest release.")
		return
	}
	price := m.Price + " " + m.Denom()
	if m.PriceAmount != "" && m.Symbol != "" {
		price = m.PriceAmount + " " + m.Symbol
	}
	if !exactSeen {
		rep.add("aeth-offer", pfWarn, price+" by "+paywall.Scheme+" to the payee; no x402 exact offer on "+x402.Network(m.Network),
			"Start the paywall without --exact=false so standard x402 clients can pay in AETH too.")
		return
	}
	rep.add("aeth-offer", pfPass, price+" to the payee, by "+paywall.Scheme+" and x402 exact on "+x402.Network(m.Network), "")
}

var caip10EVM = regexp.MustCompile(`^eip155:[1-9][0-9]*:0x[0-9a-fA-F]{40}$`)
var decimalID = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

const zeroEVMAddress = "0x0000000000000000000000000000000000000000"

// baseOffers are the 402's offers on EVM networks; without a readable
// header, the manifest's.
func baseOffers(m *paywall.Manifest, header *x402.PaymentRequired) []x402.PaymentRequirements {
	var out []x402.PaymentRequirements
	if header != nil {
		for _, a := range header.Accepts {
			if strings.HasPrefix(a.Network, "eip155:") {
				out = append(out, a)
			}
		}
		return out
	}
	if m != nil {
		for _, o := range m.Offers {
			if strings.HasPrefix(o.Network, "eip155:") {
				out = append(out, x402.PaymentRequirements{Scheme: o.Scheme, Network: o.Network, Amount: o.Price, Asset: o.Asset, PayTo: o.PayTo})
			}
		}
	}
	return out
}

// checkBaseOffer: the USDC-on-Base offer is one a buyer can sign and a
// facilitator can settle, and, with a CDP key, Coinbase accepts the key.
func (p *preflight) checkBaseOffer(rep *pfReport, m *paywall.Manifest, header *x402.PaymentRequired) {
	offers := baseOffers(m, header)
	if len(offers) == 0 {
		if p.CDPKeyFile != "" {
			rep.add("base-offer", pfFail, "--cdp-key-file was given, but the paywall offers no USDC on Base",
				"Start the paywall with --base-usdc-price, --base-pay-to and --cdp-key-file (docs/SELL.md, \"USDC on Base\").")
		} else {
			rep.add("base-offer", pfPass, "none offered: AETH only", "")
		}
		return
	}
	mainnet, testnet := false, false
	var problems, notes []string
	for _, o := range offers {
		usdc, known := x402.EVMUSDC(o.Network)
		if !known {
			problems = append(problems, fmt.Sprintf("network %q is neither Base (%s) nor Base Sepolia (%s)", o.Network, x402.NetworkBase, x402.NetworkBaseSepolia))
			continue
		}
		if o.Network == x402.NetworkBase {
			mainnet = true
		} else {
			testnet = true
		}
		if o.Scheme != x402.SchemeExact {
			problems = append(problems, fmt.Sprintf("scheme %q on %s (want %s)", o.Scheme, o.Network, x402.SchemeExact))
		}
		if !x402.SameEVMAddress(o.Asset, usdc.Address) {
			problems = append(problems, fmt.Sprintf("asset %s is not USDC on %s (%s)", o.Asset, o.Network, usdc.Address))
		}
		if !x402.ValidEVMAddress(o.PayTo) || x402.SameEVMAddress(o.PayTo, zeroEVMAddress) {
			problems = append(problems, fmt.Sprintf("payTo %q is not a usable 0x address (0x and 40 hex digits)", o.PayTo))
		}
		amount, ok := math.NewIntFromString(o.Amount)
		if !ok || !amount.IsPositive() {
			problems = append(problems, fmt.Sprintf("amount %q is not a positive number of USDC base units", o.Amount))
		} else {
			notes = append(notes, fmt.Sprintf("%s USDC on %s to %s", paywall.FormatUSDC(amount), o.Network, o.PayTo))
		}
		if o.Extra != nil { // absent when read from the manifest alone
			// The buyer signs over the token's EIP-712 domain: another name
			// or version and every signature is refused at settlement.
			if name, _ := o.Extra["name"].(string); name != usdc.Name {
				problems = append(problems, fmt.Sprintf("extra.name %q is not the token's EIP-712 name %q", name, usdc.Name))
			}
			if version, _ := o.Extra["version"].(string); version != usdc.Version {
				problems = append(problems, fmt.Sprintf("extra.version %q is not the token's EIP-712 version %q", version, usdc.Version))
			}
			if raw, has := o.Extra["erc8004"]; has {
				if msg := checkERC8004Extra(raw); msg != "" {
					problems = append(problems, "extra.erc8004: "+msg)
				} else {
					notes = append(notes, "names an ERC-8004 agent")
				}
			}
		}
		if m != nil && header != nil {
			found := false
			for _, mo := range m.Offers {
				if mo.Network == o.Network && x402.SameEVMAddress(mo.PayTo, o.PayTo) && mo.Price == o.Amount {
					found = true
				}
			}
			if !found {
				problems = append(problems, fmt.Sprintf("the manifest lists no offer on %s to %s at %s: the directory would show another", o.Network, o.PayTo, o.Amount))
			}
		}
	}
	switch {
	case len(problems) > 0:
		rep.add("base-offer", pfFail, strings.Join(problems, "; "),
			"Start the paywall with --base-usdc-price <USDC>, --base-pay-to <your 0x address> and, if you name an agent, --base-erc8004-agent <chainId:agentId>; check the URL and its manifest reach the same paywall.")
	case testnet:
		rep.add("base-offer", pfWarn, strings.Join(notes, "; ")+": Base Sepolia is a test network, its USDC is worth nothing",
			"Fine for a trial. For real payments drop --base-network base-sepolia and give --cdp-key-file.")
	default:
		rep.add("base-offer", pfPass, strings.Join(notes, "; "), "")
	}

	// Settlement.
	switch {
	case p.CDPKeyFile != "":
		p.checkCDP(rep)
	case mainnet:
		rep.add("base-settlement", pfWarn, "untested: preflight was given no --cdp-key-file, so it can't tell whether Coinbase's facilitator will settle a payment",
			"Run preflight again on the server with --cdp-key-file <the paywall's key file>, or `paywall check-cdp-key <file>`.")
	case testnet && len(problems) == 0:
		rep.add("base-settlement", pfWarn, "untested: Base Sepolia settles through x402.org's free facilitator, which needs no key; preflight never pays to try it", "")
	}
}

// checkERC8004Extra says what's wrong with an offer's extra.erc8004
// (x402.ERC8004Agent.Extra), or "".
func checkERC8004Extra(raw any) string {
	v, ok := raw.(map[string]any)
	if !ok {
		return "not an object"
	}
	registry, _ := v["registry"].(string)
	if !caip10EVM.MatchString(registry) {
		return fmt.Sprintf("registry %q is not eip155:<chainId>:<0x address>", registry)
	}
	id, _ := v["agentId"].(string)
	if !decimalID.MatchString(id) {
		return fmt.Sprintf("agentId %q is not a decimal token id", v["agentId"])
	}
	return ""
}

// checkCDP runs `paywall check-cdp-key`'s own request and reports
// Coinbase's answer.
func (p *preflight) checkCDP(rep *pfReport) {
	probe, err := probeCDPKey(p.CDPKeyFile, p.Facilitator, p.CDPHTTP)
	if err != nil {
		rep.add("base-settlement", pfFail, fmt.Sprintf("--cdp-key-file: %v", err),
			"Use the JSON key file Coinbase's Developer Platform portal downloads (a Secret API key), mode 600, and check this machine can reach "+p.Facilitator+".")
		return
	}
	key := fmt.Sprintf("key %s (%s)", probe.KeyID, probe.Algorithm)
	if probe.Status != http.StatusOK {
		detail := fmt.Sprintf("%s: GET %s answered HTTP %d: %s", key, probe.URL, probe.Status, oneLine(probe.Body, 300))
		if probe.ServerDate != "" {
			detail += fmt.Sprintf(" (server Date %s)", probe.ServerDate)
		}
		rep.add("base-settlement", pfFail, detail,
			"The text above is Coinbase's reason. Common ones: the key's IP allowlist lacks an address this server connects from (IPv6 too), the key isn't a Secret API key, or this clock is off by more than a minute. Until it answers 200, the first Base purchase fails at settlement.")
		return
	}
	var sup x402.SupportedResponse
	if json.Unmarshal([]byte(probe.Body), &sup) == nil && len(sup.Kinds) > 0 {
		settles := false
		for _, k := range sup.Kinds {
			if k.Scheme == x402.SchemeExact && k.Network == x402.NetworkBase {
				settles = true
			}
		}
		if !settles {
			rep.add("base-settlement", pfFail, key+": the facilitator accepted the key but doesn't list "+x402.SchemeExact+" on "+x402.NetworkBase,
				"Use Coinbase's facilitator ("+x402.CDPFacilitatorURL+"), the paywall's default for Base.")
			return
		}
	}
	rep.add("base-settlement", pfPass, key+": the facilitator accepted it (HTTP 200 from "+probe.URL+"). Run this on the paywall's server: Coinbase's IP allowlist judges the address a request comes from", "")
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = s[:max] + "…"
	}
	return s
}

// checkHelp: SELL.md recommends a free /help agents can read before they pay.
func (p *preflight) checkHelp(ctx context.Context, rep *pfReport, u string) {
	resp, _, err := p.get(ctx, u+"/help")
	fix := "Start the paywall with --free /help and answer /help in your API with the parameters and an example, so agents can check before they pay."
	switch {
	case err != nil:
		rep.add("free-help", pfWarn, fmt.Sprintf("GET %s/help: %v", u, err), fix)
	case resp.StatusCode == http.StatusOK:
		rep.add("free-help", pfPass, u+"/help answers 200 without payment", "")
	case resp.StatusCode == http.StatusPaymentRequired:
		rep.add("free-help", pfWarn, u+"/help asks for payment", fix)
	default:
		rep.add("free-help", pfWarn, fmt.Sprintf("%s/help answers HTTP %d", u, resp.StatusCode), fix)
	}
}

func (r *pfReport) print(out io.Writer) {
	fmt.Fprintf(out, "Preflight for %s on %s (read-only: nothing is signed, sent or paid)\n\n", r.URL, r.ChainID)
	for _, c := range r.Checks {
		fmt.Fprintf(out, "%s  %-18s %s\n", c.Status, c.Check, c.Detail)
		if c.Fix != "" && c.Status != pfPass {
			fmt.Fprintf(out, "      %-18s fix: %s\n", "", c.Fix)
		}
	}
	fails, warns := r.count(pfFail), r.count(pfWarn)
	fmt.Fprintln(out)
	if fails > 0 {
		fmt.Fprintf(out, "%d failed, %d warning(s). Fix the FAIL lines, then run preflight again before `paywall list`.\n", fails, warns)
		return
	}
	fmt.Fprintf(out, "No failures, %d warning(s). List it with: paywall list --url %s --key <payee key> --keyring-backend file --keyring-dir <dir>\n", warns, r.URL)
}

// preflightCommand runs `paywall preflight` and returns its exit code: 0
// with no FAIL, 1 otherwise.
func preflightCommand(args []string, out io.Writer) int {
	fs := flag.NewFlagSet("preflight", flag.ExitOnError)
	publicURL := fs.String("url", "", "the service's public URL, as the paywall's --public-url and `paywall list --url`")
	grpcEndpoint := fs.String("grpc", wallet.DefaultNetwork.GRPC, "node gRPC endpoint (aether-1's public node by default)")
	chainID := fs.String("chain-id", wallet.DefaultNetwork.ChainID, "chain ID")
	key := fs.String("key", "", "keyring account of the payee, read only for its address (nothing is signed): checks the manifest pays this key, as `paywall list` will")
	keyringDir := fs.String("keyring-dir", "", "keyring directory holding --key")
	keyringBackend := fs.String("keyring-backend", "test", "keyring backend holding --key")
	cdpKeyFile := fs.String("cdp-key-file", "", "the paywall's Coinbase Developer Platform key file: asks Coinbase whether it accepts the key, as `paywall check-cdp-key` does (run it on the paywall's server)")
	facilitator := fs.String("base-facilitator", x402.CDPFacilitatorURL, "facilitator --cdp-key-file is tried against")
	fees := wallet.FeeFlags(fs)
	allowPrivate := fs.Bool("allow-private", false, "devnets only: accept a local, private or http URL")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	_ = fs.Parse(args)
	if *publicURL == "" {
		fmt.Fprintln(out, "usage: paywall preflight --url <public URL> [--key <payee key> --keyring-backend file --keyring-dir <dir>] [--cdp-key-file <file>] [--grpc <node>] [--json]")
		return 1
	}
	if err := fees.Validate(); err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	p := &preflight{
		URL: *publicURL, ChainID: *chainID, AllowPrivate: *allowPrivate,
		CDPKeyFile: *cdpKeyFile, Facilitator: *facilitator,
		HTTP:     directory.SafeHTTPClient(*allowPrivate, 15*time.Second),
		Fetch:    directory.SafeFetcher(*allowPrivate),
		CDPHTTP:  &http.Client{Timeout: 30 * time.Second},
		Fees:     *fees,
		GRPCName: *grpcEndpoint,
	}
	if *key != "" {
		acc, err := openKeyring(*keyringDir, *keyringBackend, "--key").GetAccount(*key)
		if err != nil {
			fmt.Fprintf(out, "--key %q: %v\n", *key, err)
			return 1
		}
		p.Announcer = acc.Address
	}
	if c, err := newChainClient(*grpcEndpoint); err != nil {
		p.ChainErr = err
	} else {
		defer c.Close()
		p.Chain = c
	}
	rep := p.run(context.Background())
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		_ = enc.Encode(rep)
	} else {
		rep.print(out)
	}
	if !rep.OK {
		return 1
	}
	return 0
}
