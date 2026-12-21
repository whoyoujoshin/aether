package arena

import (
	"strings"
	"testing"
)

func TestVerifyRuling_ValidHaiku(t *testing.T) {
	d := NewDemo()
	m, err := d.Match(t.Context(), "419605f5dd8bba74")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := d.Tx(t.Context(), m.Ruling.TxHash)
	if err != nil {
		t.Fatal(err)
	}
	got := VerifyRuling(RulingVerifyRequest{
		JobID: m.ID, RulingJSON: m.Ruling.RulingJSON, RulingSHA256: m.Ruling.RulingSHA256,
		TxHash: m.Ruling.TxHash, Memo: m.Ruling.Memo,
	}, tx)
	if !got.Valid || !got.HashMatch || !got.MemoMatch || !got.TxSucceeded {
		t.Fatalf("valid ruling failed: %+v", got)
	}
	if HashRuling(m.Ruling.RulingJSON) != DemoHaikuHash() {
		t.Fatalf("haiku ruling hash %s, want %s", HashRuling(m.Ruling.RulingJSON), DemoHaikuHash())
	}
}

func TestVerifyRuling_TamperedJSON(t *testing.T) {
	d := NewDemo()
	m, _ := d.Match(t.Context(), "419605f5dd8bba74")
	tx, _ := d.Tx(t.Context(), m.Ruling.TxHash)
	tampered := strings.Replace(m.Ruling.RulingJSON, `"verdict":"release"`, `"verdict":"refund"`, 1)
	got := VerifyRuling(RulingVerifyRequest{
		JobID: m.ID, RulingJSON: tampered, RulingSHA256: m.Ruling.RulingSHA256, TxHash: m.Ruling.TxHash,
	}, tx)
	if got.Valid || got.HashMatch {
		t.Fatalf("tampered JSON verified: %+v", got)
	}
}

func TestVerifyRuling_MismatchedMemo(t *testing.T) {
	d := NewDemo()
	m, _ := d.Match(t.Context(), "c95bb3a0054aa3b4")
	tx, _ := d.Tx(t.Context(), m.Ruling.TxHash)
	tx.Memo = "arbiter:v1:c95bb3a0054aa3b4:" + strings.Repeat("0", 64)
	got := VerifyRuling(RulingVerifyRequest{
		JobID: m.ID, RulingJSON: m.Ruling.RulingJSON, RulingSHA256: m.Ruling.RulingSHA256, TxHash: m.Ruling.TxHash,
	}, tx)
	if got.Valid || got.MemoMatch {
		t.Fatalf("mismatched memo verified: %+v", got)
	}
}

func TestVerifyRuling_FailedTx(t *testing.T) {
	d := NewDemo()
	m, _ := d.Match(t.Context(), "419605f5dd8bba74")
	tx, _ := d.Tx(t.Context(), m.Ruling.TxHash)
	tx.Code = 5
	got := VerifyRuling(RulingVerifyRequest{
		JobID: m.ID, RulingJSON: m.Ruling.RulingJSON, RulingSHA256: m.Ruling.RulingSHA256, TxHash: m.Ruling.TxHash,
	}, tx)
	if got.Valid || got.TxSucceeded {
		t.Fatalf("failed tx verified: %+v", got)
	}
}

func TestParseMemo(t *testing.T) {
	id, hash, err := ParseMemo("arbiter:v1:419605f5dd8bba74:3db7406af0fc66ac5ae3f151c03586f71a03e63c91eebddd03bb461a80d82e4a")
	if err != nil || id != "419605f5dd8bba74" || hash != DemoHaikuHash() {
		t.Fatalf("ParseMemo: %s %s %v", id, hash, err)
	}
	if _, _, err := ParseMemo("notary:v1:abcd:1"); err == nil {
		t.Fatal("accepted a notary memo")
	}
}
