package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewDiscordTarget(t *testing.T) {
	if d, err := newDiscordTarget("", "", ""); d != nil || err != nil {
		t.Fatalf("no URL, no target: %v %v", d, err)
	}
	if _, err := newDiscordTarget("http://discord.example/hook", "", ""); err == nil {
		t.Fatal("http:// is refused")
	}
	if _, err := newDiscordTarget("https://discord.example/hook", "@vencibo", ""); err == nil {
		t.Fatal("a mention must be a user ID")
	}
	d, err := newDiscordTarget("https://discord.example/hook", "123456789012345678", "")
	if err != nil || !d.events[EventSigningLow] || !d.events[EventChainStalled] || d.events[EventSubmissionConfirmed] {
		t.Fatalf("default events: %v %v", d, err)
	}
	d, _ = newDiscordTarget("https://discord.example/hook", "", "chain_stalled, chain_resumed")
	if !d.events[EventChainResumed] || d.events[EventSigningLow] {
		t.Fatalf("chosen events: %v", d.events)
	}
}

func TestDiscordPayload(t *testing.T) {
	d, _ := newDiscordTarget("https://discord.example/hook", "123456789012345678", "")
	bz, err := d.payload(Event{Name: EventChainStalled, Height: 134_248, Fields: map[string]any{"node": "https://rpc.aethchain.org", "noNewBlockSeconds": 300}})
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Content  string `json:"content"`
		Mentions struct {
			Parse []string `json:"parse"`
			Users []string `json:"users"`
		} `json:"allowed_mentions"`
	}
	if err := json.Unmarshal(bz, &p); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Content, "<@123456789012345678> No new block for 300 seconds: the chain has stopped at 134248") {
		t.Fatalf("content: %q", p.Content)
	}
	if len(p.Mentions.Parse) != 0 || len(p.Mentions.Users) != 1 {
		t.Fatalf("only the operator may be mentioned, never @everyone: %+v", p.Mentions)
	}

	// An event with its own message posts that message.
	long := strings.Repeat("x", 3000)
	bz, _ = d.payload(Event{Name: EventSigningLow, Fields: map[string]any{"message": long}})
	_ = json.Unmarshal(bz, &p)
	if len(p.Content) > 2000 || !strings.HasSuffix(p.Content, "...") {
		t.Fatalf("Discord's 2,000-character limit: %d", len(p.Content))
	}
}

// The deliverer posts chosen events to Discord, beside (not instead of)
// the JSON webhook, and leaves the rest out.
func TestDeliverer_Discord(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bz, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, string(bz))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	d := &deliverer{client: srv.Client(), now: time.Now}
	d.discord = &discordTarget{url: srv.URL, events: map[string]bool{EventSigningLow: true}}
	d.deliver(context.Background(), Event{Name: EventSigningLow, Address: "aether1op", Fields: map[string]any{"message": "aether1op (validator 32487CC2) missed 40 of its last 60 commits."}})
	d.deliver(context.Background(), Event{Name: EventSubmissionConfirmed, Address: "aether1op"})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || !strings.Contains(got[0], "missed 40 of its last 60 commits") {
		t.Fatalf("posted: %v", got)
	}
}
