package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/locshare"
)

// Opt-in pins. An account signs locshare.Claim with its ML-DSA-44 key.
// The explorer checks the signature against the key stored on the account
// (or, until the account has signed anything, against the key its address
// derives from), looks up this connection's country or city, and writes
// the place to --opt-in-locations. That file is separate from
// --node-locations, which a cron job keeps writing; the globe is the two
// merged. The connection's address is a rate-limit key in memory and an
// argument to the lookup. It is not written, not logged, and not returned.

var (
	optInLocationsPath   string
	locationDenylistPath string

	locIPLimit      = 8
	locIPWindow     = 10 * time.Minute
	locAddrLimit    = 6
	locAddrWindow   = time.Hour
	locGlobalLimit  = 60
	locGlobalWindow = time.Minute
	optInMax        = 20_000
	// optInFileMax bounds the opt-in file. A larger file is refused rather
	// than loaded, so a huge one can't set the size of an allocation.
	optInFileMax = 8 << 20
)

var (
	optInMu     sync.Mutex
	locLimiter  = &windowLimiter{seen: map[string]*window{}}
	locRateSalt = func() []byte {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		return b
	}()
)

// onChainKey is the account's signing key. pub is nil when the account
// exists but has not signed a transaction yet.
type onChainKey struct {
	exists bool
	pub    []byte
}

var accountKeyFn = defaultAccountKey

var (
	errAccountMissing = errors.New("open this account on chain before sharing a location")
	errNotAccountKey  = errors.New("the signature isn't from the key that signs for this account")
)

// locationSelfDTO is GET /api/locations/self and the POST reply.
type locationSelfDTO struct {
	Address        string `json:"address"`
	Shared         bool   `json:"shared"`
	OptIn          bool   `json:"optIn"`
	OperatorListed bool   `json:"operatorListed"`
	Precision      string `json:"precision,omitempty"`
	Country        string `json:"country,omitempty"`
	Region         string `json:"region,omitempty"`
	City           string `json:"city,omitempty"`
}

type storedNonce struct {
	Address string `json:"address"`
	Nonce   string `json:"nonce"`
	Exp     int64  `json:"exp"`
}

type optInFile struct {
	Entries []nodeLocationDTO `json:"entries"`
	Hidden  []string          `json:"hidden,omitempty"`
	Nonces  []storedNonce     `json:"nonces,omitempty"`
}

// --- POST /api/locations ---

func handleLocationUpdate(w http.ResponseWriter, r *http.Request) {
	ipKey := locationCallerKey(r)
	if !locLimiter.allow("ip|"+ipKey, locIPLimit, locIPWindow) || !locLimiter.allow("global", locGlobalLimit, locGlobalWindow) {
		writeError(w, http.StatusTooManyRequests, errors.New("too many location updates; try again later"))
		return
	}
	if optInLocationsPath == "" {
		writeError(w, http.StatusServiceUnavailable, errors.New("opt-in locations aren't configured on this explorer"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req locshare.Signed
	if err := dec.Decode(&req); err != nil {
		// Not the decode error: that can quote the body.
		writeError(w, http.StatusBadRequest, errors.New("the request isn't a location update"))
		return
	}
	claim := req.Claim()
	if _, err := parseAetherAccount(claim.Address); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := claim.Validate(time.Now()); err != nil {
		code := http.StatusBadRequest
		if err.Error() == "this request has expired; try again" {
			code = http.StatusUnauthorized
		}
		writeError(w, code, err)
		return
	}
	if !locLimiter.allow("addr|"+claim.Address, locAddrLimit, locAddrWindow) {
		writeError(w, http.StatusTooManyRequests, errors.New("too many location updates; try again later"))
		return
	}
	denied, err := addressDenied(claim.Address)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("the location denylist can't be read"))
		return
	}
	if denied {
		writeError(w, http.StatusForbidden, errors.New("this account can't publish a location"))
		return
	}
	pub, sig, err := decodeLocationSig(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if !(&mldsa.PubKey{Key: pub}).VerifySignature(claim.SigningBytes(), sig) {
		writeError(w, http.StatusUnauthorized, errors.New("the signature doesn't match this request"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	on, err := accountKeyFn(ctx, claim.Address)
	if err != nil {
		writeError(w, http.StatusBadGateway, errors.New("couldn't read that account"))
		return
	}
	if err := keyMatches(on, claim.Address, pub); err != nil {
		code := http.StatusUnauthorized
		if errors.Is(err, errAccountMissing) {
			code = http.StatusForbidden
		}
		writeError(w, code, err)
		return
	}

	var placed locshare.Placed
	var ipText string
	if claim.Action == locshare.ActionSet {
		ip, text := requestPublicIP(r)
		ipText = text
		if ip == nil {
			writeError(w, http.StatusBadRequest, errNoPublicAddress)
			return
		}
		geo, err := geoLookup(ip)
		if err != nil {
			writeGeoErr(w, err)
			return
		}
		placed, err = locshare.Place(geo, claim.Precision, claim.Country, claim.City)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
	}

	op, _ := loadNodeLocations()
	optInMu.Lock()
	defer optInMu.Unlock()
	st, err := readOptIn()
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("couldn't read stored locations"))
		return
	}
	now := time.Now()
	if claim.Action == locshare.ActionSet && !tracks(st, claim.Address) && len(st.Entries)+len(st.Hidden) >= optInMax {
		writeError(w, http.StatusTooManyRequests, errors.New("too many shared locations"))
		return
	}
	if nonceSeen(&st, claim.Address, claim.Nonce, now) {
		writeError(w, http.StatusConflict, errors.New("this request was already used"))
		return
	}
	rememberNonce(&st, claim.Address, claim.Nonce, now.Add(locshare.MaxSkew))
	switch claim.Action {
	case locshare.ActionSet:
		st.Hidden = without(st.Hidden, claim.Address)
		st.Entries = upsertEntry(st.Entries, nodeLocationDTO{
			Address: claim.Address, City: placed.City, Country: placed.Country,
			Region: placed.Region, Lat: placed.Lat, Lon: placed.Lon,
			Precision: placed.Precision, OptIn: true,
		})
	default:
		st.Entries = removeEntry(st.Entries, claim.Address)
		if !containsStr(st.Hidden, claim.Address) {
			st.Hidden = append(st.Hidden, claim.Address)
		}
	}
	if ipText != "" {
		blob, err := json.Marshal(st)
		if err != nil || strings.Contains(string(blob), ipText) {
			writeError(w, http.StatusInternalServerError, errors.New("couldn't save the location"))
			return
		}
	}
	if err := writeOptIn(st); err != nil {
		log.Printf("opt-in locations: save: %v", err)
		writeError(w, http.StatusInternalServerError, errors.New("couldn't save the location"))
		return
	}
	writeJSON(w, http.StatusOK, statusFrom(claim.Address, op, st))
}

func writeGeoErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errGeoNotConfigured):
		writeError(w, http.StatusServiceUnavailable, errors.New("location lookup isn't configured"))
	case errors.Is(err, errNoPublicAddress):
		writeError(w, http.StatusBadRequest, errNoPublicAddress)
	case errors.Is(err, errNoPlace):
		writeError(w, http.StatusBadRequest, errors.New("this connection has no country to publish"))
	default:
		writeError(w, http.StatusBadGateway, errors.New("couldn't place this connection"))
	}
}

// --- GET /api/locations/self?address= ---

func handleLocationSelf(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, errors.New("GET"))
		return
	}
	if !locLimiter.allow("self|"+locationCallerKey(r), 30, time.Minute) {
		writeError(w, http.StatusTooManyRequests, errors.New("too many location lookups; try again later"))
		return
	}
	addr := strings.TrimSpace(r.URL.Query().Get("address"))
	if _, err := parseAetherAccount(addr); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	op, err := loadNodeLocations()
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("couldn't read stored locations"))
		return
	}
	var st optInFile
	if optInLocationsPath != "" {
		optInMu.Lock()
		st, err = readOptIn()
		optInMu.Unlock()
		if err != nil {
			writeError(w, http.StatusInternalServerError, errors.New("couldn't read stored locations"))
			return
		}
	}
	writeJSON(w, http.StatusOK, statusFrom(addr, op, st))
}

func mergedLocations() ([]nodeLocationDTO, error) {
	op, err := loadNodeLocations()
	if err != nil {
		return nil, err
	}
	if optInLocationsPath == "" {
		return op, nil
	}
	optInMu.Lock()
	st, err := readOptIn()
	optInMu.Unlock()
	if err != nil {
		return nil, err
	}
	return mergeLocations(op, st)
}

func mergeLocations(op []nodeLocationDTO, st optInFile) ([]nodeLocationDTO, error) {
	deny, err := denylist()
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, h := range st.Hidden {
		hidden[h] = true
	}
	// len(op)+len(st.Entries) is the allocation size. Two huge lists would
	// wrap that sum and allocate the wrong amount.
	if len(op) > math.MaxInt-len(st.Entries) {
		return nil, errors.New("too many locations to merge")
	}
	out := make([]nodeLocationDTO, 0, len(op)+len(st.Entries))
	index := map[string]int{}
	for _, l := range op {
		// A denylisted address stays where the operator file put it.
		// Anyone else who opted out is left off, including an operator entry.
		if hidden[l.Address] && !deny[l.Address] {
			continue
		}
		l.OptIn = false
		index[l.Address] = len(out)
		out = append(out, l)
	}
	for _, l := range st.Entries {
		if deny[l.Address] || hidden[l.Address] {
			continue
		}
		l.OptIn = true
		if i, ok := index[l.Address]; ok {
			out[i] = l
		} else {
			index[l.Address] = len(out)
			out = append(out, l)
		}
	}
	return out, nil
}

func statusFrom(addr string, op []nodeLocationDTO, st optInFile) locationSelfDTO {
	out := locationSelfDTO{Address: addr}
	hidden := containsStr(st.Hidden, addr)
	var operator *nodeLocationDTO
	for i := range op {
		if op[i].Address == addr {
			operator = &op[i]
			out.OperatorListed = true
		}
	}
	for i := range st.Entries {
		if st.Entries[i].Address == addr && !hidden {
			l := st.Entries[i]
			out.OptIn = true
			out.Shared = true
			out.Precision, out.Country, out.Region, out.City = l.Precision, l.Country, l.Region, l.City
			return out
		}
	}
	if operator != nil && !hidden {
		out.Shared = true
		out.Precision, out.Country, out.Region, out.City = operator.Precision, operator.Country, operator.Region, operator.City
	}
	return out
}

// --- the file ---

func readOptIn() (optInFile, error) {
	fi, err := os.Stat(optInLocationsPath)
	if errors.Is(err, os.ErrNotExist) {
		return optInFile{}, nil
	}
	if err != nil {
		return optInFile{}, err
	}
	if fi.Size() > int64(optInFileMax) {
		return optInFile{}, errors.New("opt-in locations file is too large")
	}
	bz, err := os.ReadFile(optInLocationsPath)
	if err != nil {
		return optInFile{}, err
	}
	if len(bytes.TrimSpace(bz)) == 0 {
		return optInFile{}, nil
	}
	return parseOptIn(bz)
}

func parseOptIn(bz []byte) (optInFile, error) {
	dec := json.NewDecoder(bytes.NewReader(bz))
	dec.DisallowUnknownFields()
	var raw struct {
		Entries []json.RawMessage `json:"entries"`
		Hidden  []string          `json:"hidden"`
		Nonces  []storedNonce     `json:"nonces"`
	}
	if err := dec.Decode(&raw); err != nil {
		return optInFile{}, err
	}
	if len(raw.Entries) > optInMax || len(raw.Hidden) > optInMax || len(raw.Nonces) > 10_000 {
		return optInFile{}, errors.New("too many stored locations")
	}
	entries := make([]nodeLocationDTO, 0, len(raw.Entries))
	for i, e := range raw.Entries {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(e, &m); err != nil {
			return optInFile{}, fmt.Errorf("entry %d: %w", i, err)
		}
		for _, k := range []string{"ip", "host", "remote_ip", "remoteIp", "remote_addr", "remoteAddr"} {
			if _, ok := m[k]; ok {
				return optInFile{}, fmt.Errorf("entry %d: %q is not stored", i, k)
			}
		}
		list, err := parseNodeLocations(append([]byte{'['}, append(e, ']')...))
		if err != nil {
			return optInFile{}, err
		}
		entries = append(entries, list[0])
	}
	return optInFile{Entries: entries, Hidden: raw.Hidden, Nonces: raw.Nonces}, nil
}

func writeOptIn(st optInFile) error {
	if st.Entries == nil {
		st.Entries = []nodeLocationDTO{}
	}
	bz, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := rejectSensitiveKeys(bz); err != nil {
		return err
	}
	bz = append(bz, '\n')
	dir := filepath.Dir(optInLocationsPath)
	tmp, err := os.CreateTemp(dir, ".optin-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	done := false
	defer func() {
		if !done {
			os.Remove(name)
		}
	}()
	if _, err := tmp.Write(bz); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		return err
	}
	if err := os.Rename(name, optInLocationsPath); err != nil {
		return err
	}
	done = true
	return nil
}

func rejectSensitiveKeys(bz []byte) error {
	var v any
	if err := json.Unmarshal(bz, &v); err != nil {
		return err
	}
	var walk func(any) error
	walk = func(x any) error {
		switch t := x.(type) {
		case map[string]any:
			for k, child := range t {
				switch strings.ToLower(k) {
				case "ip", "host", "remote_ip", "remoteip", "remote_addr", "remoteaddr":
					return fmt.Errorf("refusing to store %q", k)
				}
				if err := walk(child); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range t {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(v)
}

// --- denylist ---

var (
	denyMu    sync.Mutex
	denyCache struct {
		path string
		mod  time.Time
		set  map[string]bool
	}
)

func denylist() (map[string]bool, error) {
	denyMu.Lock()
	defer denyMu.Unlock()
	if locationDenylistPath == "" {
		denyCache = struct {
			path string
			mod  time.Time
			set  map[string]bool
		}{}
		return map[string]bool{}, nil
	}
	fi, err := os.Stat(locationDenylistPath)
	if err != nil {
		return nil, err
	}
	if denyCache.path == locationDenylistPath && denyCache.set != nil && fi.ModTime().Equal(denyCache.mod) {
		return denyCache.set, nil
	}
	bz, err := os.ReadFile(locationDenylistPath)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, line := range strings.Split(string(bz), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line != "" {
			set[line] = true
		}
	}
	denyCache.path = locationDenylistPath
	denyCache.mod = fi.ModTime()
	denyCache.set = set
	return set, nil
}

func addressDenied(addr string) (bool, error) {
	set, err := denylist()
	if err != nil {
		return false, err
	}
	return set[addr], nil
}

func resetDenyCache() {
	denyMu.Lock()
	denyCache = struct {
		path string
		mod  time.Time
		set  map[string]bool
	}{}
	denyMu.Unlock()
}

// --- account key ---

func defaultAccountKey(ctx context.Context, address string) (onChainKey, error) {
	conn, err := mineGRPC()
	if err != nil {
		return onChainKey{}, err
	}
	info, err := authtypes.NewQueryClient(conn).AccountInfo(ctx, &authtypes.QueryAccountInfoRequest{Address: address})
	if status.Code(err) == codes.NotFound {
		return onChainKey{}, nil
	}
	if err != nil {
		return onChainKey{}, err
	}
	if info.Info == nil || info.Info.PubKey == nil {
		return onChainKey{exists: true}, nil
	}
	var pk mldsa.PubKey
	if err := pk.Unmarshal(info.Info.PubKey.Value); err != nil || len(pk.Key) != mldsa.PubKeySize {
		return onChainKey{}, errors.New("the account's key isn't an ML-DSA-44 key")
	}
	return onChainKey{exists: true, pub: append([]byte(nil), pk.Key...)}, nil
}

func keyMatches(on onChainKey, address string, pub []byte) error {
	if !on.exists {
		return errAccountMissing
	}
	if len(on.pub) != 0 {
		if !bytes.Equal(on.pub, pub) {
			return errNotAccountKey
		}
		return nil
	}
	derived := sdk.AccAddress((&mldsa.PubKey{Key: pub}).Address()).String()
	if derived != address {
		return errNotAccountKey
	}
	return nil
}

func decodeLocationSig(req locshare.Signed) (pub, sig []byte, err error) {
	pub, err = base64.StdEncoding.DecodeString(req.PubKey)
	if err != nil || len(pub) != mldsa.PubKeySize {
		return nil, nil, errors.New("pubKey must be a base64 ML-DSA-44 public key")
	}
	sig, err = base64.StdEncoding.DecodeString(req.Signature)
	if err != nil || len(sig) != mldsa.SignatureSize {
		return nil, nil, errors.New("signature must be a base64 ML-DSA-44 signature")
	}
	return pub, sig, nil
}

func parseAetherAccount(s string) (string, error) {
	acc, err := sdk.AccAddressFromBech32(s)
	if err != nil || len(acc) != 32 || acc.String() != s {
		return "", errors.New("address must be an aether1 account")
	}
	return s, nil
}

// --- nonces, rate limit, small list helpers ---

func nonceSeen(st *optInFile, address, nonce string, now time.Time) bool {
	pruneNonces(st, now)
	for _, n := range st.Nonces {
		if n.Address == address && n.Nonce == nonce {
			return true
		}
	}
	return false
}

func rememberNonce(st *optInFile, address, nonce string, exp time.Time) {
	st.Nonces = append(st.Nonces, storedNonce{Address: address, Nonce: nonce, Exp: exp.Unix()})
	if len(st.Nonces) > 10_000 {
		st.Nonces = st.Nonces[len(st.Nonces)-10_000:]
	}
}

func pruneNonces(st *optInFile, now time.Time) {
	out := st.Nonces[:0]
	for _, n := range st.Nonces {
		if time.Unix(n.Exp, 0).After(now) {
			out = append(out, n)
		}
	}
	st.Nonces = out
}

func tracks(st optInFile, addr string) bool {
	return containsStr(st.Hidden, addr) || entryIndex(st.Entries, addr) >= 0
}

func entryIndex(entries []nodeLocationDTO, addr string) int {
	for i := range entries {
		if entries[i].Address == addr {
			return i
		}
	}
	return -1
}

func upsertEntry(entries []nodeLocationDTO, l nodeLocationDTO) []nodeLocationDTO {
	if i := entryIndex(entries, l.Address); i >= 0 {
		entries[i] = l
		return entries
	}
	return append(entries, l)
}

func removeEntry(entries []nodeLocationDTO, addr string) []nodeLocationDTO {
	if i := entryIndex(entries, addr); i >= 0 {
		return append(entries[:i], entries[i+1:]...)
	}
	return entries
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func without(list []string, s string) []string {
	if len(list) == 0 {
		return list
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		if v != s {
			out = append(out, v)
		}
	}
	return out
}

// locationCallerKey is a hash of the visitor, so the rate-limit map
// doesn't hold the address itself. The salt is per process.
func locationCallerKey(r *http.Request) string {
	host := callerIP(r)
	if len(host) > 64 || net.ParseIP(host) == nil {
		host = "invalid"
	}
	sum := sha256.Sum256(append(append([]byte{}, locRateSalt...), host...))
	return hex.EncodeToString(sum[:8])
}

// requestPublicIP is the visitor, for the lookup only. The string is the
// canonical form, used to refuse a save that somehow contains it, then dropped.
func requestPublicIP(r *http.Request) (net.IP, string) {
	host := callerIP(r)
	if len(host) > 64 {
		return nil, ""
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil, ""
	}
	return ip, ip.String()
}
