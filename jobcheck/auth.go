package jobcheck

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// mac is HMAC-SHA256(secret, time + "\n" + method + "\n" + path + "\n" + body).
func mac(secret []byte, unix int64, method, path string, body []byte) string {
	m := hmac.New(sha256.New, secret)
	fmt.Fprintf(m, "%d\n%s\n%s\n", unix, method, path)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// SignRequest sets the timestamp and MAC headers on r for body.
func SignRequest(secret []byte, r *http.Request, body []byte, now time.Time) {
	unix := now.Unix()
	r.Header.Set(headerTime, strconv.FormatInt(unix, 10))
	r.Header.Set(headerMAC, mac(secret, unix, r.Method, r.URL.Path, body))
}

// CheckRequest verifies the timestamp and MAC. It fails closed: a missing
// header, a skew past maxSkew, or a wrong MAC is an error.
func CheckRequest(secret []byte, r *http.Request, body []byte, now time.Time, maxSkew time.Duration) error {
	if len(secret) == 0 {
		return fmt.Errorf("no shared secret")
	}
	ts := r.Header.Get(headerTime)
	got := r.Header.Get(headerMAC)
	if ts == "" || got == "" {
		return fmt.Errorf("missing %s or %s", headerTime, headerMAC)
	}
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return fmt.Errorf("malformed timestamp")
	}
	skew := now.Sub(time.Unix(unix, 0))
	if skew < 0 {
		skew = -skew
	}
	if skew > maxSkew {
		return fmt.Errorf("request timestamp is outside the allowed skew")
	}
	want := mac(secret, unix, r.Method, r.URL.Path, body)
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return fmt.Errorf("request MAC is invalid")
	}
	return nil
}
