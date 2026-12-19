package main

import (
	"strings"
	"testing"
)

func TestCheckSendArgs(t *testing.T) {
	const to = "aether1kwlxh672num857rp7g84j46umtv5hk4uuncmukfhjshz0p8fj03sw3jeen"
	const voucher = "ibc/E4D4E4E7F0A7C6A5B0D1E5C9E5C2A1B3D4E5F60718293A4B5C6D7E8F9A0B1C2D"
	for _, ok := range []string{"1000inj", "10000" + voucher} {
		coin, err := checkSendArgs(ok, "channel-516", to)
		if err != nil {
			t.Fatalf("%s: %v", ok, err)
		}
		if coin.String() != ok {
			t.Fatalf("%s read as %s", ok, coin)
		}
	}
	for _, c := range []struct{ amount, channel, to, want string }{
		{"1000inj", "", to, "-send-channel"},
		{"0.5inj", "channel-516", to, "reads as"},
		{"0inj", "channel-516", to, "reads as"},
		{"1000 inj", "channel-516", to, "reads as"},
		{"1000inj", "channel-516", "inj13h7lm3l5dr55kfz6at258u5pf57yw0jnlcz8cd", "not an Aether address"},
		{"1000inj", "channel-516", "aether1kwlxh672num857rp7g84j46umtv5hk4uuncmukfhjshz0p8fj03sw3jeem", "not an Aether address"},
	} {
		_, err := checkSendArgs(c.amount, c.channel, c.to)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q %q %q: got %v, want an error containing %q", c.amount, c.channel, c.to, err, c.want)
		}
	}
}
