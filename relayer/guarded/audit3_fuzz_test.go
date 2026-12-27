package guarded

import (
	"testing"

	"github.com/cometbft/cometbft/crypto/ed25519"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
)

// FuzzAudit3ValidatorsAnswer feeds checkedValidatorSet whatever a node's
// "validators" answer decodes to (audit pass 3, REL-3). The answer comes
// from another chain's node, and inside aetherd (Helicase) a panic on it
// ends the node, again at every restart. Whatever the bytes:
//
//   - nothing panics, in decoding, in the check, or in what the planner
//     does with a set it was given (its hash, its proto form, its total);
//   - a set that is returned is one CometBFT itself accepts: not empty,
//     no validator twice, every power positive, the total within
//     CometBFT's limit.
func FuzzAudit3ValidatorsAnswer(f *testing.F) {
	val := func(power int64) *cmttypes.Validator {
		return cmttypes.NewValidator(ed25519.GenPrivKey().PubKey(), power)
	}
	answer := func(vals ...*cmttypes.Validator) []byte {
		bz, err := cmtjson.Marshal(&ctypes.ResultValidators{BlockHeight: 5, Validators: vals, Count: len(vals), Total: len(vals)})
		if err != nil {
			f.Fatal(err)
		}
		return bz
	}
	a, b := val(10), val(20)
	f.Add(answer(a))
	f.Add(answer(a, b))
	f.Add(answer(a, a))
	f.Add(answer(val(0)))
	f.Add(answer(val(-5)))
	f.Add(answer(val(cmttypes.MaxTotalVotingPower), val(1)))
	f.Add(answer(val(1<<62), val(1<<62)))
	f.Add(answer())
	f.Add([]byte(`{"block_height":"5","validators":[null],"count":"1","total":"1"}`))
	f.Add([]byte(`{"block_height":"5","validators":[{"address":"","pub_key":null,"voting_power":"1","proposer_priority":"0"}],"count":"1","total":"1"}`))
	f.Add([]byte(`{"block_height":"5","validators":[],"count":"0","total":"7"}`))
	f.Add([]byte(`{"block_height":"5","validators":[{"address":"00","pub_key":{"type":"tendermint/PubKeyEd25519","value":"AA=="},"voting_power":"9223372036854775807","proposer_priority":"-9223372036854775808"}],"count":"1","total":"1099511627776"}`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{}`))

	f.Fuzz(func(t *testing.T, raw []byte) {
		var res ctypes.ResultValidators
		if err := cmtjson.Unmarshal(raw, &res); err != nil {
			return // the RPC client refuses it before the planner sees it
		}
		set, err := checkedValidatorSet(res.Validators)
		if err != nil {
			if set != nil {
				t.Fatalf("an error and a set: %v", err)
			}
			return
		}
		if set == nil || set.IsNilOrEmpty() {
			t.Fatal("no error and no set")
		}
		if err := set.ValidateBasic(); err != nil {
			t.Fatalf("checkedValidatorSet returned a set CometBFT refuses: %v", err)
		}
		if len(set.Validators) != len(res.Validators) {
			t.Fatalf("the set has %d validators, the answer %d", len(set.Validators), len(res.Validators))
		}
		seen := map[string]bool{}
		var total int64
		for _, v := range set.Validators {
			if v.VotingPower <= 0 {
				t.Fatalf("a validator with power %d got through", v.VotingPower)
			}
			if seen[string(v.Address)] {
				t.Fatalf("validator %X twice", v.Address)
			}
			seen[string(v.Address)] = true
			total += v.VotingPower
		}
		if total <= 0 || total > cmttypes.MaxTotalVotingPower || total != set.TotalVotingPower() {
			t.Fatalf("total power %d (the set says %d)", total, set.TotalVotingPower())
		}
		// What the planner goes on to do with a set.
		_ = set.Hash()
		if _, err := set.ToProto(); err != nil {
			t.Fatalf("a checked set has no proto form: %v", err)
		}
		_ = set.GetProposer()
	})
}
