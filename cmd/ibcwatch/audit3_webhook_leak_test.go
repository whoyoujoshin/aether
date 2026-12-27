package main

import (
	"bytes"
	"log"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A webhook URL is a secret: whoever has it can post to the alert
// channel. When the POST fails in transport (DNS, a reset, a refused
// connection), net/http's error names the whole URL, and ibcwatch logs
// the error.
func TestAudit3_REL5_WebhookURLStaysOutOfTheLog(t *testing.T) {
	// A port nothing listens on: the connection is refused.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	const secret = "s3cr3t-webhook-token"
	webhook := "http://" + addr + "/api/webhooks/123456/" + secret

	old := discordRetryWait
	discordRetryWait = time.Millisecond
	defer func() { discordRetryWait = old }()

	err = postDiscord(&http.Client{Timeout: 2 * time.Second}, webhook, "hello")
	if err == nil {
		t.Fatal("the POST should have failed")
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(log.Writer())
	log.Printf("discord: %v", err) // what main and round do with it
	if got := buf.String(); strings.Contains(got, secret) || strings.Contains(got, "/api/webhooks") {
		t.Fatalf("the log line names the webhook: %s", got)
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Fatalf("the cause should survive: %v", err)
	}
}
