package main

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A transport failure towards the webhook must not put its URL, a
// secret, into the error the deliverer logs.
func TestAudit3_REL5_WebhookURLStaysOutOfTheError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	const secret = "s3cr3t-webhook-token"
	d := &deliverer{client: &http.Client{Timeout: 2 * time.Second}, now: time.Now}
	d.webhook = "http://" + addr + "/hooks/" + secret
	err = d.post(context.Background(), "x", []byte("{}"))
	if err == nil {
		t.Fatal("the POST should have failed")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the error names the webhook: %v", err)
	}
}
