package x402

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

// The vector comes from Python's eth_account 0.14.0 (encode_typed_data,
// Account.sign_message) with key 0x11…11: an independent EIP-712
// implementation, the one wallets use.
var evmVector = struct {
	key, from, digest, signature string
	auth                         EVMAuthorization
}{
	key:       strings.Repeat("11", 32),
	from:      "0x19E7E376E7C213B7E7e7e46cc70A5dD086DAff2A",
	digest:    "0x67ca314803e6e7015cf9d048636aed65eda69b111ba45f93b1579d812fae25d2",
	signature: "0xd8686c42378dfacfbb7db155fb05d7fde8c56f2bd27201943badb5df97bd56dd42afcbc7e4d05e4af8d648098bfbfef333984d7fc9b3cc33e4e7b386b08741241c",
	auth: EVMAuthorization{
		From: "0x19E7E376E7C213B7E7e7e46cc70A5dD086DAff2A", To: "0x209693Bc6afc0C5328bA36FaF03C514EF312287C",
		Value: "10000", ValidAfter: "1740672089", ValidBefore: "1740672154",
		Nonce: "0xf3746613c2d920b5fdabc0856f2aeb2d4f88ee6037b8cc5d04a71a4462f13480",
	},
}

func vectorKey(t *testing.T) *secp256k1.PrivateKey {
	b, _ := hex.DecodeString(evmVector.key)
	return secp256k1.PrivKeyFromBytes(b)
}

func TestEVMDigestMatchesEthAccount(t *testing.T) {
	asset, _ := EVMUSDC(NetworkBaseSepolia)
	d, err := EVMAuthorizationDigest(asset, evmVector.auth)
	if err != nil {
		t.Fatal(err)
	}
	if got := "0x" + hex.EncodeToString(d); got != evmVector.digest {
		t.Fatalf("digest %s, eth_account %s", got, evmVector.digest)
	}
	if got := EVMAddress(vectorKey(t).PubKey()); !SameEVMAddress(got, evmVector.from) {
		t.Fatalf("address %s, want %s", got, evmVector.from)
	}
	if sig, err := SignEVMAuthorization(vectorKey(t), asset, evmVector.auth); err != nil || sig != evmVector.signature {
		t.Fatalf("signature %s (%v), eth_account %s", sig, err, evmVector.signature)
	}
	signer, err := RecoverEVMSigner(d, evmVector.signature)
	if err != nil || !SameEVMAddress(signer, evmVector.from) {
		t.Fatalf("recovered %s (%v), want %s", signer, err, evmVector.from)
	}
}

func baseSepoliaReq(t *testing.T) PaymentRequirements {
	req, err := EVMRequirement(NetworkBaseSepolia, "0x209693Bc6afc0C5328bA36FaF03C514EF312287C", "1000", 60)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestSignEVMExactIsCheckable(t *testing.T) {
	req := baseSepoliaReq(t)
	now := time.Unix(1_800_000_000, 0)
	p, err := SignEVMExact(vectorKey(t), req, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	ep, reason := CheckEVMExact(p, req, now, 6*time.Second)
	if reason != "" {
		t.Fatalf("refused its own payment: %s", reason)
	}
	if !SameEVMAddress(ep.Authorization.From, evmVector.from) {
		t.Fatalf("from %s", ep.Authorization.From)
	}

	// Every field the payer signed is bound.
	tamper := func(name string, f func(*EVMExactPayload, *PaymentPayload), want string) {
		t.Helper()
		var ep EVMExactPayload
		_ = json.Unmarshal(p.Payload, &ep)
		q := p
		f(&ep, &q)
		q.Payload, _ = json.Marshal(ep)
		if _, got := CheckEVMExact(q, req, now, 6*time.Second); got != want {
			t.Errorf("%s: reason %q, want %q", name, got, want)
		}
	}
	tamper("other payee", func(e *EVMExactPayload, _ *PaymentPayload) { e.Authorization.To = evmVector.from }, "invalid_exact_evm_payload_recipient_mismatch")
	tamper("less", func(e *EVMExactPayload, _ *PaymentPayload) { e.Authorization.Value = "999" }, "invalid_exact_evm_payload_authorization_value_mismatch")
	tamper("expired", func(e *EVMExactPayload, _ *PaymentPayload) { e.Authorization.ValidBefore = "1800000003" }, "invalid_exact_evm_payload_authorization_valid_before")
	tamper("not yet", func(e *EVMExactPayload, _ *PaymentPayload) { e.Authorization.ValidAfter = "1800000100" }, "invalid_exact_evm_payload_authorization_valid_after")
	tamper("other nonce", func(e *EVMExactPayload, _ *PaymentPayload) {
		e.Authorization.Nonce = "0x" + strings.Repeat("00", 32)
	}, "invalid_exact_evm_payload_signature")
	tamper("other signer", func(e *EVMExactPayload, _ *PaymentPayload) { e.Authorization.From = req.PayTo }, "invalid_exact_evm_payload_signature")
	tamper("accepted other amount", func(_ *EVMExactPayload, q *PaymentPayload) { q.Accepted.Amount = "1" }, "invalid_exact_evm_payload_accepted_mismatch")
	tamper("permit2", func(_ *EVMExactPayload, q *PaymentPayload) {
		q.Accepted.Extra = map[string]any{"assetTransferMethod": "permit2"}
	}, ReasonScheme)

	// A requirement for another token isn't one this package pays.
	other := req
	other.Asset = "0x0000000000000000000000000000000000000001"
	if _, got := CheckEVMExact(p, other, now, 0); got != ReasonRequirements {
		t.Errorf("other asset: %q", got)
	}
}

func TestRemoteFacilitator(t *testing.T) {
	req := baseSepoliaReq(t)
	p, _ := SignEVMExact(vectorKey(t), req, nil, time.Now())
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var body VerifyRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.X402Version != Version || body.PaymentRequirements.PayTo != req.PayTo {
			http.Error(w, "bad body", 400)
			return
		}
		switch r.URL.Path {
		case "/facilitator/verify":
			_ = json.NewEncoder(w).Encode(VerifyResponse{IsValid: true, Payer: evmVector.from})
		case "/facilitator/settle":
			w.WriteHeader(http.StatusBadRequest) // a refusal may come with a 4xx
			_ = json.NewEncoder(w).Encode(SettleResponse{ErrorReason: ReasonInsufficientFunds, Network: req.Network})
		}
	}))
	defer srv.Close()
	f := &RemoteFacilitator{URL: srv.URL + "/facilitator/", Authorize: func(r *http.Request) error {
		r.Header.Set("Authorization", "Bearer t")
		return nil
	}}
	v, err := f.Verify(context.Background(), p, req)
	if err != nil || !v.IsValid || gotAuth != "Bearer t" {
		t.Fatalf("verify: %+v %v auth %q", v, err, gotAuth)
	}
	s, err := f.Settle(context.Background(), p, req)
	if err != nil || s.Success || s.ErrorReason != ReasonInsufficientFunds {
		t.Fatalf("settle: %+v %v", s, err)
	}

	// A server error is an error, not a refusal.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 502) }))
	defer bad.Close()
	if _, err := (&RemoteFacilitator{URL: bad.URL}).Settle(context.Background(), p, req); err == nil {
		t.Fatal("a 502 should be an error")
	}
}

func decodeJWT(t *testing.T, tok string) (header, claims map[string]any, signing string, sig []byte) {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt has %d parts", len(parts))
	}
	enc := base64.RawURLEncoding
	hb, _ := enc.DecodeString(parts[0])
	cb, _ := enc.DecodeString(parts[1])
	sig, _ = enc.DecodeString(parts[2])
	_ = json.Unmarshal(hb, &header)
	_ = json.Unmarshal(cb, &claims)
	return header, claims, parts[0] + "." + parts[1], sig
}

func TestCDPKeyJWT(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	k := CDPKey{ID: "key-id", Secret: base64.StdEncoding.EncodeToString(priv)}
	tok, err := k.JWT("POST", "api.cdp.coinbase.com", "/platform/v2/x402/settle", now)
	if err != nil {
		t.Fatal(err)
	}
	h, c, signing, sig := decodeJWT(t, tok)
	if h["alg"] != "EdDSA" || h["kid"] != "key-id" || h["nonce"] == "" {
		t.Fatalf("header %v", h)
	}
	if c["sub"] != "key-id" || c["iss"] != "cdp" || c["exp"].(float64) != float64(now.Unix()+120) {
		t.Fatalf("claims %v", c)
	}
	if uris := c["uris"].([]any); len(uris) != 1 || uris[0] != "POST api.cdp.coinbase.com/platform/v2/x402/settle" {
		t.Fatalf("uris %v", c["uris"])
	}
	if !ed25519.Verify(pub, []byte(signing), sig) {
		t.Fatal("EdDSA signature doesn't verify")
	}

	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalECPrivateKey(ec)
	k = CDPKey{ID: "organizations/o/apiKeys/k", Secret: string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))}
	tok, err = k.JWT("POST", "api.cdp.coinbase.com", "/platform/v2/x402/verify", now)
	if err != nil {
		t.Fatal(err)
	}
	h, _, signing, sig = decodeJWT(t, tok)
	sum := sha256.Sum256([]byte(signing))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if h["alg"] != "ES256" || len(sig) != 64 || !ecdsa.Verify(&ec.PublicKey, sum[:], r, s) {
		t.Fatalf("ES256 token doesn't verify (header %v)", h)
	}

	// Key files: the portal's JSON, two lines, and never world-readable.
	dir := t.TempDir()
	path := filepath.Join(dir, "cdp.json")
	bz, _ := json.Marshal(map[string]string{"id": "key-id", "privateKey": base64.StdEncoding.EncodeToString(priv)})
	_ = os.WriteFile(path, bz, 0o600)
	if got, err := LoadCDPKey(path); err != nil || got.ID != "key-id" {
		t.Fatalf("json key: %+v %v", got, err)
	}
	lines := filepath.Join(dir, "cdp.txt")
	_ = os.WriteFile(lines, []byte("key-id\n"+base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600)
	if got, err := LoadCDPKey(lines); err != nil || got.ID != "key-id" {
		t.Fatalf("two-line key: %+v %v", got, err)
	}
	// A damaged secret (its second half not its first's public key) is
	// refused at load, not left to come back 401 from Coinbase.
	bad := append([]byte{}, priv...)
	bad[40] ^= 1
	damaged := filepath.Join(dir, "damaged.txt")
	_ = os.WriteFile(damaged, []byte("key-id\n\n"+base64.StdEncoding.EncodeToString(bad)+"\n"), 0o600)
	if _, err := LoadCDPKey(damaged); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("damaged key: %v", err)
	}
	_ = os.Chmod(lines, 0o644)
	if _, err := LoadCDPKey(lines); err == nil {
		t.Fatal("a world-readable key file should be refused")
	}
}
