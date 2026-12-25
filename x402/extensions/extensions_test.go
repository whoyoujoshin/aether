package extensions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const (
	payer   = "aether1xwh5gjfav8kymz9duc9g5u29gt5d3k4qzx0tmjkhdtt73sez43wqtevt5t"
	seller  = "aether15sneatj842n5zldxys68jksprn9sajrs7l6kv3k3sx64qz5f92dqf0kqx6"
	agent   = "aether16nctck3fmcrt2y8e4fpg78hdh2fxqy44j8l00fgcuam20jdarqjqvmsvyk"
	owner   = "aether1fsgzj6t7udv8zhf6zj32mkqhcjcpv52yph5qsdcl0qt94jgdckqs84h2zk"
	denied  = "aether1vttvyvcqxmmyhnm3h9tezapad3mu8rsd0jxtah9u2fw803tu7rhq4twrhu"
	arbiter = MainnetArbiter
)

func TestAddresses(t *testing.T) {
	for _, a := range []string{payer, seller, agent, owner, denied, arbiter, JobBoardAddress, EscrowModuleAccount} {
		if !ValidAddress(a) {
			t.Errorf("%s should be valid", a)
		}
	}
	for _, a := range []string{"", "cosmos1abc", "AETHER1XWH5GJFAV8KYMZ9DUC9G5U29GT5D3K4QZX0TMJKHDTT73SEZ43WQTEVT5T", "aether1notanaddress"} {
		if ValidAddress(a) {
			t.Errorf("%s should be invalid", a)
		}
	}
}

func TestEscrowedOfferMapsToCreate(t *testing.T) {
	info := &EscrowedInfo{
		Provider: ProviderAetherEscrow, AgreementID: "42", Nonce: "ord_01J9Z3K7Q8X2M4N6",
		Network: NetworkMainnet, Asset: AssetUAETH, Amount: "2000000", PayTo: seller,
		EscrowContract: EscrowModuleAccount, ExpiresAt: 1798122124, Payer: payer,
		Conditions: []EscrowCondition{
			{Type: "arbiter", Arbiter: arbiter},
			{Type: "onExpiry", OnExpiry: "release"},
			{Type: "job", JobID: "0123456789abcdef"},
		},
	}
	got, err := OfferToEscrows(info)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Terms != "job:0123456789abcdef" || got[0].OnExpiry != "release" || got[0].Arbiter != arbiter {
		t.Fatalf("mapped %+v", got)
	}
	back, err := EscrowToOffer(got[0], "42", "ord_01J9Z3K7Q8X2M4N6", NetworkMainnet)
	if err != nil {
		t.Fatal(err)
	}
	if back.PayTo != seller || back.Amount != "2000000" || back.Payer != payer {
		t.Fatalf("round trip %+v", back)
	}
}

func TestEscrowedRejectsUnknownFieldAndBadArbiter(t *testing.T) {
	_, err := ParseEscrowed([]byte(`{"provider":"aether-escrow","agreementId":"1","nonce":"ord_01J9Z3K7","network":"cosmos:aether-1","asset":"uaeth","amount":"1","payTo":"` + seller + `","extra":true}`))
	if err == nil {
		t.Fatal("unknown field must fail")
	}
	info := &EscrowedInfo{
		Provider: ProviderAetherEscrow, AgreementID: "1", Nonce: "ord_01J9Z3K7",
		Network: NetworkMainnet, Asset: AssetUAETH, Amount: "1", PayTo: seller, Payer: payer,
		Conditions: []EscrowCondition{{Type: "arbiter", Arbiter: seller}},
	}
	if err := ValidateEscrowed(info); err == nil {
		t.Fatal("arbiter equal to payTo must fail")
	}
}

func TestSpendingCheckOrder(t *testing.T) {
	exp := int64(100)
	p := &Policy{PerTxMax: "1000", PerWindowMax: "1500", WindowSecs: 60, AllowList: []string{seller}, DenyList: []string{denied}, Expiry: &exp}
	if err := CheckPolicy(p, Spend{Amount: "10", Payee: seller, Now: 100, SpentInWindow: "0"}); err == nil {
		t.Fatal("expiry is inclusive")
	}
	p.Expiry = nil
	if err := CheckPolicy(p, Spend{Amount: "10", Payee: denied, Now: 1, SpentInWindow: "0"}); err == nil {
		t.Fatal("deny")
	}
	if err := CheckPolicy(p, Spend{Amount: "10", Payee: owner, Now: 1, SpentInWindow: "0"}); err == nil {
		t.Fatal("allow")
	}
	if err := CheckPolicy(p, Spend{Amount: "1001", Payee: seller, Now: 1, SpentInWindow: "0"}); err == nil {
		t.Fatal("per tx")
	}
	if err := CheckPolicy(p, Spend{Amount: "600", Payee: seller, Now: 1, SpentInWindow: "1000"}); err == nil {
		t.Fatal("window")
	}
	if err := CheckPolicy(p, Spend{Amount: "500", Payee: seller, Now: 1, SpentInWindow: "1000"}); err != nil {
		t.Fatal(err)
	}
}

func TestMandateRoundTrip(t *testing.T) {
	m := MandateBind{Owner: owner, Agent: agent, MaxPerPayment: "50000", MaxTotal: "200000", PayTo: []string{seller}, NotBefore: 10, Expires: 100}
	p, err := MandateToPolicy(m)
	if err != nil {
		t.Fatal(err)
	}
	back, err := PolicyToMandate(p, owner, agent, 10)
	if err != nil {
		t.Fatal(err)
	}
	if back.MaxPerPayment != "50000" || back.MaxTotal != "200000" || back.Expires != 100 {
		t.Fatalf("%+v", back)
	}
}

func TestWorkJobOfferHireDeliveryRuling(t *testing.T) {
	spec := json.RawMessage(`{"title":"Translate a page","description":"English to French, one page."}`)
	job := &WorkInfo{Kind: "job", Network: NetworkMainnet, Poster: payer, Spec: spec}
	act, err := WorkToBoard(job)
	if err != nil {
		t.Fatal(err)
	}
	if act.To != JobBoardAddress || act.Amount != "1" || act.Memo[:9] != "job-post:" {
		t.Fatalf("%+v", act)
	}
	offer := &WorkInfo{Kind: "offer", Network: NetworkMainnet, JobID: "0123456789abcdef", Seller: seller, Price: "1.5 AETH", Note: "tomorrow"}
	act, err = WorkToBoard(offer)
	if err != nil {
		t.Fatal(err)
	}
	if act.Memo != "job-offer:0123456789abcdef:1.5 AETH:tomorrow" {
		t.Fatalf("memo %s", act.Memo)
	}
	hire := &WorkInfo{Kind: "hire", Network: NetworkMainnet, JobID: "0123456789abcdef", Poster: payer, Seller: seller, Arbiter: arbiter, Amount: "1500000", Asset: AssetUAETH, ExpiresAt: 1798122124}
	esc, err := WorkToHire(hire)
	if err != nil {
		t.Fatal(err)
	}
	if esc.Terms != "job:0123456789abcdef" || esc.OnExpiry != "release" {
		t.Fatalf("%+v", esc)
	}
	del := &WorkInfo{Kind: "delivery", Network: NetworkMainnet, JobID: "0123456789abcdef", Seller: seller, WorkHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	act, err = WorkToBoard(del)
	if err != nil {
		t.Fatal(err)
	}
	if act.Memo != "job-deliver:0123456789abcdef:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("%s", act.Memo)
	}
	ruling := &WorkInfo{Kind: "ruling", Network: NetworkMainnet, JobID: "0123456789abcdef", Arbiter: arbiter, EscrowID: 7, Outcome: "release"}
	st, err := WorkToRuling(ruling)
	if err != nil {
		t.Fatal(err)
	}
	if st.Action != "release" || st.ID != 7 {
		t.Fatalf("%+v", st)
	}
}

type vectorFile struct {
	Vectors []vector `json:"vectors"`
}

type vector struct {
	ID        string          `json:"id"`
	Extension string          `json:"extension"`
	Op        string          `json:"op"`
	Input     json.RawMessage `json:"input"`
	OK        bool            `json:"ok"`
	Reason    string          `json:"reason,omitempty"`
	Mapped    json.RawMessage `json:"mapped,omitempty"`
}

func TestVectors(t *testing.T) {
	bz, err := os.ReadFile(filepath.Join("testdata", "vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file vectorFile
	if err := json.Unmarshal(bz, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Vectors) == 0 {
		t.Fatal("no vectors")
	}
	for _, v := range file.Vectors {
		t.Run(v.ID, func(t *testing.T) {
			got, err := runVector(v)
			if v.OK {
				if err != nil {
					t.Fatalf("want ok: %v", err)
				}
				if len(v.Mapped) > 0 {
					want := canon(t, v.Mapped)
					have := canon(t, got)
					if want != have {
						t.Fatalf("mapped\nwant %s\nhave %s", want, have)
					}
				}
				return
			}
			if err == nil {
				t.Fatal("want refusal")
			}
			if v.Reason != "" {
				if e, ok := err.(*Error); !ok || e.Reason != v.Reason {
					t.Fatalf("reason %v, want %s", err, v.Reason)
				}
			}
		})
	}
}

func canon(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func runVector(v vector) ([]byte, error) {
	switch v.Extension {
	case ExtensionEscrowed:
		switch v.Op {
		case "parse":
			info, err := ParseEscrowed(v.Input)
			if err != nil {
				return nil, err
			}
			return json.Marshal(info)
		case "map":
			info, err := ParseEscrowed(v.Input)
			if err != nil {
				return nil, err
			}
			got, err := OfferToEscrows(info)
			if err != nil {
				return nil, err
			}
			return json.Marshal(got)
		case "settle":
			var in struct {
				Action string `json:"action"`
				Sender string `json:"sender"`
				ID     uint64 `json:"id"`
			}
			if err := decodeStrict(v.Input, &in); err != nil {
				return nil, err
			}
			got, err := SettlementToEscrow(in.Action, in.Sender, in.ID)
			if err != nil {
				return nil, err
			}
			return json.Marshal(got)
		}
	case ExtensionSpending:
		switch v.Op {
		case "parse":
			info, err := ParseSpending(v.Input)
			if err != nil {
				return nil, err
			}
			return json.Marshal(info)
		case "check":
			var in struct {
				Policy Policy `json:"policy"`
				Spend  Spend  `json:"spend"`
			}
			if err := decodeStrict(v.Input, &in); err != nil {
				return nil, err
			}
			if err := CheckPolicy(&in.Policy, in.Spend); err != nil {
				return nil, err
			}
			return []byte(`{"ok":true}`), nil
		case "mandate":
			var m MandateBind
			if err := decodeStrict(v.Input, &m); err != nil {
				return nil, err
			}
			p, err := MandateToPolicy(m)
			if err != nil {
				return nil, err
			}
			return json.Marshal(p)
		}
	case ExtensionWork:
		switch v.Op {
		case "parse":
			info, err := ParseWork(v.Input)
			if err != nil {
				return nil, err
			}
			return json.Marshal(info)
		case "board":
			info, err := ParseWork(v.Input)
			if err != nil {
				return nil, err
			}
			got, err := WorkToBoard(info)
			if err != nil {
				return nil, err
			}
			return json.Marshal(got)
		case "hire":
			info, err := ParseWork(v.Input)
			if err != nil {
				return nil, err
			}
			got, err := WorkToHire(info)
			if err != nil {
				return nil, err
			}
			return json.Marshal(got)
		case "ruling":
			info, err := ParseWork(v.Input)
			if err != nil {
				return nil, err
			}
			got, err := WorkToRuling(info)
			if err != nil {
				return nil, err
			}
			return json.Marshal(got)
		}
	}
	return nil, refuse("invalid_payload", "unknown vector op")
}
