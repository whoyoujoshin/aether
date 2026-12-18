// Package erc8004 writes Aether job outcomes to ERC-8004's Reputation
// Registry on an EVM chain (Base), for sellers who linked their Aether
// account to an ERC-8004 agent from both sides (docs/ERC-8004.md).
//
// It speaks to the chain over plain JSON-RPC and signs EIP-1559
// transactions with secp256k1 (decred's, already a dependency), so it
// pulls in no go-ethereum.
package erc8004

import (
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"

	"golang.org/x/crypto/sha3"
)

// The ERC-8004 registries, the same address on every mainnet
// (github.com/erc-8004/erc-8004-contracts).
const (
	IdentityRegistry   = "0x8004A169FB4a3325136EB29fA0ceB6D2e539a432"
	ReputationRegistry = "0x8004BAa17C55a88189AE136b182e5fdA19dE9b63"
	// On testnets (Base Sepolia, Ethereum Sepolia).
	TestIdentityRegistry   = "0x8004A818BFB912233c491871b3d84c89A494BD9e"
	TestReputationRegistry = "0x8004B663056A597Dffe9eCcC1965A193B7388713"
)

// AetherReporter is the address Aether's reporter (cmd/erc8004attest)
// posts job outcomes from on Base: the feedback giver whose entries the
// job board summarises (decided 2026-12-18).
const AetherReporter = "0x912D1E390B04Ed0bCD1CEc59E3935F4169fbb2f7"

// Chain IDs.
const (
	ChainBase        = 8453
	ChainBaseSepolia = 84532
)

// Registries are the identity and reputation registries on chainID.
func Registries(chainID uint64) (identity, reputation string) {
	switch chainID {
	case ChainBaseSepolia, 11155111:
		return TestIdentityRegistry, TestReputationRegistry
	}
	return IdentityRegistry, ReputationRegistry
}

func keccak(parts ...[]byte) []byte {
	h := sha3.NewLegacyKeccak256()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// Keccak256 is Ethereum's hash.
func Keccak256(b []byte) []byte { return keccak(b) }

func selector(sig string) []byte { return keccak([]byte(sig))[:4] }

func decodeAddress(s string) ([20]byte, error) {
	var a [20]byte
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil || len(b) != 20 || !strings.HasPrefix(s, "0x") {
		return a, fmt.Errorf("invalid address %q", s)
	}
	copy(a[:], b)
	return a, nil
}

// ABI encoding: what giveFeedback and tokenURI need.

func wordUint(v *big.Int) []byte {
	out := make([]byte, 32)
	v.FillBytes(out)
	return out
}

func wordInt(v int64) []byte {
	if v >= 0 {
		return wordUint(big.NewInt(v))
	}
	out := wordUint(new(big.Int).Add(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(v)))
	return out
}

func wordString(s string) []byte {
	b := []byte(s)
	out := wordUint(big.NewInt(int64(len(b))))
	padded := make([]byte, (len(b)+31)/32*32)
	copy(padded, b)
	return append(out, padded...)
}

// encodeCall ABI-encodes a call: static words go in the head, strings in
// the tail with their offsets in the head.
func encodeCall(sig string, args ...any) []byte {
	head := []byte{}
	tail := []byte{}
	for _, a := range args {
		switch v := a.(type) {
		case string:
			head = append(head, wordUint(big.NewInt(int64(32*len(args)+len(tail))))...)
			tail = append(tail, wordString(v)...)
		case []byte: // a 32-byte static word
			head = append(head, v...)
		case addressList:
			head = append(head, wordUint(big.NewInt(int64(32*len(args)+len(tail))))...)
			tail = append(tail, wordUint(big.NewInt(int64(len(v))))...)
			for _, a := range v {
				w := make([]byte, 32)
				copy(w[12:], a[:])
				tail = append(tail, w...)
			}
		default:
			panic(fmt.Sprintf("erc8004: can't encode %T", a))
		}
	}
	return append(append(selector(sig), head...), tail...)
}

// decodeString reads an ABI-encoded string return value.
func decodeString(b []byte) (string, error) {
	if len(b) < 64 {
		return "", fmt.Errorf("short string return (%d bytes)", len(b))
	}
	off := new(big.Int).SetBytes(b[:32])
	if !off.IsInt64() || off.Int64()+32 > int64(len(b)) {
		return "", fmt.Errorf("bad string offset")
	}
	o := off.Int64()
	n := new(big.Int).SetBytes(b[o : o+32])
	if !n.IsInt64() || o+32+n.Int64() > int64(len(b)) {
		return "", fmt.Errorf("bad string length")
	}
	return string(b[o+32 : o+32+n.Int64()]), nil
}

// Feedback is one giveFeedback call.
type Feedback struct {
	AgentID     *big.Int
	Value       int64 // int128 on chain; within ±1e18 here
	Decimals    uint8
	Tag1, Tag2  string
	Endpoint    string
	FeedbackURI string
	Hash        [32]byte // feedbackHash
}

// Calldata is the transaction data calling giveFeedback.
func (f Feedback) Calldata() []byte {
	return encodeCall("giveFeedback(uint256,int128,uint8,string,string,string,string,bytes32)",
		wordUint(f.AgentID), wordInt(f.Value), wordUint(big.NewInt(int64(f.Decimals))),
		f.Tag1, f.Tag2, f.Endpoint, f.FeedbackURI, f.Hash[:])
}

// TokenURICall is the eth_call data reading an agent's registration URI.
func TokenURICall(agentID *big.Int) []byte {
	return encodeCall("tokenURI(uint256)", wordUint(agentID))
}

// IsAuthorizedOrOwnerCall asks whether spender owns or operates agentID:
// the registry refuses such an address's feedback.
func IsAuthorizedOrOwnerCall(spender string, agentID *big.Int) ([]byte, error) {
	a, err := decodeAddress(spender)
	if err != nil {
		return nil, err
	}
	w := make([]byte, 32)
	copy(w[12:], a[:])
	return encodeCall("isAuthorizedOrOwner(address,uint256)", w, wordUint(agentID)), nil
}

// addressList is an ABI address[] argument.
type addressList [][20]byte

// GetClientsCall reads who has given agentID feedback.
func GetClientsCall(agentID *big.Int) []byte {
	return encodeCall("getClients(uint256)", wordUint(agentID))
}

// GetSummaryCall reads the count and average of agentID's feedback from
// clients, filtered by tag1 and tag2 ("" for any).
func GetSummaryCall(agentID *big.Int, clients []string, tag1, tag2 string) ([]byte, error) {
	list := make(addressList, len(clients))
	for i, c := range clients {
		a, err := decodeAddress(c)
		if err != nil {
			return nil, err
		}
		list[i] = a
	}
	return encodeCall("getSummary(uint256,address[],string,string)", wordUint(agentID), list, tag1, tag2), nil
}

// decodeAddressList reads an ABI-encoded address[] return value.
func decodeAddressList(b []byte) ([]string, error) {
	if len(b) < 64 {
		return nil, fmt.Errorf("short address[] return (%d bytes)", len(b))
	}
	off := new(big.Int).SetBytes(b[:32])
	if !off.IsInt64() || off.Int64()+32 > int64(len(b)) {
		return nil, fmt.Errorf("bad array offset")
	}
	o := off.Int64()
	n := new(big.Int).SetBytes(b[o : o+32])
	if !n.IsInt64() || o+32+32*n.Int64() > int64(len(b)) {
		return nil, fmt.Errorf("bad array length")
	}
	out := make([]string, n.Int64())
	for i := range out {
		w := b[o+32+32*int64(i) : o+64+32*int64(i)]
		out[i] = "0x" + hex.EncodeToString(w[12:])
	}
	return out, nil
}

// decodeSummary reads getSummary's (uint64 count, int128 value, uint8
// decimals).
func decodeSummary(b []byte) (count uint64, value *big.Int, decimals uint8, err error) {
	if len(b) != 96 {
		return 0, nil, 0, fmt.Errorf("getSummary returned %d bytes", len(b))
	}
	c := new(big.Int).SetBytes(b[:32])
	v := new(big.Int).SetBytes(b[32:64])
	if b[32] >= 0x80 { // negative: two's complement over 256 bits
		v.Sub(v, new(big.Int).Lsh(big.NewInt(1), 256))
	}
	d := new(big.Int).SetBytes(b[64:96])
	if !c.IsUint64() || d.Cmp(big.NewInt(18)) > 0 {
		return 0, nil, 0, fmt.Errorf("getSummary out of range")
	}
	return c.Uint64(), v, uint8(d.Uint64()), nil
}

// FormatDecimal renders value with decimals places, without trailing
// zeros: (6667, 2) -> "66.67".
func FormatDecimal(value *big.Int, decimals uint8) string {
	neg := value.Sign() < 0
	abs := new(big.Int).Abs(value)
	s := abs.String()
	if decimals > 0 {
		for len(s) <= int(decimals) {
			s = "0" + s
		}
		whole, frac := s[:len(s)-int(decimals)], strings.TrimRight(s[len(s)-int(decimals):], "0")
		s = whole
		if frac != "" {
			s += "." + frac
		}
	}
	if neg {
		s = "-" + s
	}
	return s
}

// DecodeString, DecodeAddressList and DecodeSummary read the return values
// of tokenURI, getClients and getSummary (for the clients' shared vectors,
// clients/testdata/erc8004.json).
func DecodeString(b []byte) (string, error)        { return decodeString(b) }
func DecodeAddressList(b []byte) ([]string, error) { return decodeAddressList(b) }
func DecodeSummary(b []byte) (count uint64, value *big.Int, decimals uint8, err error) {
	return decodeSummary(b)
}
