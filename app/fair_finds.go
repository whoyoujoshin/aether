package app

import (
	"bytes"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"

	"github.com/whoyoujoshin/aether/miner"
	"github.com/whoyoujoshin/aether/x/pow"
)

// Which find gets a contested block (docs/AGENT-ECONOMY.md, run 3).
//
// A block takes one native submission (x/pow's submission slot), so when
// several miners' finds wait in the mempool for the same block only one
// can be accepted; the others are refused "try again next block". Every
// lone native find has the same mempool priority (MiningPriority), and
// the SDK's priority mempool breaks a tie in priority by comparing the
// senders' addresses as strings, so the miner whose address sorts last
// won every contested block: a choice of address, not of work, and one a
// miner can grind keys for.
//
// The proposer now puts only one lone native find in its proposal: the
// one whose scrypt hash is lowest, the luckiest work, which nobody can
// choose except by hashing more. The others stay in the mempool and can
// land in a later block while they're still recent. This is
// proposer-side only: it changes which valid transactions a proposal
// carries, not how any block executes, so a node with it and a node
// without it agree on every block.

// fairFindsPrepareProposal keeps the luckiest of the competing lone
// native finds in next's proposal.
func (app *App) fairFindsPrepareProposal(next sdk.PrepareProposalHandler) sdk.PrepareProposalHandler {
	return func(ctx sdk.Context, req *abci.RequestPrepareProposal) (*abci.ResponsePrepareProposal, error) {
		resp, err := next(ctx, req)
		if err != nil || resp == nil {
			return resp, err
		}
		// Only a find the block could accept competes: the hash is computed
		// from the transaction's own fields, so a find that fails x/pow's
		// checks (a stale or made-up header) would otherwise win the
		// tie-break and keep every real find out of the block. A proposer
		// doesn't trust what CheckTx accepted earlier, since the height
		// may have moved on since.
		resp.Txs = keepLuckiestFind(app.TxDecode, resp.Txs, func(m sdk.AccAddress, n *pow.NativeSubmission) bool {
			_, err := app.PowKeeper.CheckNativeSubmission(ctx, m, n)
			return err == nil
		})
		return resp, nil
	}
}

// keepLuckiestFind returns txs with every lone native find left out but
// the one with the lowest scrypt hash, and with every later transaction
// signed by a left-out find's miner: the proposal was checked in order,
// so a sender's later transaction took the sequence after its find's,
// and without the find ProcessProposal would refuse it, and with it the
// whole block, every round (a halt; agentsim run 4). They all wait in
// the mempool for a later block. Everything else keeps its place.
//
// valid, when set, says whether a find could be accepted by the block; a
// find it refuses doesn't compete and keeps its place (it fails when the
// block runs, paying its fee).
func keepLuckiestFind(decode func([]byte) (sdk.Tx, error), txs [][]byte, valid func(sdk.AccAddress, *pow.NativeSubmission) bool) [][]byte {
	best, finds := -1, 0
	var bestHash []byte
	decoded := make([]sdk.Tx, len(txs))
	isFind := make([]bool, len(txs))
	for i, bz := range txs {
		tx, err := decode(bz)
		if err != nil {
			continue
		}
		decoded[i] = tx
		minerAddr, n := loneNativeSubmission(tx)
		if n == nil || (valid != nil && !valid(minerAddr, n)) {
			continue
		}
		isFind[i] = true
		finds++
		h := miner.Header{Height: n.Height, Timestamp: n.Timestamp, PrevHash: n.PrevHash, MerkleRoot: n.MerkleRoot,
			Nonce: n.Nonce, Difficulty: n.Difficulty, Miner: minerAddr}
		hash := miner.Hash(h.Bytes())
		if best < 0 || bytes.Compare(hash, bestHash) < 0 {
			best, bestHash = i, hash
		}
	}
	if finds < 2 {
		return txs
	}
	held := map[string]bool{} // signers whose later transactions must wait
	out := make([][]byte, 0, len(txs))
	for i, bz := range txs {
		signers, ok := txSigners(decoded[i])
		drop := isFind[i] && i != best
		if !drop {
			for _, s := range signers {
				if held[s] {
					drop = true
					break
				}
			}
		}
		if drop {
			if !ok && decoded[i] != nil {
				// Can't tell whose sequence it uses: keep the find rather
				// than risk leaving a later one of its sender's in.
				out = append(out, bz)
				continue
			}
			for _, s := range signers {
				held[s] = true
			}
			continue
		}
		out = append(out, bz)
	}
	return out
}

// txSigners is tx's signers as strings, and whether they could be read.
func txSigners(tx sdk.Tx) ([]string, bool) {
	sv, ok := tx.(authsigning.SigVerifiableTx)
	if !ok {
		return nil, false
	}
	signers, err := sv.GetSigners()
	if err != nil {
		return nil, false
	}
	out := make([]string, len(signers))
	for i, s := range signers {
		out[i] = string(s)
	}
	return out, true
}
