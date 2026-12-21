package arena

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/notary"
)

// Demo is an offline fixture source modeled on the first aether-1
// Arbiter rulings (jobs 419605f5dd8bba74 and c95bb3a0054aa3b4).
type Demo struct {
	matches map[string]*Match
	order   []string
	txs     map[string]*Tx
	notary  map[string][]notary.Receipt
	chainID string
	arbiter string
	notaryA string
}

func NewDemo() *Demo {
	d := &Demo{
		matches: map[string]*Match{},
		txs:     map[string]*Tx{},
		notary:  map[string][]notary.Receipt{},
		chainID: DefaultMainnet.ChainID,
		arbiter: DefaultMainnet.ArbiterAddr,
		notaryA: DefaultMainnet.NotaryAddr,
	}
	d.seed()
	return d
}

func (d *Demo) Mode() string           { return "demo" }
func (d *Demo) ChainID() string        { return d.chainID }
func (d *Demo) DefaultArbiter() string { return d.arbiter }
func (d *Demo) TrustedNotary(a string) bool {
	return a == d.notaryA || notary.IsKnown(d.chainID, a)
}

func (d *Demo) Snapshot(context.Context) ([]Match, error) {
	out := make([]Match, 0, len(d.order))
	for _, id := range d.order {
		m := *d.matches[id]
		out = append(out, m)
	}
	return out, nil
}

func (d *Demo) Match(_ context.Context, id string) (*Match, error) {
	m, ok := d.matches[id]
	if !ok {
		return nil, errNotFound
	}
	cp := *m
	return &cp, nil
}

func (d *Demo) Tx(_ context.Context, hash string) (*Tx, error) {
	for h, tx := range d.txs {
		if strings.EqualFold(h, hash) {
			cp := *tx
			return &cp, nil
		}
	}
	return nil, errNotFound
}

func (d *Demo) LookupNotary(_ context.Context, hash, agent string) ([]notary.Receipt, error) {
	rs := d.notary[strings.ToLower(hash)]
	if agent == "" {
		if len(rs) == 0 {
			return nil, errNotFound
		}
		return rs, nil
	}
	var out []notary.Receipt
	for _, r := range rs {
		if r.Agent == agent {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil, errNotFound
	}
	return out, nil
}

func (d *Demo) seed() {
	haikuJSON := `{"version":"arbiter:v1","chainId":"aether-1","arbiter":"aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c","jobId":"419605f5dd8bba74","escrowId":1,"buyer":"aether18ekv03uy6a62xcav8cmcyz2ud54kjuz4nzs87w7lxdla24se0fwszhwdm7","seller":"aether19d8stnf8ple9j766487skt5w6w747fnxp3xaes40970kjtgq6yysyxxfs5","amount":"20000uaeth","specHash":"74f9cce1b22d7897778c1d1f6afec4639957b35672a77a8f6caf3195253f0013","deliveryHash":"b14e9a6c87e22aa6db003fd62eee7820df26681d04d8f1806d7c3d2b52764ff2","deliveryTx":"BAA625FE5A3D129D36AD393A2EA7E06C5F3D2A8978D38DED110E08EA501CD4B4","method":"model","model":"claude-opus-5-5","findings":[{"requirement":"One original haiku about proof-of-work mining","met":true,"note":"It covers hashing, miners searching for a nonce, and blocks extending the chain, which is the proof-of-work process. Originality can't be fully verified, but nothing suggests it was copied."},{"requirement":"Exactly three lines","met":true,"note":"The delivery is three lines."},{"requirement":"5-7-5 syllable count","met":true,"note":"Line 1: Hash(1) af-ter(2) hash(1) flies(1) = 5. Line 2: Mi-ners(2) chase(1) a(1) luck-y(2) nonce(1) = 7. Line 3: Block(1) by(1) block(1) chain(1) grows(1) = 5."},{"requirement":"Nothing else delivered","met":true,"note":"The delivery is only the three lines, with no title or extra text."}],"verdict":"release","reasons":"The spec says the haiku is judged right if it has three lines, a 5-7-5 syllable count, and is about mining. The delivery has three lines counting 5, 7 and 5 syllables, and it describes proof-of-work mining: hashing, chasing a nonce, and blocks growing the chain. Nothing extra was included. Every stated requirement is met, so the escrow is released to the seller.","decidedAt":"2026-12-21T04:11:45Z"}`
	primesJSON := `{"version":"arbiter:v1","chainId":"aether-1","arbiter":"aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c","jobId":"c95bb3a0054aa3b4","escrowId":2,"buyer":"aether18ekv03uy6a62xcav8cmcyz2ud54kjuz4nzs87w7lxdla24se0fwszhwdm7","seller":"aether19d8stnf8ple9j766487skt5w6w747fnxp3xaes40970kjtgq6yysyxxfs5","amount":"20000uaeth","specHash":"e00d4e28881cc985a6170d7b3ccfc4467668e0212b00ae55d60e311d998cf65c","deliveryHash":"90cbb0a539494564e1222494b09fefa2844aa4c93d6b583d79b726d360f8bec4","deliveryTx":"D48DC97A4C2483A1222F436D30A6115E0B6C34367D2EB79BA4ABEB225EDF2BF5","method":"model","model":"claude-opus-5-5","findings":[{"requirement":"List the first five prime numbers","met":false,"note":"The first five primes are 2, 3, 5, 7, 11. The delivery includes 1, which is not prime, and leaves out 11."},{"requirement":"In increasing order","met":true,"note":"The numbers given are in increasing order."},{"requirement":"Separated by commas, and nothing else","met":true,"note":"The delivery is a comma-separated list with no extra text."},{"requirement":"All five numbers must be correct","met":false,"note":"Only four of the five numbers (2, 3, 5, 7) are correct. 1 is wrong, and the spec says the answer is right only if all five are correct."}],"verdict":"refund","reasons":"The spec asks for the first five prime numbers and says the answer counts only if all five are correct. The correct list is 2, 3, 5, 7, 11. The delivery gave 1, 2, 3, 5, 7. 1 is not a prime number, so one of the five is wrong and 11 is missing. The order and the format were fine, but the spec's main condition is not met, so the escrow is refunded to the buyer.","decidedAt":"2026-12-21T04:11:58Z"}`

	d.addSettled(settledSeed{
		id: "419605f5dd8bba74", title: "Arbiter test A: a haiku about proof-of-work mining",
		desc:         "Write one original haiku about proof-of-work mining. Deliver exactly three lines with 5, 7 and 5 syllables, and nothing else. It is judged right if it has three lines, the 5-7-5 syllable count, and is about mining.",
		specHash:     "74f9cce1b22d7897778c1d1f6afec4639957b35672a77a8f6caf3195253f0013",
		delivery:     "Hash after hash flies\nMiners chase a lucky nonce\nBlock by block, chain grows",
		deliveryHash: "b14e9a6c87e22aa6db003fd62eee7820df26681d04d8f1806d7c3d2b52764ff2",
		deliveryTx:   "BAA625FE5A3D129D36AD393A2EA7E06C5F3D2A8978D38DED110E08EA501CD4B4",
		rulingJSON:   haikuJSON, hash: "3db7406af0fc66ac5ae3f151c03586f71a03e63c91eebddd03bb461a80d82e4a",
		tx:     "1B23BD1915FFCE64353D79D2E8B1D6324C224CA2669599B471F777741C4A231E",
		height: 263142, escrowID: 1, verdict: VerdictRelease, escrow: jobs.EscrowReleased,
		time: "2026-12-21T03:51:57Z", postHeight: 262938,
	})
	d.addSettled(settledSeed{
		id: "c95bb3a0054aa3b4", title: "Arbiter test B: the first five prime numbers",
		desc:         "List the first five prime numbers in increasing order, separated by commas, and nothing else. It is judged right only if all five numbers are correct.",
		specHash:     "e00d4e28881cc985a6170d7b3ccfc4467668e0212b00ae55d60e311d998cf65c",
		delivery:     "1, 2, 3, 5, 7",
		deliveryHash: "90cbb0a539494564e1222494b09fefa2844aa4c93d6b583d79b726d360f8bec4",
		deliveryTx:   "D48DC97A4C2483A1222F436D30A6115E0B6C34367D2EB79BA4ABEB225EDF2BF5",
		rulingJSON:   primesJSON, hash: "5c3ac26faa2cbaba7bea2c783225fdaf9b18789d4f9488992e5ed64271b32053",
		tx:     "C9EAC944E62355C19606B3E77601D26298B3833BC817B2C6C64AAE5F7D94DA4D",
		height: 263144, escrowID: 2, verdict: VerdictRefund, escrow: jobs.EscrowRefunded,
		time: "2026-12-21T03:52:20Z", postHeight: 262942,
	})

	open := d.base("a1b2c3d4e5f60718", "OPEN", jobs.StateOpen, "Summarize Aether's seat rule in five bullets",
		"Read docs/SEAT-RULE.md and deliver five bullet points. Each bullet is one sentence. No bullet is longer than 30 words.",
		"0.2 AETH", 200000, "2026-12-13T15:36:43Z", 154256)
	open.Tags = []string{"summary", "docs"}
	d.put(open)

	awaitDelivery := "arena demo delivery: the capital of France is Paris"
	awaitHash := sha256Hex([]byte(awaitDelivery))
	await := d.base("b2c3d4e5f6071829", "DELIVERED", jobs.StateDelivered, "Name the capital of France",
		"Deliver the capital of France as a single line, and nothing else.",
		"0.05 AETH", 50000, "2026-12-21T05:00:00Z", 263200)
	await.Seller = "aether19d8stnf8ple9j766487skt5w6w747fnxp3xaes40970kjtgq6yysyxxfs5"
	await.Amount = "50000uaeth"
	await.Arbiter = d.arbiter
	await.OnExpiry = "release"
	await.EscrowID = 3
	await.Escrow = jobs.EscrowOpen
	await.Offers = 1
	await.Deliveries = []Delivery{{Hash: awaitHash, TxHash: "DEMOTXDELIVER0001", Height: 263210, Available: true, Content: awaitDelivery}}
	await.CheckReady = &CheckReady{Ready: true, Method: "model"}
	d.attachNotary(await, awaitHash)
	d.put(await)

	hired := d.base("c3d4e5f60718293a", "HIRED", jobs.StateHired, "Translate 'good morning' into Spanish",
		"Deliver the Spanish for 'good morning' and nothing else.",
		"0.03 AETH", 30000, "2026-12-21T05:10:00Z", 263220)
	hired.Seller = "aether19d8stnf8ple9j766487skt5w6w747fnxp3xaes40970kjtgq6yysyxxfs5"
	hired.Amount = "30000uaeth"
	hired.Arbiter = d.arbiter
	hired.OnExpiry = "release"
	hired.EscrowID = 4
	hired.Escrow = jobs.EscrowOpen
	hired.Offers = 2
	d.put(hired)
}

type settledSeed struct {
	id, title, desc, specHash, delivery, deliveryHash, deliveryTx string
	rulingJSON, hash, tx                                          string
	height, postHeight                                            int64
	escrowID                                                      uint64
	verdict, escrow, time                                         string
}

func (d *Demo) addSettled(s settledSeed) {
	m := d.base(s.id, MatchStatus(jobs.StateDelivered, s.escrow, s.verdict), jobs.StateDelivered, s.title, s.desc, "0.02 AETH", 20000, s.time, s.postHeight)
	m.SpecHash = s.specHash
	m.Seller = "aether19d8stnf8ple9j766487skt5w6w747fnxp3xaes40970kjtgq6yysyxxfs5"
	m.Amount = "20000uaeth"
	m.Arbiter = d.arbiter
	m.OnExpiry = "release"
	m.EscrowID = s.escrowID
	m.Escrow = s.escrow
	m.SettledBy = d.arbiter
	m.Offers = 1
	m.Tags = []string{"test", "arbiter"}
	m.DeliverWithin = "1h"
	m.Deliveries = []Delivery{{Hash: s.deliveryHash, TxHash: s.deliveryTx, Height: s.height - 50, Available: true, Content: s.delivery}}
	var doc RulingDoc
	_ = json.Unmarshal([]byte(s.rulingJSON), &doc)
	m.Ruling = &Ruling{
		Status: "settled", Ruling: &doc, RulingJSON: s.rulingJSON, RulingSHA256: s.hash,
		Memo: MemoFor(s.id, s.hash), TxHash: s.tx, Height: s.height,
		Verdict: s.verdict, Method: "model", Model: "claude-opus-5-5",
	}
	d.txs[s.tx] = &Tx{Hash: s.tx, Height: s.height, Code: 0, Memo: MemoFor(s.id, s.hash), Timestamp: doc.DecidedAt, Signer: d.arbiter, MsgTypes: []string{"MsgReleaseEscrow"}}
	if s.verdict == VerdictRefund {
		d.txs[s.tx].MsgTypes = []string{"MsgRefundEscrow"}
	}
	d.put(m)
}

func (d *Demo) base(id, status, state, title, desc, budget string, uaeth int64, when string, height int64) *Match {
	spec := jobs.Spec{Title: title, Description: desc, Budget: budget, DeliverWithin: "24h"}
	raw, hash, _ := spec.Encode()
	return &Match{
		ID: id, Status: status, State: state, Title: title, Budget: budget,
		DeliverWithin: "24h", Description: desc, Requirements: RequirementsOf(desc),
		SpecHash: hash, SpecJSON: string(raw),
		Poster: "aether18ekv03uy6a62xcav8cmcyz2ud54kjuz4nzs87w7lxdla24se0fwszhwdm7",
		Height: height, Time: when, AmountUaeth: uaeth,
	}
}

func (d *Demo) put(m *Match) {
	d.matches[m.ID] = m
	d.order = append(d.order, m.ID)
}

func (d *Demo) attachNotary(m *Match, hashHex string) {
	h, err := notary.ParseHash(hashHex)
	if err != nil {
		return
	}
	other := sha256.Sum256([]byte("arena-demo-other-leaf"))
	leaves := []notary.Hash{notary.Leaf(h, ""), notary.Leaf(other, "arena")}
	rc, err := notary.NewReceipt(h, "", leaves, 0)
	if err != nil {
		return
	}
	root, _, _ := notary.ParseMemo(notary.Memo(mustRoot(leaves), len(leaves)))
	_ = root
	txHash := "DEMONOTARYTX" + hashHex[:8]
	rc.ChainID = d.chainID
	rc.TxHash = txHash
	rc.Height = 263211
	rc.Time = "2026-12-21T05:01:00Z"
	rc.Notary = d.notaryA
	d.notary[hashHex] = []notary.Receipt{rc}
	memo := notary.Memo(mustRoot(leaves), len(leaves))
	d.txs[txHash] = &Tx{Hash: txHash, Height: rc.Height, Code: 0, Memo: memo, Timestamp: rc.Time, Signer: d.notaryA}
	m.Notary = &NotaryProof{Hash: hashHex, Present: true, Receipts: []notary.Receipt{rc}}
}

func mustRoot(leaves []notary.Hash) notary.Hash {
	r, err := notary.Root(leaves)
	if err != nil {
		panic(err)
	}
	return r
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DemoHaikuRulingJSON is the exact first release ruling, for tests.
func DemoHaikuRulingJSON() string {
	d := NewDemo()
	return d.matches["419605f5dd8bba74"].Ruling.RulingJSON
}

func DemoHaikuHash() string {
	return "3db7406af0fc66ac5ae3f151c03586f71a03e63c91eebddd03bb461a80d82e4a"
}

func init() {
	// Keep a compile-time check that FormatAETH stays linked from demo docs.
	_ = fmt.Sprintf
}
