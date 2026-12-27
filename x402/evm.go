package x402

// The exact scheme on EVM networks (eip155:*), as the x402 v2 spec has it
// (specs/schemes/exact/scheme_exact_evm.md): the payer signs an EIP-3009
// transferWithAuthorization of USDC to payTo, and a facilitator submits it
// on chain, paying the gas. Aether's paywalls offer it beside AETH so an
// agent holding USDC on Base can buy without holding AETH; settlement is
// left to a remote facilitator (RemoteFacilitator), since Aether runs no
// Base node.
//
// This file has the payload's types, the EIP-712 digest, and signing and
// recovery with secp256k1 (decred's, already a dependency), so no
// go-ethereum: the signer is what a Go buyer needs, recovery lets the
// paywall check a payment before calling the facilitator.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

// EVM networks Aether's paywalls offer (CAIP-2).
const (
	NetworkBase        = "eip155:8453"
	NetworkBaseSepolia = "eip155:84532"
)

// EVMAsset is a token a network's exact payments are in: its contract and
// EIP-712 domain (name, version), which the payer signs over.
type EVMAsset struct {
	Network  string
	Address  string // the token contract
	Name     string // EIP-712 domain name
	Version  string // EIP-712 domain version
	Symbol   string
	Decimals int
}

// USDC on the EVM networks Aether offers, as x402's own defaults have it
// (go/mechanisms/evm/default_assets.go).
var evmUSDC = map[string]EVMAsset{
	NetworkBase:        {Network: NetworkBase, Address: "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", Name: "USD Coin", Version: "2", Symbol: "USDC", Decimals: 6},
	NetworkBaseSepolia: {Network: NetworkBaseSepolia, Address: "0x036CbD53842c5426634e7929541eC2318f3dCF7e", Name: "USDC", Version: "2", Symbol: "USDC", Decimals: 6},
}

// EVMUSDC is USDC on network ("eip155:8453" or "eip155:84532").
func EVMUSDC(network string) (EVMAsset, bool) {
	a, ok := evmUSDC[network]
	return a, ok
}

// EVMNetworkByName maps "base" and "base-sepolia" (and the CAIP-2 ids
// themselves) to a CAIP-2 network.
func EVMNetworkByName(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "base", NetworkBase:
		return NetworkBase, true
	case "base-sepolia", NetworkBaseSepolia:
		return NetworkBaseSepolia, true
	}
	return "", false
}

// IsEVMNetwork reports whether network is an eip155 one.
func IsEVMNetwork(network string) bool { return strings.HasPrefix(network, "eip155:") }

// EVMAuthorization is an EIP-3009 transferWithAuthorization's parameters.
// Amounts and times are decimal strings, the nonce 32 bytes in 0x hex.
type EVMAuthorization struct {
	From        string `json:"from"`
	To          string `json:"to"`
	Value       string `json:"value"`
	ValidAfter  string `json:"validAfter"`
	ValidBefore string `json:"validBefore"`
	Nonce       string `json:"nonce"`
}

// EVMExactPayload is the exact scheme's payload on EVM with the eip3009
// transfer method: the 65-byte signature (r, s, v) in 0x hex.
type EVMExactPayload struct {
	Signature     string           `json:"signature"`
	Authorization EVMAuthorization `json:"authorization"`
}

// ValidEVMAddress reports whether s is 0x and 40 hex digits.
func ValidEVMAddress(s string) bool {
	if len(s) != 42 || !strings.HasPrefix(s, "0x") {
		return false
	}
	_, err := hex.DecodeString(s[2:])
	return err == nil
}

// SameEVMAddress compares two addresses, ignoring the checksum's case.
func SameEVMAddress(a, b string) bool {
	return ValidEVMAddress(a) && ValidEVMAddress(b) && strings.EqualFold(a, b)
}

func keccak(parts ...[]byte) []byte {
	h := sha3.NewLegacyKeccak256()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

var (
	typeHashDomain = keccak([]byte("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"))
	typeHashTWA    = keccak([]byte("TransferWithAuthorization(address from,address to,uint256 value,uint256 validAfter,uint256 validBefore,bytes32 nonce)"))
)

// word is a value ABI-encoded into 32 bytes.
func word(v *big.Int) []byte {
	out := make([]byte, 32)
	v.FillBytes(out)
	return out
}

func addressWord(s string) ([]byte, error) {
	if !ValidEVMAddress(s) {
		return nil, fmt.Errorf("invalid address %q", s)
	}
	b, _ := hex.DecodeString(s[2:])
	out := make([]byte, 32)
	copy(out[12:], b)
	return out, nil
}

func uintWord(s string) ([]byte, error) {
	v, ok := new(big.Int).SetString(s, 10)
	if !ok || v.Sign() < 0 || v.BitLen() > 256 {
		return nil, fmt.Errorf("invalid uint256 %q", s)
	}
	return word(v), nil
}

func chainIDOf(network string) (*big.Int, error) {
	if !IsEVMNetwork(network) {
		return nil, fmt.Errorf("not an eip155 network: %q", network)
	}
	v, ok := new(big.Int).SetString(strings.TrimPrefix(network, "eip155:"), 10)
	if !ok || v.Sign() <= 0 {
		return nil, fmt.Errorf("invalid eip155 network %q", network)
	}
	return v, nil
}

// EVMAuthorizationDigest is the EIP-712 digest a transferWithAuthorization
// signs: the token's domain (name, version, the network's chain id, the
// token contract) and the authorization.
func EVMAuthorizationDigest(asset EVMAsset, a EVMAuthorization) ([]byte, error) {
	chainID, err := chainIDOf(asset.Network)
	if err != nil {
		return nil, err
	}
	contract, err := addressWord(asset.Address)
	if err != nil {
		return nil, err
	}
	domain := keccak(typeHashDomain, keccak([]byte(asset.Name)), keccak([]byte(asset.Version)), word(chainID), contract)

	from, err := addressWord(a.From)
	if err != nil {
		return nil, err
	}
	to, err := addressWord(a.To)
	if err != nil {
		return nil, err
	}
	value, err := uintWord(a.Value)
	if err != nil {
		return nil, err
	}
	after, err := uintWord(a.ValidAfter)
	if err != nil {
		return nil, err
	}
	before, err := uintWord(a.ValidBefore)
	if err != nil {
		return nil, err
	}
	nonce, err := decodeHex32(a.Nonce)
	if err != nil {
		return nil, err
	}
	str := keccak(typeHashTWA, from, to, value, after, before, nonce)
	return keccak([]byte{0x19, 0x01}, domain, str), nil
}

func decodeHex32(s string) ([]byte, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil || len(b) != 32 || !strings.HasPrefix(s, "0x") {
		return nil, fmt.Errorf("invalid bytes32 %q", s)
	}
	return b, nil
}

// EVMAddress is the address of a secp256k1 public key.
func EVMAddress(pub *secp256k1.PublicKey) string {
	return "0x" + hex.EncodeToString(keccak(pub.SerializeUncompressed()[1:])[12:])
}

// RecoverEVMSigner is the address whose key made sig (65 bytes r, s, v,
// with v 27/28 or 0/1) over digest.
func RecoverEVMSigner(digest []byte, sig string) (string, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(sig, "0x"))
	if err != nil || len(b) != 65 {
		return "", errors.New("signature must be 65 bytes of 0x hex")
	}
	v := b[64]
	if v < 27 {
		v += 27
	}
	if v != 27 && v != 28 {
		return "", errors.New("signature has an invalid recovery byte")
	}
	compact := append([]byte{v}, b[:64]...)
	pub, _, err := ecdsa.RecoverCompact(compact, digest)
	if err != nil {
		return "", fmt.Errorf("recovering the signer: %w", err)
	}
	return EVMAddress(pub), nil
}

// CheckEVMExact checks an EVM exact payment against req as far as can be
// done without the chain: the payload parses, its authorization pays
// exactly req's amount to req's payTo, it is valid at now and stays valid
// for at least margin, and its signature recovers to its from. Balance,
// nonce use and the transfer itself are the facilitator's to check. It
// returns the payload and an x402 reason ("" if it passed).
func CheckEVMExact(p PaymentPayload, req PaymentRequirements, now time.Time, margin time.Duration) (EVMExactPayload, string) {
	var ep EVMExactPayload
	if err := json.Unmarshal(p.Payload, &ep); err != nil || ep.Signature == "" {
		return ep, ReasonPayload
	}
	asset, ok := EVMUSDC(req.Network)
	if !ok || !SameEVMAddress(asset.Address, req.Asset) {
		return ep, ReasonRequirements
	}
	acc := p.Accepted
	if acc.Scheme != SchemeExact || acc.Network != req.Network || !SameEVMAddress(acc.Asset, req.Asset) ||
		!SameEVMAddress(acc.PayTo, req.PayTo) || acc.Amount != req.Amount {
		return ep, "invalid_exact_evm_payload_accepted_mismatch"
	}
	if m, _ := acc.Extra["assetTransferMethod"].(string); m != "" && m != "eip3009" {
		return ep, ReasonScheme
	}
	a := ep.Authorization
	if !SameEVMAddress(a.To, req.PayTo) {
		return ep, "invalid_exact_evm_payload_recipient_mismatch"
	}
	if a.Value != req.Amount {
		return ep, "invalid_exact_evm_payload_authorization_value_mismatch"
	}
	after, err1 := strconv.ParseInt(a.ValidAfter, 10, 64)
	before, err2 := strconv.ParseInt(a.ValidBefore, 10, 64)
	if err1 != nil || err2 != nil {
		return ep, ReasonPayload
	}
	if after > now.Unix() {
		return ep, "invalid_exact_evm_payload_authorization_valid_after"
	}
	if before < now.Add(margin).Unix() {
		return ep, "invalid_exact_evm_payload_authorization_valid_before"
	}
	digest, err := EVMAuthorizationDigest(asset, a)
	if err != nil {
		return ep, ReasonPayload
	}
	signer, err := RecoverEVMSigner(digest, ep.Signature)
	if err != nil || !SameEVMAddress(signer, a.From) {
		return ep, "invalid_exact_evm_payload_signature"
	}
	return ep, ""
}

// EVMRequirement is the exact requirement for amount (USDC base units, 6
// decimals) of network's USDC paid to payTo.
func EVMRequirement(network, payTo, amount string, maxTimeoutSeconds int) (PaymentRequirements, error) {
	asset, ok := EVMUSDC(network)
	if !ok {
		return PaymentRequirements{}, fmt.Errorf("no USDC known on %q", network)
	}
	if !ValidEVMAddress(payTo) {
		return PaymentRequirements{}, fmt.Errorf("invalid payTo %q", payTo)
	}
	return PaymentRequirements{
		Scheme: SchemeExact, Network: network, Amount: amount, Asset: asset.Address, PayTo: payTo,
		MaxTimeoutSeconds: maxTimeoutSeconds,
		Extra:             map[string]any{"name": asset.Name, "version": asset.Version, "assetTransferMethod": "eip3009"},
	}, nil
}

// ERC8004Agent names the seller's ERC-8004 identity in an EVM offer's
// extra (ERC-8478, a draft: "x402 Payee Verification for ERC-8004
// Agents"), so a buyer or checker can verify that payTo is the agent's
// wallet without first finding the agent some other way.
type ERC8004Agent struct {
	Registry string `json:"registry"` // CAIP-10 account of the Identity Registry, e.g. eip155:8453:0x8004...
	AgentID  string `json:"agentId"`  // the agent's token id, decimal
}

// Extra is the value of extra.erc8004. Delegation is null: payTo is
// meant to be the agent wallet itself.
func (a ERC8004Agent) Extra() map[string]any {
	return map[string]any{"registry": a.Registry, "agentId": a.AgentID, "delegation": nil}
}

// SignEVMExact is a buyer's payment of req with key: a transferWithAuthorization
// valid from a minute ago (clock skew) until req's timeout from now, with a
// random nonce.
func SignEVMExact(key *secp256k1.PrivateKey, req PaymentRequirements, resource *ResourceInfo, now time.Time) (PaymentPayload, error) {
	asset, ok := EVMUSDC(req.Network)
	if !ok || !SameEVMAddress(asset.Address, req.Asset) {
		return PaymentPayload{}, fmt.Errorf("can't pay %s on %s", req.Asset, req.Network)
	}
	timeout := req.MaxTimeoutSeconds
	if timeout <= 0 {
		timeout = 60
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return PaymentPayload{}, err
	}
	a := EVMAuthorization{
		From: EVMAddress(key.PubKey()), To: req.PayTo, Value: req.Amount,
		ValidAfter:  strconv.FormatInt(now.Add(-time.Minute).Unix(), 10),
		ValidBefore: strconv.FormatInt(now.Add(time.Duration(timeout)*time.Second).Unix(), 10),
		Nonce:       "0x" + hex.EncodeToString(nonce),
	}
	sig, err := SignEVMAuthorization(key, asset, a)
	if err != nil {
		return PaymentPayload{}, err
	}
	bz, err := json.Marshal(EVMExactPayload{Signature: sig, Authorization: a})
	if err != nil {
		return PaymentPayload{}, err
	}
	return PaymentPayload{X402Version: Version, Resource: resource, Accepted: req, Payload: bz}, nil
}

// SignEVMAuthorization signs a with key for asset's EIP-712 domain: the
// 65-byte signature (r, s, v with v 27/28) in 0x hex, deterministic
// (RFC 6979) as wallets make it.
func SignEVMAuthorization(key *secp256k1.PrivateKey, asset EVMAsset, a EVMAuthorization) (string, error) {
	digest, err := EVMAuthorizationDigest(asset, a)
	if err != nil {
		return "", err
	}
	compact := ecdsa.SignCompact(key, digest, false) // v (27/28), r, s
	sig := append(append([]byte{}, compact[1:]...), compact[0])
	return "0x" + hex.EncodeToString(sig), nil
}

// evmRedeemedForever is the latest time EVMRedeemedUntil returns, in Unix
// seconds: far enough that no store ever prunes it, and small enough that
// time.Time holds it, compares it, and gives it back from Unix() without
// wrapping (time.Unix counts seconds from the year 1 in an int64, so a
// value near the top of int64 becomes a time in the distant past).
const evmRedeemedForever = int64(1) << 62

// EVMRedeemedUntil is how long a seller must remember that it served an
// EIP-3009 authorization whose validBefore is validBefore (Unix seconds):
// an hour past it, for clocks that disagree. Until then a facilitator may
// verify the same authorization as valid again (while its first
// settlement is pending, say), and only the seller's record keeps it to
// one response.
//
// A validBefore within an hour of the top of int64 (the token contract
// takes any uint256, and "never expires" is written that way) has no hour
// past it: the sum is clamped, so such a record is kept for ever instead
// of being stored already expired. A validBefore of zero or less is an
// authorization that has expired, which CheckEVMExact refuses; its record
// may go at once.
func EVMRedeemedUntil(validBefore int64) time.Time {
	const slack = int64(time.Hour / time.Second)
	switch {
	case validBefore < 0:
		validBefore = 0
	case validBefore > evmRedeemedForever-slack:
		return time.Unix(evmRedeemedForever, 0)
	}
	return time.Unix(validBefore+slack, 0)
}
