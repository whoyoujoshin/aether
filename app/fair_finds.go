package app

import (
	"bytes"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/miner"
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
		resp.Txs = keepLuckiestFind(app.TxDecode, resp.Txs)
		return resp, nil
	}
}

// keepLuckiestFind returns txs with every lone native find left out but
// the one with the lowest scrypt hash; everything else keeps its place.
func keepLuckiestFind(decode func([]byte) (sdk.Tx, error), txs [][]byte) [][]byte {
	best, finds := -1, 0
	var bestHash []byte
	isFind := make([]bool, len(txs))
	for i, bz := range txs {
		tx, err := decode(bz)
		if err != nil {
			continue
		}
		minerAddr, n := loneNativeSubmission(tx)
		if n == nil {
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
	out := make([][]byte, 0, len(txs)-finds+1)
	for i, bz := range txs {
		if !isFind[i] || i == best {
			out = append(out, bz)
		}
	}
	return out
}
