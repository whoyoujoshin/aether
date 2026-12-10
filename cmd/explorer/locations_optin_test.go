package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
	"github.com/whoyoujoshin/aether/locshare"
)

func TestOptInLocation(t *testing.T) {
	sk := newTestKey(t)
	addr := sdk.AccAddress(sk.PubKey().Address()).String()
	pub := sk.PubKey().Bytes()
	other := newTestKey(t)

	t.Run("country pin drops the city and the address", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		saw := stubGeo()
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", "")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "203.0.113.77", saw.String(), "the lookup sees the visitor and nothing else keeps it")
		var st locationSelfDTO
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
		require.True(t, st.Shared)
		require.True(t, st.OptIn)
		require.Equal(t, locshare.PrecisionCountry, st.Precision)
		require.Equal(t, "US", st.Country)
		require.Empty(t, st.City)
		bz := readOptInFile(t)
		require.NotContains(t, string(bz), "Chicago")
		require.NotContains(t, string(bz), "41.878")
		list := getLocations(t)
		require.Len(t, list.Locations, 1)
		require.InDelta(t, 39.83, list.Locations[0].Lat, 0.001)
		require.InDelta(t, -98.58, list.Locations[0].Lon, 0.001)
		require.True(t, list.Locations[0].OptIn)
		require.Empty(t, list.Locations[0].City)
	})

	t.Run("city rounds to two decimals", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCity, "", "Springfield")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		bz := readOptInFile(t)
		require.Contains(t, string(bz), "Springfield")
		require.Contains(t, string(bz), "41.88")
		require.Contains(t, string(bz), "-87.63")
		require.NotContains(t, string(bz), "41.878")
		require.NotContains(t, string(bz), "-87.629")
	})

	t.Run("another country is only that country", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCity, "JP", "Chicago")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotContains(t, string(readOptInFile(t)), "Chicago")
		list := getLocations(t)
		require.Equal(t, "JP", list.Locations[0].Country)
		require.Empty(t, list.Locations[0].City)
		require.Equal(t, locshare.PrecisionCountry, list.Locations[0].Precision)
		jp, ok := locshare.LookupCountry("JP")
		require.True(t, ok)
		require.Equal(t, jp.Lat, list.Locations[0].Lat)
		require.Equal(t, jp.Lon, list.Locations[0].Lon)
	})

	t.Run("opt out removes the pin and an operator entry", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		writeOperator(t, `[
			{"address":"`+addr+`","label":"home","city":"Secret","country":"US","region":"N. America","lat":10.5,"lon":20.5,"precision":"country"},
			{"address":"aether1other","label":"other","country":"NL","region":"Europe","lat":52.37,"lon":4.90}
		]`)
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCity, "", "")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		list := getLocations(t)
		require.Len(t, list.Locations, 2)
		var mine nodeLocationDTO
		for _, l := range list.Locations {
			if l.Address == addr {
				mine = l
			}
		}
		require.True(t, mine.OptIn)
		require.InDelta(t, 41.88, mine.Lat, 0.001, "the account's pin replaces the operator's")
		require.NotContains(t, readOptInFile(t), "Secret")

		rec = postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionClear, locshare.PrecisionCountry, "", "")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var st locationSelfDTO
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
		require.False(t, st.Shared)
		require.False(t, st.OptIn)
		list = getLocations(t)
		require.Len(t, list.Locations, 1)
		require.Equal(t, "aether1other", list.Locations[0].Address)
		bz := readOptInFile(t)
		require.NotContains(t, string(bz), "Chicago")
		require.NotContains(t, string(bz), "Secret")
		require.Contains(t, string(bz), addr)
	})

	t.Run("clear works when lookup does not", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		require.Equal(t, http.StatusOK, postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", ""))).Code)
		geoLookup = func(net.IP) (locshare.Geo, error) { return locshare.Geo{}, errGeoNotConfigured }
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionClear, locshare.PrecisionCountry, "", "")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Empty(t, getLocations(t).Locations)
	})

	t.Run("bad signature", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		body := signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", ""))
		sig, err := base64.StdEncoding.DecodeString(body.Signature)
		require.NoError(t, err)
		sig[len(sig)-1] ^= 0xff
		body.Signature = base64.StdEncoding.EncodeToString(sig)
		rec := postLocation(t, body)
		require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
		_, statErr := os.Stat(optInLocationsPath)
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("tampered precision", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		body := signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", ""))
		body.Precision = locshare.PrecisionCity
		rec := postLocation(t, body)
		require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
		_, statErr := os.Stat(optInLocationsPath)
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("stored key required once the account has one", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		body := signLocation(t, other, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", ""))
		rec := postLocation(t, body)
		require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
		_, statErr := os.Stat(optInLocationsPath)
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("address key until one is stored", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(nil, true)
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", "")))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		body := signLocation(t, other, claim(addr, locshare.ActionClear, locshare.PrecisionCountry, "", ""))
		rec = postLocation(t, body)
		require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
		require.NotEmpty(t, getLocations(t).Locations, "a different key can't opt the account out")
	})

	t.Run("account must be on chain", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(nil, false)
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", "")))
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		_, statErr := os.Stat(optInLocationsPath)
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("expired and replayed", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		old := claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", "")
		old.Timestamp = time.Now().Add(-10 * time.Minute).Unix()
		rec := postLocation(t, signLocation(t, sk, old))
		require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())

		body := signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", ""))
		require.Equal(t, http.StatusOK, postLocation(t, body).Code)
		rec = postLocation(t, body)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		require.Len(t, getLocations(t).Locations, 1)
	})

	t.Run("denylist", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		writeOperator(t, `[{"address":"`+addr+`","label":"founder","country":"US","region":"N. America","lat":39.8,"lon":-98.6,"precision":"country"}]`)
		path := filepath.Join(filepath.Dir(optInLocationsPath), "deny.txt")
		require.NoError(t, os.WriteFile(path, []byte("# founder\n"+addr+"\n"), 0o644))
		locationDenylistPath = path
		resetDenyCache()
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionClear, locshare.PrecisionCountry, "", "")))
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		list := getLocations(t)
		require.Len(t, list.Locations, 1)
		require.Equal(t, addr, list.Locations[0].Address)
		require.False(t, list.Locations[0].OptIn)
		_, statErr := os.Stat(optInLocationsPath)
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("ip field is refused and not stored", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		raw := `{"address":"` + addr + `","action":"set","precision":"country","ip":"203.0.113.77","timestamp":1,"nonce":"0123456789abcdef0123456789abcdef","pubKey":"aa","signature":"bb"}`
		rec := postLocation(t, raw)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "203.0.113.77")
		_, statErr := os.Stat(optInLocationsPath)
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("rate limit", func(t *testing.T) {
		resetOptIn(t)
		useChainKey(pub, true)
		locIPLimit = 2
		require.Equal(t, http.StatusOK, postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", ""))).Code)
		require.Equal(t, http.StatusOK, postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionClear, locshare.PrecisionCountry, "", ""))).Code)
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", "")))
		require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	})

	t.Run("not configured", func(t *testing.T) {
		resetOptIn(t)
		optInLocationsPath = ""
		rec := postLocation(t, signLocation(t, sk, claim(addr, locshare.ActionSet, locshare.PrecisionCountry, "", "")))
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	})
}

func TestOptInFileRefusesAnAddressField(t *testing.T) {
	resetOptIn(t)
	require.NoError(t, os.WriteFile(optInLocationsPath, []byte(`{"entries":[{"address":"aether1x","country":"US","region":"N. America","lat":1,"lon":2,"ip":"203.0.113.50"}]}`), 0o644))
	rec := httptest.NewRecorder()
	handleLocations(rec, httptest.NewRequest(http.MethodGet, "/api/locations", nil))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NotContains(t, rec.Body.String(), "203.0.113.50")
	require.Contains(t, rec.Body.String(), "ip")
}

func TestOptInFileRefusesAnOversizedFile(t *testing.T) {
	resetOptIn(t)
	optInFileMax = 32
	require.NoError(t, os.WriteFile(optInLocationsPath, bytes.Repeat([]byte("x"), 64), 0o644))
	rec := httptest.NewRecorder()
	handleLocations(rec, httptest.NewRequest(http.MethodGet, "/api/locations", nil))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, rec.Body.String(), "too large")
	require.NotContains(t, rec.Body.String(), "xxxx")
}

func TestLookupGeoIPDoesNotEchoTheAddress(t *testing.T) {
	orig := geoDBPath
	geoDBPath = ""
	t.Cleanup(func() { geoDBPath = orig })
	_, err := lookupGeoIP(net.ParseIP("192.168.1.50"))
	require.ErrorIs(t, err, errNoPublicAddress)
	require.NotContains(t, err.Error(), "192.168")
	_, err = lookupGeoIP(net.ParseIP("203.0.113.10"))
	require.ErrorIs(t, err, errGeoNotConfigured)
	require.NotContains(t, err.Error(), "203.0.113")
}

// --- helpers ---

func newTestKey(t *testing.T) *mldsa.PrivKey {
	t.Helper()
	sk, err := mldsa.GenPrivKey()
	require.NoError(t, err)
	return sk
}

var optInLog *bytes.Buffer

func resetOptIn(t *testing.T) {
	t.Helper()
	origPath, origDeny, origOp, origGeo := optInLocationsPath, locationDenylistPath, nodeLocationsPath, geoDBPath
	origLookup, origKey, origLim := geoLookup, accountKeyFn, locLimiter
	origIP, origMax, origFileMax := locIPLimit, optInMax, optInFileMax
	buf := &bytes.Buffer{}
	optInLog = buf
	log.SetOutput(buf)
	t.Cleanup(func() {
		optInLocationsPath, locationDenylistPath, nodeLocationsPath, geoDBPath = origPath, origDeny, origOp, origGeo
		geoLookup, accountKeyFn, locLimiter = origLookup, origKey, origLim
		locIPLimit, optInMax, optInFileMax = origIP, origMax, origFileMax
		log.SetOutput(os.Stderr)
		optInLog = nil
		locations.Lock()
		locations.mod = time.Time{}
		locations.list = nil
		locations.err = nil
		locations.Unlock()
		resetDenyCache()
	})
	dir := t.TempDir()
	optInLocationsPath = filepath.Join(dir, "optin.json")
	locationDenylistPath = ""
	nodeLocationsPath = ""
	geoDBPath = ""
	locLimiter = &windowLimiter{seen: map[string]*window{}}
	locIPLimit = 8
	optInMax = 20_000
	optInFileMax = 8 << 20
	stubGeo()
	locations.Lock()
	locations.mod = time.Time{}
	locations.list = nil
	locations.err = nil
	locations.Unlock()
	resetDenyCache()
}

type sawIP struct{ ip string }

func (s *sawIP) String() string { return s.ip }

func stubGeo() *sawIP {
	saw := &sawIP{}
	geoLookup = func(ip net.IP) (locshare.Geo, error) {
		if ip != nil {
			saw.ip = ip.String()
		}
		return locshare.Geo{Country: "US", City: "Chicago", Lat: 41.878113, Lon: -87.629798}, nil
	}
	return saw
}

func useChainKey(pub []byte, exists bool) {
	accountKeyFn = func(context.Context, string) (onChainKey, error) {
		if !exists {
			return onChainKey{}, nil
		}
		return onChainKey{exists: true, pub: append([]byte(nil), pub...)}, nil
	}
}

var claimN int

func claim(addr, action, precision, country, city string) locshare.Claim {
	claimN++
	return locshare.Claim{
		Address: addr, Action: action, Precision: precision,
		Country: country, City: city,
		Timestamp: time.Now().Unix(),
		Nonce:     fmt.Sprintf("%032x", claimN),
	}
}

func signLocation(t *testing.T, sk *mldsa.PrivKey, c locshare.Claim) locshare.Signed {
	t.Helper()
	sig, err := sk.Sign(c.SigningBytes())
	require.NoError(t, err)
	return locshare.Signed{
		Address: c.Address, Action: c.Action, Precision: c.Precision,
		Country: c.Country, City: c.City, Timestamp: c.Timestamp, Nonce: c.Nonce,
		PubKey:    base64.StdEncoding.EncodeToString(sk.PubKey().Bytes()),
		Signature: base64.StdEncoding.EncodeToString(sig),
	}
}

func postLocation(t *testing.T, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	switch b := body.(type) {
	case string:
		buf.WriteString(b)
	default:
		require.NoError(t, json.NewEncoder(&buf).Encode(b))
	}
	req := httptest.NewRequest(http.MethodPost, "/api/locations", &buf)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.2, 203.0.113.77")
	rec := httptest.NewRecorder()
	handleLocations(rec, req)
	require.NotContains(t, rec.Body.String(), "203.0.113.77")
	require.NotContains(t, rec.Body.String(), "198.51.100.2")
	if optInLog != nil {
		require.NotContains(t, optInLog.String(), "203.0.113.77")
		require.NotContains(t, optInLog.String(), "198.51.100.2")
	}
	if optInLocationsPath != "" {
		if bz, err := os.ReadFile(optInLocationsPath); err == nil {
			require.NotContains(t, string(bz), "203.0.113.77", "stored locations")
			require.NotContains(t, string(bz), "198.51.100.2", "stored locations")
			require.NotContains(t, string(bz), `"ip"`)
			require.NotContains(t, string(bz), `"host"`)
			require.NotContains(t, string(bz), `"remote_ip"`)
		}
	}
	locLimiter.mu.Lock()
	for k := range locLimiter.seen {
		require.NotContains(t, k, "203.0.113")
		require.NotContains(t, k, "198.51")
	}
	locLimiter.mu.Unlock()
	return rec
}

func getLocations(t *testing.T) nodeLocationsResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	handleLocations(rec, httptest.NewRequest(http.MethodGet, "/api/locations", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out nodeLocationsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.NotContains(t, rec.Body.String(), "203.0.113")
	return out
}

func readOptInFile(t *testing.T) []byte {
	t.Helper()
	bz, err := os.ReadFile(optInLocationsPath)
	require.NoError(t, err)
	return bz
}

func writeOperator(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "operators.json")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	nodeLocationsPath = path
	locations.Lock()
	locations.mod = time.Time{}
	locations.list = nil
	locations.err = nil
	locations.Unlock()
}
