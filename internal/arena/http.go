package arena

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	httpTimeout  = 15 * time.Second
	maxBodyBytes = 2 << 20
	listTTL      = 20 * time.Second
	detailTTL    = 15 * time.Second
	rulingTTL    = 30 * time.Second
	blobTTL      = 24 * time.Hour
	txTTL        = 24 * time.Hour
)

// HTTP is a bounded JSON client. It never talks to CometBFT tx_search.
type HTTP struct {
	Client *http.Client
	Cache  *Cache
}

func NewHTTP(cache *Cache) *HTTP {
	return &HTTP{
		Client: &http.Client{Timeout: httpTimeout},
		Cache:  cache,
	}
}

func (h *HTTP) GetJSON(ctx context.Context, url, cacheKey string, ttl time.Duration, dest any) error {
	if cacheKey != "" {
		if v, ok := h.Cache.Get(cacheKey, ttl); ok {
			b, _ := json.Marshal(v)
			return json.Unmarshal(b, dest)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "aether-arena/1.0")
	res, err := h.Client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBodyBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxBodyBytes {
		return fmt.Errorf("%s: response larger than %d bytes", url, maxBodyBytes)
	}
	if res.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("%s: HTTP %d", url, res.StatusCode)
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	if cacheKey != "" {
		var stored any
		_ = json.Unmarshal(body, &stored)
		h.Cache.Put(cacheKey, stored)
	}
	return nil
}

func (h *HTTP) GetBytes(ctx context.Context, url, cacheKey string, ttl time.Duration, max int) ([]byte, error) {
	if cacheKey != "" {
		if v, ok := h.Cache.Get(cacheKey, ttl); ok {
			if b, ok := v.([]byte); ok {
				return b, nil
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "aether-arena/1.0")
	res, err := h.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, errNotFound
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, res.StatusCode)
	}
	if max <= 0 {
		max = maxBodyBytes
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > max {
		return nil, fmt.Errorf("%s: body larger than %d bytes", url, max)
	}
	if cacheKey != "" {
		h.Cache.Put(cacheKey, body)
	}
	return body, nil
}

func (h *HTTP) PostJSON(ctx context.Context, url string, payload, dest any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(b)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "aether-arena/1.0")
	res, err := h.Client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBodyBytes+1))
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("%s: HTTP %d", url, res.StatusCode)
	}
	if dest == nil {
		return nil
	}
	return json.Unmarshal(body, dest)
}

type notFoundError struct{}

func (notFoundError) Error() string { return "not found" }

var errNotFound = notFoundError{}

func isNotFound(err error) bool {
	_, ok := err.(notFoundError)
	return ok
}

func trimSlash(s string) string { return strings.TrimRight(s, "/") }
