package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Operators told the moment their own validator stops signing. aether-1
// halted at 134,248 when one validator (40.8% of the power) went offline,
// and over an hour passed before its operator was reached. minerwatch
// already noticed (signing_low, chain_stalled); its JSON webhook needed a
// forwarder to reach a person. --discord-webhook posts a sentence per
// event straight to a Discord channel, optionally mentioning the
// operator (--discord-mention), so anyone running a validator can be
// paged with one command:
//
//	MINERWATCH_DISCORD_WEBHOOK=https://discord.com/api/webhooks/... \
//	  minerwatch --address <your miner address> --discord-mention <your Discord user ID>

// discordDefaultEvents are the events about one's own validator and the
// chain, not every find (pow_submission_*) or the network-wide notes.
var discordDefaultEvents = []string{
	EventSigningLow, EventSigningRecovered,
	EventNodeUnreachable, EventNodeRecovered,
	EventChainStalled, EventChainResumed,
	EventValidatorSelected, EventValidatorRemoved, EventMinerBanned,
	EventSelectionAtRisk, EventNoWorkThisEpoch,
	EventBalanceLow, EventBalanceRecovered,
	// Only with --job-poster: work waiting on the poster.
	EventJobOffer, EventJobQuestion, EventJobDelivery,
}

var discordUserID = regexp.MustCompile(`^[0-9]{5,25}$`)

type discordTarget struct {
	url     string
	mention string // a Discord user ID, or ""
	events  map[string]bool
}

func newDiscordTarget(url, mention, events string) (*discordTarget, error) {
	if url == "" {
		return nil, nil
	}
	if !strings.HasPrefix(url, "https://") {
		return nil, fmt.Errorf("--discord-webhook must be an https:// URL")
	}
	if mention != "" && !discordUserID.MatchString(mention) {
		return nil, fmt.Errorf("--discord-mention takes a Discord user ID (digits; Discord: Settings, Advanced, Developer Mode, then right-click your name, Copy User ID)")
	}
	list := discordDefaultEvents
	if events != "" {
		list = strings.Split(events, ",")
	}
	t := &discordTarget{url: url, mention: mention, events: map[string]bool{}}
	for _, e := range list {
		t.events[strings.TrimSpace(e)] = true
	}
	return t, nil
}

// discordText is one event as a sentence: the event's own message when it
// has one, else a sentence made from its fields.
func discordText(e Event) string {
	if m, ok := e.Fields["message"].(string); ok && m != "" {
		return m
	}
	if t, ok := jobText(e); ok {
		return t
	}
	who := e.Address
	if who == "" {
		who = "the chain"
	}
	f := func(k string) any { return e.Fields[k] }
	switch e.Name {
	case EventChainStalled:
		return fmt.Sprintf("No new block for %v seconds: the chain has stopped at %d (as seen from %v). Blocks resume when validators holding over two-thirds of the power are online.", f("noNewBlockSeconds"), e.Height, f("node"))
	case EventChainResumed:
		return fmt.Sprintf("Blocks are moving again: %d, after %v seconds stopped at %v.", e.Height, f("stalledSeconds"), f("stalledAt"))
	case EventNodeUnreachable:
		return fmt.Sprintf("minerwatch can't reach its node (%v) after %v tries (%v); last block seen %d.", f("node"), f("consecutiveFailures"), f("error"), e.Height)
	case EventNodeRecovered:
		return fmt.Sprintf("minerwatch reaches its node again (%v), at %d.", f("node"), e.Height)
	case EventSigningRecovered:
		return fmt.Sprintf("%s is signing again: missed %v of its last %v commits.", who, f("missed"), f("of"))
	case EventValidatorSelected:
		return fmt.Sprintf("%s is a validator for epoch %v.", who, f("epoch"))
	case EventValidatorRemoved:
		return fmt.Sprintf("%s left the validator set (%v) at %d.", who, f("reason"), e.Height)
	case EventMinerBanned:
		return fmt.Sprintf("%s was banned for double-signing at %d; its escrow is burned.", who, e.Height)
	case EventBalanceLow:
		return fmt.Sprintf("%s's balance is low: %v.", who, f("balance"))
	case EventBalanceRecovered:
		return fmt.Sprintf("%s's balance is back above the alert level: %v.", who, f("balance"))
	}
	return fmt.Sprintf("%s: %s at %d.", e.Name, who, e.Height)
}

// discordPayload is the webhook body: the text, at most Discord's 2,000
// characters, mentioning only the operator named, never @everyone.
func (t *discordTarget) payload(e Event) ([]byte, error) {
	text := discordText(e)
	mentions := map[string]any{"parse": []string{}}
	if t.mention != "" {
		text = "<@" + t.mention + "> " + text
		mentions["users"] = []string{t.mention}
	}
	if len(text) > 1990 {
		text = text[:1987] + "..."
	}
	return json.Marshal(map[string]any{"content": text, "allowed_mentions": mentions})
}

func (t *discordTarget) post(ctx context.Context, c *http.Client, e Event) error {
	bz, err := t.payload(e)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(bz))
	if err != nil {
		return withoutURL(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return withoutURL(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("discord answered %s", resp.Status)
	}
	return nil
}
