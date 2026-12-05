package pow

import (
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// Signing proof (docs/UPGRADE-SIGNING-PROOF.md): a validator's share of
// the power may rise at a boundary only if it signed at least
// SigningProofBps of the epoch's blocks.
//
// Without it, a miner with most of the work could register a consensus
// key, never run a node, and still halt the chain for good: it enters at
// the entry limit (10%), is removed for downtime within the epoch (it's
// under the removal cap), the downtime reserve hands its power back at
// the next boundary because its miner kept mining, and the 10% step then
// takes it past the removal cap, where it stays and grows each boundary
// until it holds over a third. Then no block can be made, so no liveness
// removal or boundary ever comes to take it out.
//
// With it, a validator that held power last epoch and signed less than
// SigningProofBps of the epoch's blocks is held: its share can't rise,
// and what the rule would have moved to it stays with the others (in
// proportion to theirs), so its share can't creep up as theirs fall
// either. New validators still enter through the entry limit, which can't
// halt anything, and a validator that signs gains power by its work as
// before. Seats still follow work: they just also need a node that signs.
//
// The proof counts signatures, not missed blocks: the liveness bitmap
// treats blocks it never saw as signed and is cleared on removal, so a
// validator that never signed would look clean there.

// SigningProofHeight is the aether-1 height signing proof applies from.
// Rehearsal chains (aether-rc-*) have it from block 1; the retired
// testnet and other devnets never do (gates.AfterLaunch).
const SigningProofHeight int64 = 12_240

// SigningProofBps is the share of an epoch's counted blocks, in basis
// points, a validator must have signed for its share to rise: 90%.
const SigningProofBps int64 = 9_000

var (
	// KeyProofSignedPrefix: epoch (8 bytes) + miner address -> signatures
	// counted in that epoch.
	KeyProofSignedPrefix = []byte("proof_signed/")
	// KeyProofBlocksPrefix: epoch (8 bytes) -> blocks counted in that epoch.
	KeyProofBlocksPrefix = []byte("proof_blocks/")
)

func signingProofOn(ctx sdk.Context) bool { return gates.AfterLaunch(ctx, SigningProofHeight) }

func proofEpochKey(prefix []byte, epoch int64) []byte {
	return append(append([]byte{}, prefix...), sdk.Uint64ToBigEndian(uint64(epoch))...)
}

func (k Keeper) incr(ctx sdk.Context, key []byte) {
	store := ctx.KVStore(k.storeKey)
	n := uint64(0)
	if bz := store.Get(key); bz != nil {
		n = sdk.BigEndianToUint64(bz)
	}
	store.Set(key, sdk.Uint64ToBigEndian(n+1))
}

func (k Keeper) count(ctx sdk.Context, key []byte) int64 {
	if bz := ctx.KVStore(k.storeKey).Get(key); bz != nil {
		return int64(sdk.BigEndianToUint64(bz))
	}
	return 0
}

// recordProofBlock counts ctx's block toward its epoch's signing proof.
func (k Keeper) recordProofBlock(ctx sdk.Context) {
	if !signingProofOn(ctx) {
		return
	}
	k.incr(ctx, proofEpochKey(KeyProofBlocksPrefix, k.CurrentEpoch(ctx)))
}

// recordProofSignature counts a signature by minerAddr's consensus key on
// the block ctx's last commit is for.
func (k Keeper) recordProofSignature(ctx sdk.Context, minerAddr sdk.AccAddress) {
	if !signingProofOn(ctx) {
		return
	}
	k.incr(ctx, append(proofEpochKey(KeyProofSignedPrefix, k.CurrentEpoch(ctx)), minerAddr.Bytes()...))
}

// ProofSignatures is how many of epoch's counted blocks minerAddr signed,
// and how many blocks were counted.
func (k Keeper) ProofSignatures(ctx sdk.Context, epoch int64, minerAddr sdk.AccAddress) (signed, blocks int64) {
	return k.count(ctx, append(proofEpochKey(KeyProofSignedPrefix, epoch), minerAddr.Bytes()...)),
		k.count(ctx, proofEpochKey(KeyProofBlocksPrefix, epoch))
}

// unprovenSigners is, at the boundary ending epoch, the validators in prev
// that signed less than SigningProofBps of epoch's counted blocks (all of
// them when none were counted). It clears epoch's counts, which nothing
// reads again. Nil before SigningProofHeight.
func (k Keeper) unprovenSigners(ctx sdk.Context, epoch int64, prev []seat) map[string]bool {
	if !signingProofOn(ctx) {
		return nil
	}
	held := map[string]bool{}
	for _, p := range prev {
		signed, blocks := k.ProofSignatures(ctx, epoch, p.Addr)
		if blocks == 0 || signed*10_000 < blocks*SigningProofBps {
			held[string(p.Addr)] = true
		}
	}
	k.pruneProof(ctx, epoch)
	return held
}

func (k Keeper) pruneProof(ctx sdk.Context, epoch int64) {
	store := ctx.KVStore(k.storeKey)
	store.Delete(proofEpochKey(KeyProofBlocksPrefix, epoch))
	prefix := proofEpochKey(KeyProofSignedPrefix, epoch)
	it := store.Iterator(prefix, storetypes.PrefixEndBytes(prefix))
	var keys [][]byte
	for ; it.Valid(); it.Next() {
		keys = append(keys, append([]byte{}, it.Key()...))
	}
	it.Close()
	for _, key := range keys {
		store.Delete(key)
	}
}
