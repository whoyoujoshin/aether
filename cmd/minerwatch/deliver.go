package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"time"
)

// SignatureHeader carries hex HMAC-SHA256(secret, body), the same
// scheme agentmcp's owner alerts use, so one receiver checks both.
const SignatureHeader = "X-Aether-Signature"

type deliverer struct {
	webhook string
	discord *discordTarget // nil: none
	secret  string
	stdout  io.Writer // one JSON object per line; nil: none
	client  *http.Client
	backoff []time.Duration // waits between webhook attempts
	now     func() time.Time
}

func (d *deliverer) deliver(ctx context.Context, e Event) {
	bz, err := json.Marshal(e.Body(d.now().UTC().Format(time.RFC3339)))
	if err != nil {
		log.Printf("encode %s: %v", e.Name, err)
		return
	}
	if d.stdout != nil {
		fmt.Fprintf(d.stdout, "%s\n", bz)
	}
	if d.discord != nil && d.discord.events[e.Name] {
		d.retry(ctx, e, "discord", func() error { return d.discord.post(ctx, d.client, e) })
	}
	if d.webhook == "" {
		return
	}
	d.retry(ctx, e, "webhook", func() error { return d.post(ctx, e.Name, bz) })
}

// retry calls send until it succeeds or the backoff runs out.
func (d *deliverer) retry(ctx context.Context, e Event, what string, send func() error) {
	for attempt := 0; ; attempt++ {
		err := send()
		if err == nil {
			return
		}
		if attempt >= len(d.backoff) {
			log.Printf("%s %s (%s): giving up: %v", what, e.Name, e.ID(), err)
			return
		}
		log.Printf("%s %s (%s): %v; retrying in %s", what, e.Name, e.ID(), err, d.backoff[attempt])
		select {
		case <-ctx.Done():
			return
		case <-time.After(d.backoff[attempt]):
		}
	}
}

func (d *deliverer) post(ctx context.Context, name string, bz []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.webhook, bytes.NewReader(bz))
	if err != nil {
		return withoutURL(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Aether-Event", name)
	if d.secret != "" {
		req.Header.Set(SignatureHeader, sign(d.secret, bz))
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return withoutURL(err)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// withoutURL keeps only the cause of a net/http transport error. The
// error's own text names the whole URL, and a webhook URL is a secret:
// whoever reads it in a log can post to the channel.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}
