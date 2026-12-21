package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
)

const haikuRuling = `{"version":"arbiter:v1","chainId":"aether-1","arbiter":"aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c","jobId":"419605f5dd8bba74","escrowId":1,"buyer":"aether18ekv03uy6a62xcav8cmcyz2ud54kjuz4nzs87w7lxdla24se0fwszhwdm7","seller":"aether19d8stnf8ple9j766487skt5w6w747fnxp3xaes40970kjtgq6yysyxxfs5","amount":"20000uaeth","specHash":"74f9cce1b22d7897778c1d1f6afec4639957b35672a77a8f6caf3195253f0013","deliveryHash":"b14e9a6c87e22aa6db003fd62eee7820df26681d04d8f1806d7c3d2b52764ff2","deliveryTx":"BAA625FE5A3D129D36AD393A2EA7E06C5F3D2A8978D38DED110E08EA501CD4B4","method":"model","model":"claude-opus-5-5","findings":[{"requirement":"One original haiku about proof-of-work mining","met":true,"note":"It covers hashing, miners searching for a nonce, and blocks extending the chain, which is the proof-of-work process. Originality can't be fully verified, but nothing suggests it was copied."},{"requirement":"Exactly three lines","met":true,"note":"The delivery is three lines."},{"requirement":"5-7-5 syllable count","met":true,"note":"Line 1: Hash(1) af-ter(2) hash(1) flies(1) = 5. Line 2: Mi-ners(2) chase(1) a(1) luck-y(2) nonce(1) = 7. Line 3: Block(1) by(1) block(1) chain(1) grows(1) = 5."},{"requirement":"Nothing else delivered","met":true,"note":"The delivery is only the three lines, with no title or extra text."}],"verdict":"release","reasons":"The spec says the haiku is judged right if it has three lines, a 5-7-5 syllable count, and is about mining. The delivery has three lines counting 5, 7 and 5 syllables, and it describes proof-of-work mining: hashing, chasing a nonce, and blocks growing the chain. Nothing extra was included. Every stated requirement is met, so the escrow is released to the seller.","decidedAt":"2026-12-21T04:11:45Z"}`

const haikuHash = "3db7406af0fc66ac5ae3f151c03586f71a03e63c91eebddd03bb461a80d82e4a"
const arbiterAddr = "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c"

func haikuTx() *arenaTx {
	msg, _ := json.Marshal(map[string]string{"@type": "/aether.escrow.v1.MsgReleaseEscrow", "sender": arbiterAddr, "id": "1"})
	return &arenaTx{
		Hash: "1B23BD1915FFCE64353D79D2E8B1D6324C224CA2669599B471F777741C4A231E", Height: 263142, Code: 0,
		Memo: "arbiter:v1:419605f5dd8bba74:" + haikuHash, Signer: arbiterAddr,
		MsgTypes: []string{"MsgReleaseEscrow"}, Messages: []json.RawMessage{msg},
	}
}

func TestVerifyArenaRuling_Valid(t *testing.T) {
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling, RulingSHA256: haikuHash, TxHash: haikuTx().Hash}, haikuTx())
	require.True(t, got.Valid, got.Problems)
}

func TestVerifyArenaRuling_TamperedJSON(t *testing.T) {
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling + " ", RulingSHA256: haikuHash}, haikuTx())
	require.False(t, got.Valid)
	require.False(t, got.HashMatch)
}

func TestVerifyArenaRuling_StrangerSelfSend(t *testing.T) {
	tx := haikuTx()
	tx.Signer = "aether1strangerxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	tx.MsgTypes = []string{"MsgSend"}
	tx.Messages = []json.RawMessage{[]byte(`{"@type":"/cosmos.bank.v1beta1.MsgSend","sender":"aether1strangerxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}`)}
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling, RulingSHA256: haikuHash}, tx)
	require.False(t, got.Valid)
	require.False(t, got.SignerMatch)
	require.False(t, got.MessageMatch)
}

func TestVerifyArenaRuling_WrongEscrowMessage(t *testing.T) {
	tx := haikuTx()
	tx.Messages = []json.RawMessage{[]byte(`{"@type":"/aether.escrow.v1.MsgReleaseEscrow","sender":"` + arbiterAddr + `","id":"99"}`)}
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling, RulingSHA256: haikuHash}, tx)
	require.False(t, got.Valid)
	require.False(t, got.MessageMatch)
}

func TestVerifyArenaRuling_FailedTx(t *testing.T) {
	tx := haikuTx()
	tx.Code = 5
	got := verifyArenaRuling(rulingVerifyRequest{JobID: "419605f5dd8bba74", RulingJSON: haikuRuling, RulingSHA256: haikuHash}, tx)
	require.False(t, got.Valid)
	require.False(t, got.TxSucceeded)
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
	lim := newIPLimit(2, time.Minute)
	require.True(t, lim.allow("1.1.1.1"))
	require.True(t, lim.allow("1.1.1.1"))
	require.False(t, lim.allow("1.1.1.1"))
	txMiss.Store("abc", time.Now())
	require.True(t, missedRecently("abc"))
}
