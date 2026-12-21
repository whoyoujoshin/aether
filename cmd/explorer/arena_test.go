package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
)

const haikuRuling = `{"version":"arbiter:v1","chainId":"aether-1","arbiter":"aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c","jobId":"419605f5dd8bba74","escrowId":1,"buyer":"aether18ekv03uy6a62xcav8cmcyz2ud54kjuz4nzs87w7lxdla24se0fwszhwdm7","seller":"aether19d8stnf8ple9j766487skt5w6w747fnxp3xaes40970kjtgq6yysyxxfs5","amount":"20000uaeth","specHash":"74f9cce1b22d7897778c1d1f6afec4639957b35672a77a8f6caf3195253f0013","deliveryHash":"b14e9a6c87e22aa6db003fd62eee7820df26681d04d8f1806d7c3d2b52764ff2","deliveryTx":"BAA625FE5A3D129D36AD393A2EA7E06C5F3D2A8978D38DED110E08EA501CD4B4","method":"model","model":"claude-opus-5-5","findings":[{"requirement":"One original haiku about proof-of-work mining","met":true,"note":"It covers hashing, miners searching for a nonce, and blocks extending the chain, which is the proof-of-work process. Originality can't be fully verified, but nothing suggests it was copied."},{"requirement":"Exactly three lines","met":true,"note":"The delivery is three lines."},{"requirement":"5-7-5 syllable count","met":true,"note":"Line 1: Hash(1) af-ter(2) hash(1) flies(1) = 5. Line 2: Mi-ners(2) chase(1) a(1) luck-y(2) nonce(1) = 7. Line 3: Block(1) by(1) block(1) chain(1) grows(1) = 5."},{"requirement":"Nothing else delivered","met":true,"note":"The delivery is only the three lines, with no title or extra text."}],"verdict":"release","reasons":"The spec says the haiku is judged right if it has three lines, a 5-7-5 syllable count, and is about mining. The delivery has three lines counting 5, 7 and 5 syllables, and it describes proof-of-work mining: hashing, chasing a nonce, and blocks growing the chain. Nothing extra was included. Every stated requirement is met, so the escrow is released to the seller.","decidedAt":"2026-12-21T04:11:45Z"}`

const haikuHash = "3db7406af0fc66ac5ae3f151c03586f71a03e63c91eebddd03bb461a80d82e4a"
const arbiterAddr = "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c"
const attackerAddr = "aether1attackerxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"

func haikuHire() *jobs.Hire {
	return &jobs.Hire{EscrowID: 1, Seller: "aether19d8stnf8ple9j766487skt5w6w747fnxp3xaes40970kjtgq6yysyxxfs5", Amount: "20000uaeth", Arbiter: arbiterAddr}
}

func haikuTx() *arenaTx {
	msg, _ := json.Marshal(map[string]string{"@type": "/aether.escrow.v1.MsgReleaseEscrow", "sender": arbiterAddr, "id": "1"})
	return &arenaTx{
		Hash: "1B23BD1915FFCE64353D79D2E8B1D6324C224CA2669599B471F777741C4A231E", Height: 263142, Code: 0,
		Memo: "arbiter:v1:419605f5dd8bba74:" + haikuHash, Signer: arbiterAddr,
		MsgTypes: []string{"MsgReleaseEscrow"}, Messages: []json.RawMessage{msg},
	}
}

func TestVerifyArenaRuling_Valid(t *testing.T) {
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling, RulingSHA256: haikuHash, TxHash: haikuTx().Hash}, haikuTx(), haikuHire())
	require.True(t, got.Valid, got.Problems)
}

func TestVerifyArenaRuling_TamperedJSON(t *testing.T) {
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling + " ", RulingSHA256: haikuHash}, haikuTx(), haikuHire())
	require.False(t, got.Valid)
	require.False(t, got.HashMatch)
}

func TestVerifyArenaRuling_StrangerSelfSend(t *testing.T) {
	tx := haikuTx()
	tx.Signer = "aether1strangerxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	tx.MsgTypes = []string{"MsgSend"}
	tx.Messages = []json.RawMessage{[]byte(`{"@type":"/cosmos.bank.v1beta1.MsgSend","sender":"aether1strangerxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}`)}
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling, RulingSHA256: haikuHash}, tx, haikuHire())
	require.False(t, got.Valid)
	require.False(t, got.SignerMatch)
	require.False(t, got.MessageMatch)
}

func TestVerifyArenaRuling_WrongEscrowMessage(t *testing.T) {
	tx := haikuTx()
	tx.Messages = []json.RawMessage{[]byte(`{"@type":"/aether.escrow.v1.MsgReleaseEscrow","sender":"` + arbiterAddr + `","id":"99"}`)}
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling, RulingSHA256: haikuHash}, tx, haikuHire())
	require.False(t, got.Valid)
	require.False(t, got.MessageMatch)
}

func TestVerifyArenaRuling_FailedTx(t *testing.T) {
	tx := haikuTx()
	tx.Code = 5
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling, RulingSHA256: haikuHash}, tx, haikuHire())
	require.False(t, got.Valid)
	require.False(t, got.TxSucceeded)
}

func TestVerifyArenaRuling_CraftedJSONNamesOwnArbiterAndEscrow(t *testing.T) {
	crafted := strings.ReplaceAll(haikuRuling, arbiterAddr, attackerAddr)
	crafted = strings.Replace(crafted, `"escrowId":1`, `"escrowId":99`, 1)
	sum := sha256.Sum256([]byte(crafted))
	hash := hex.EncodeToString(sum[:])
	msg, _ := json.Marshal(map[string]string{"@type": "/aether.escrow.v1.MsgReleaseEscrow", "sender": attackerAddr, "id": "99"})
	tx := &arenaTx{
		Hash: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Height: 1, Code: 0,
		Memo: "arbiter:v1:419605f5dd8bba74:" + hash, Signer: attackerAddr,
		MsgTypes: []string{"MsgReleaseEscrow"}, Messages: []json.RawMessage{msg},
	}
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: crafted, RulingSHA256: hash, TxHash: tx.Hash}, tx, haikuHire())
	require.False(t, got.Valid, got.Problems)
	require.False(t, got.SignerMatch)
	require.False(t, got.MessageMatch)
	require.Contains(t, strings.Join(got.Problems, " "), "hire's arbiter")
}

func TestVerifyArenaRuling_NoHireOnBoard(t *testing.T) {
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling, RulingSHA256: haikuHash}, haikuTx(), nil)
	require.False(t, got.Valid)
	require.Contains(t, strings.Join(got.Problems, " "), "no hire")
}

func TestArenaStatus_EscrowWinsOverPendingRuling(t *testing.T) {
	require.Equal(t, "DELIVERED", arenaStatus(jobs.StateDelivered, jobs.EscrowOpen))
	require.Equal(t, "RELEASE", arenaStatus(jobs.StateDelivered, jobs.EscrowReleased))
	require.Equal(t, "REFUND", arenaStatus(jobs.StateDelivered, jobs.EscrowRefunded))
}

func TestParseUaeth_NoOverflow(t *testing.T) {
	n, ok := parseUaeth("20000uaeth")
	require.True(t, ok)
	require.Equal(t, int64(20000), n)
	n, ok = parseUaeth("0.02 AETH")
	require.True(t, ok)
	require.Equal(t, int64(20000), n)
	_, ok = parseUaeth("999999999999999999999999999999uaeth")
	require.False(t, ok)
}

func TestCheckedBoard_DropsSelfHire(t *testing.T) {
	board := []jobs.Job{{
		ID: "aaaaaaaaaaaaaaaa", Poster: "aether1same",
		Offers: []jobs.Offer{{Seller: "aether1same", Price: "1 AETH"}},
		Hire:   &jobs.Hire{EscrowID: 1, Seller: "aether1same", Amount: "1000000uaeth"},
	}}
	got := checkedBoard(board)
	require.Nil(t, got[0].Hire)
}

func TestComposeArenaBounty(t *testing.T) {
	chainID = "aether-1"
	out, err := composeArenaBounty(arenaComposeRequest{Title: "Ping", Requirements: []string{"Deliver ping"}, Amount: "0.02 AETH"})
	require.NoError(t, err)
	require.True(t, jobs.ValidHash(out.SpecSHA256))
	_, err = composeArenaBounty(arenaComposeRequest{Amount: "1 AETH"})
	require.Error(t, err)
}

func TestVerifyLimitAndMissCache(t *testing.T) {
	lim := newIPLimit(2, time.Minute, 8)
	require.True(t, lim.allow("1.1.1.1"))
	require.True(t, lim.allow("1.1.1.1"))
	require.False(t, lim.allow("1.1.1.1"))
	txMiss.Store("abc", time.Now())
	require.True(t, missedRecently("abc"))
}

func TestRateLimitKey_IPv6Slash64(t *testing.T) {
	require.Equal(t, rateLimitKey("2001:db8:1:2::1"), rateLimitKey("2001:db8:1:2:ffff::9"))
	require.NotEqual(t, rateLimitKey("2001:db8:1:2::1"), rateLimitKey("2001:db8:1:3::1"))
	lim := newIPLimit(1, time.Minute, 8)
	require.True(t, lim.allow("2001:db8:1:2::1"))
	require.False(t, lim.allow("2001:db8:1:2::abcd"))
}

func TestValidTxHash(t *testing.T) {
	require.True(t, validTxHash("1B23BD1915FFCE64353D79D2E8B1D6324C224CA2669599B471F777741C4A231E"))
	require.False(t, validTxHash("abc"))
	require.False(t, validTxHash(strings.Repeat("g", 64)))
	_, err := lookupArenaTx(context.Background(), "not-a-hash")
	require.Error(t, err)
}

func TestBlobLRU_EvictsOverCap(t *testing.T) {
	c := newBlobLRU(10)
	c.Put("a", []byte("12345"))
	c.Put("b", []byte("67890"))
	c.Put("c", []byte("abcde"))
	_, ok := c.Get("a")
	require.False(t, ok)
	got, ok := c.Get("c")
	require.True(t, ok)
	require.Equal(t, []byte("abcde"), got)
}

func TestFlight_FollowerCancels(t *testing.T) {
	f := newFlight()
	started := make(chan struct{})
	release := make(chan struct{})
	go func() {
		_, _ = f.Do(context.Background(), "k", func() (any, error) {
			close(started)
			<-release
			return "ok", nil
		})
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := f.Do(ctx, "k", func() (any, error) { return "no", nil })
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	close(release)
}

func TestNewestHiresAndJobsCap(t *testing.T) {
	var board []jobs.Job
	for i := 0; i < 5; i++ {
		j := jobs.Job{ID: "aaaaaaaaaaaaaaa" + string(rune('0'+i)), Height: int64(i)}
		if i%2 == 0 {
			j.Hire = &jobs.Hire{EscrowID: uint64(i + 1), Seller: "s"}
		}
		board = append(board, j)
	}
	require.Len(t, newestJobs(board, 2), 2)
	require.Equal(t, int64(4), newestJobs(board, 2)[0].Height)
	hires := newestHires(board, 2)
	require.Len(t, hires, 2)
	require.Equal(t, int64(4), hires[0].Height)
}

func TestMissCache_CapsAndSweeps(t *testing.T) {
	c := newMissCache(20*time.Millisecond, 2)
	c.Store("aa", time.Now())
	c.Store("bb", time.Now())
	c.Store("cc", time.Now())
	require.LessOrEqual(t, len(c.hits), 2)
	time.Sleep(30 * time.Millisecond)
	require.False(t, c.Missed("cc"))
}
