package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/locshare"
)

// The Mine tab and Settings checkbox. Signing happens here; the explorer
// sees this computer's address, places it, and keeps the place. This
// process doesn't send an IP header and doesn't log the request.

var locationHTTP = &http.Client{Timeout: 20 * time.Second}

func handleLocation(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		handleLocationGet(w, r)
	case http.MethodPost:
		handleLocationPost(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, errors.New("GET or POST"))
	}
}

func handleLocationGet(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, errors.New("missing 'name' query parameter"))
		return
	}
	if explorerURL == "" {
		writeError(w, http.StatusServiceUnavailable, errors.New("this wallet has no explorer configured, so it can't publish a location"))
		return
	}
	wal, err := readWallet() // a read: not use for the auto-lock
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	acc, err := wal.GetAccount(name)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("no account %q", name))
		return
	}
	code, body, err := explorerCall(http.MethodGet, strings.TrimRight(explorerURL, "/")+"/api/locations/self?address="+acc.Address, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, errors.New("the explorer isn't answering"))
		return
	}
	writeExplorer(w, code, body)
}

type locationPost struct {
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	Precision string `json:"precision"`
	Country   string `json:"country"`
	City      string `json:"city"`
}

func handleLocationPost(w http.ResponseWriter, r *http.Request) {
	if explorerURL == "" {
		writeError(w, http.StatusServiceUnavailable, errors.New("this wallet has no explorer configured, so it can't publish a location"))
		return
	}
	var req locationPost
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid request body"))
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, errors.New("missing name"))
		return
	}
	if req.Precision == "" {
		req.Precision = locshare.PrecisionCountry
	}
	if req.Precision != locshare.PrecisionCity && req.Precision != locshare.PrecisionCountry {
		writeError(w, http.StatusBadRequest, errors.New(`precision is "country" or "city"`))
		return
	}
	req.Country = strings.ToUpper(strings.TrimSpace(req.Country))
	if req.Country != "" && (len(req.Country) != 2 || strings.Trim(req.Country, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "") {
		writeError(w, http.StatusBadRequest, errors.New("country is a two-letter code, or empty"))
		return
	}
	city, err := locshare.CleanCity(req.City)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Precision == locshare.PrecisionCountry {
		city = ""
	}
	wal, err := newWallet()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	acc, err := wal.GetAccount(req.Name)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("no account %q", req.Name))
		return
	}
	action := locshare.ActionClear
	if req.Enabled {
		action = locshare.ActionSet
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	claim := locshare.Claim{
		Address: acc.Address, Action: action, Precision: req.Precision,
		Country: req.Country, City: city,
		Timestamp: time.Now().Unix(), Nonce: hex.EncodeToString(nonce[:]),
	}
	if err := claim.Validate(time.Now()); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	sig, pub, err := wal.SignBytes(req.Name, claim.SigningBytes())
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("signing the location failed: %w", err))
		return
	}
	body, err := json.Marshal(locshare.Signed{
		Address: claim.Address, Action: claim.Action, Precision: claim.Precision,
		Country: claim.Country, City: claim.City, Timestamp: claim.Timestamp, Nonce: claim.Nonce,
		PubKey:    base64.StdEncoding.EncodeToString(pub),
		Signature: base64.StdEncoding.EncodeToString(sig),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	code, resp, err := explorerCall(http.MethodPost, strings.TrimRight(explorerURL, "/")+"/api/locations", body)
	if err != nil {
		writeError(w, http.StatusBadGateway, errors.New("the explorer isn't answering"))
		return
	}
	writeExplorer(w, code, resp)
}

func explorerCall(method, url string, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := locationHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	bz, err := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, bz, nil
}

func writeExplorer(w http.ResponseWriter, code int, body []byte) {
	if code >= 200 && code < 300 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write(body)
		return
	}
	var env struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &env)
	if env.Error == "" {
		env.Error = "the explorer refused the location"
	}
	if code < 400 || code > 599 {
		code = http.StatusBadGateway
	}
	writeError(w, code, errors.New(env.Error))
}
