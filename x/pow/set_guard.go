package pow

import (
	"encoding/hex"
	"strings"

	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

// The validator-set guard: four hardening changes behind one height
// (docs/UPGRADE-SET-GUARD.md), after the evidence fixes that needed none.
//
//   - Exact seat totals (seats.go, exactSeats): a boundary's powers add up
//     to exactly SeatPowerScale. Before, each share was rounded down, so
//     the total came out a few units short and a newcomer entering at
//     exactly the entry limit (10,000,000) was a hair over the downtime
//     removal cap, which is measured against the total
//     (mayRemoveForDowntime): a newcomer that never signed could not be
//     removed in its first epoch.
//   - The backstop (this file): x/pow keeps a record of the consensus
//     keys it has given power to, which is CometBFT's validator set as
//     x/pow's own updates have made it, and never returns an update
//     CometBFT would refuse for the set's sake: a power-0 update for a key
//     not in the record is dropped, and removals that would leave the set
//     empty are withheld and tried again each block until they wouldn't.
//     CometBFT refusing a block's updates halts every node for good, so
//     whatever bug upstream produced such an update must not reach it.
//   - The last validator can't change its consensus key (msg_server.go):
//     the old key would lose its power in that block and the new one has
//     none until a boundary, so the set would be empty.
//   - x/escrow compares a bond's arbiters as addresses, not as strings
//     (x/escrow/bonds.go; the app gives it the height).
//
// The record and the exact totals change state, and the others change
// which transactions succeed, so a binary without them disagrees from
// the height: every node runs this binary before then. Rehearsal chains
// (aether-rc-*) have all four from block 1; the retired testnet, other
// devnets and an empty chain ID never do.

// ValidatorSetGuardHeight is the aether-1 height the guard applies from:
// never, until a release sets it.
const ValidatorSetGuardHeight = gates.ConsensusHardeningHeight

// validatorSetGuardHeight is what the gate reads, so tests can move it.
var validatorSetGuardHeight = ValidatorSetGuardHeight

// SetValidatorSetGuardHeightForTest moves the gate and returns a function
// that puts it back.
func SetValidatorSetGuardHeightForTest(h int64) (restore func()) {
	orig := validatorSetGuardHeight
	validatorSetGuardHeight = h
	return func() { validatorSetGuardHeight = orig }
}

func setGuardOn(ctx sdk.Context) bool { return gates.Hardening(ctx, validatorSetGuardHeight) }

// ValidatorSetGuardOn reports whether the guard applies to ctx's block.
func ValidatorSetGuardOn(ctx sdk.Context) bool { return setGuardOn(ctx) }

var (
	// KeyCometKeyPrefix: consensus public key (32 bytes) -> the power
	// x/pow last gave it (big-endian). The keys here are CometBFT's
	// validator set as x/pow's updates have made it.
	KeyCometKeyPrefix = []byte("comet_key/")
	// KeyCometKeysSeeded marks that the record was started.
	KeyCometKeysSeeded = []byte("comet_keys_seeded")
	// KeyHeldRemovalPrefix: consensus public key -> {1}, a removal
	// withheld because it would have emptied the set.
	KeyHeldRemovalPrefix = []byte("comet_held_removal/")
)

const (
	EventTypeUpdateWithheld = "validator_update_withheld"
	AttributeConsensusKey   = "consensus_key"
	AttributeReason         = "reason"
)

func cometKeyKey(pubkey []byte) []byte {
	return append(append([]byte{}, KeyCometKeyPrefix...), pubkey...)
}

func heldRemovalKey(pubkey []byte) []byte {
	return append(append([]byte{}, KeyHeldRemovalPrefix...), pubkey...)
}

// recordCometKey notes that pubkey holds power in CometBFT's set.
func (k Keeper) recordCometKey(ctx sdk.Context, pubkey []byte, power int64) {
	if len(pubkey) == 0 {
		return
	}
	ctx.KVStore(k.storeKey).Set(cometKeyKey(pubkey), sdk.Uint64ToBigEndian(uint64(power)))
}

// noteActiveKey is SetActiveValidator's hook: a miner made active holds
// power under its registered key.
func (k Keeper) noteActiveKey(ctx sdk.Context, minerAddr sdk.AccAddress) {
	if !setGuardOn(ctx) {
		return
	}
	if pubkey, ok := k.GetValidatorPubkey(ctx, minerAddr); ok {
		k.recordCometKey(ctx, pubkey, k.powerOrFlat(ctx, minerAddr))
	}
}

// forgetCometKey is for a key taken out of CometBFT's set without an
// update from x/pow (a halt rescue).
func (k Keeper) forgetCometKey(ctx sdk.Context, minerAddr sdk.AccAddress) {
	if !setGuardOn(ctx) {
		return
	}
	if pubkey, ok := k.GetValidatorPubkey(ctx, minerAddr); ok {
		ctx.KVStore(k.storeKey).Delete(cometKeyKey(pubkey))
	}
}

// CometKeys is the record: every consensus key x/pow has given power to
// and not taken it from, in key order.
func (k Keeper) CometKeys(ctx sdk.Context) [][]byte {
	it := ctx.KVStore(k.storeKey).Iterator(KeyCometKeyPrefix, storetypes.PrefixEndBytes(KeyCometKeyPrefix))
	defer it.Close()
	var out [][]byte
	for ; it.Valid(); it.Next() {
		out = append(out, append([]byte{}, it.Key()[len(KeyCometKeyPrefix):]...))
	}
	return out
}

// HeldRemovals is the removals withheld so far, in key order.
func (k Keeper) HeldRemovals(ctx sdk.Context) [][]byte {
	it := ctx.KVStore(k.storeKey).Iterator(KeyHeldRemovalPrefix, storetypes.PrefixEndBytes(KeyHeldRemovalPrefix))
	defer it.Close()
	var out [][]byte
	for ; it.Valid(); it.Next() {
		out = append(out, append([]byte{}, it.Key()[len(KeyHeldRemovalPrefix):]...))
	}
	return out
}

// SeedCometKeys starts the record in the first block the guard is on,
// once (BeginBlock calls it every block, before anything else; after the
// first it reads one key). It records every active validator's key: the
// active set is what x/pow's updates have left in CometBFT's set. A
// removal or revocation still pending from an earlier block (there is
// none at the start of a block: each block's EndBlock sends its own) is
// of a key CometBFT still holds, so those are recorded too.
func (k Keeper) SeedCometKeys(ctx sdk.Context) {
	if !setGuardOn(ctx) {
		return
	}
	store := ctx.KVStore(k.storeKey)
	if store.Has(KeyCometKeysSeeded) {
		return
	}
	n := 0
	for _, a := range k.IterateActiveValidators(ctx) {
		if pubkey, ok := k.GetValidatorPubkey(ctx, a); ok {
			k.recordCometKey(ctx, pubkey, k.powerOrFlat(ctx, a))
			n++
		}
	}
	for _, a := range k.IteratePendingRemovals(ctx) {
		if pubkey, ok := k.GetValidatorPubkey(ctx, a); ok && !store.Has(cometKeyKey(pubkey)) {
			k.recordCometKey(ctx, pubkey, 0)
			n++
		}
	}
	for _, e := range k.IteratePendingKeyRevocations(ctx) {
		if !store.Has(cometKeyKey(e.OldPubkey)) {
			k.recordCometKey(ctx, e.OldPubkey, 0)
			n++
		}
	}
	store.Set(KeyCometKeysSeeded, []byte{1})
	k.logger.Info("validator-set guard: recorded the consensus keys holding power", "keys", n, "height", ctx.BlockHeight())
}

// GuardValidatorUpdates is the backstop, run on a block's validator
// updates after DedupeValidatorUpdates (so each key appears once). It
// returns the updates CometBFT gets and brings the record up to date
// with them. Before the guard's height it returns updates untouched and
// reads nothing.
func (k Keeper) GuardValidatorUpdates(ctx sdk.Context, updates []abci.ValidatorUpdate) []abci.ValidatorUpdate {
	if !setGuardOn(ctx) {
		return updates
	}
	store := ctx.KVStore(k.storeKey)
	if !store.Has(KeyCometKeysSeeded) {
		return updates // BeginBlock seeds it; without the record there is nothing to judge by
	}

	inBatch := make(map[string]bool, len(updates))
	for _, u := range updates {
		inBatch[string(u.PubKey.GetEd25519())] = true
	}
	// Removals withheld earlier come first, unless this block's updates
	// name the key themselves (the newer word on it).
	held := k.HeldRemovals(ctx)
	if len(held) > 0 {
		retry := make([]abci.ValidatorUpdate, 0, len(held)+len(updates))
		for _, pubkey := range held {
			store.Delete(heldRemovalKey(pubkey))
			if inBatch[string(pubkey)] {
				continue
			}
			if u, ok := k.toValidatorUpdate(pubkey, 0, nil); ok {
				retry = append(retry, u)
			}
		}
		updates = append(retry, updates...)
	}
	if len(updates) == 0 {
		return updates
	}

	record := map[string]bool{}
	for _, pubkey := range k.CometKeys(ctx) {
		record[string(pubkey)] = true
	}
	withheld := func(pubkey []byte, reason string) {
		ctx.EventManager().EmitEvent(sdk.NewEvent(EventTypeUpdateWithheld,
			sdk.NewAttribute(AttributeConsensusKey, strings.ToUpper(hex.EncodeToString(pubkey))),
			sdk.NewAttribute(AttributeReason, reason),
		))
	}

	out := make([]abci.ValidatorUpdate, 0, len(updates))
	left := len(record)
	for _, u := range updates {
		pubkey := u.PubKey.GetEd25519()
		if len(pubkey) == 0 {
			out = append(out, u) // not a key x/pow makes; nothing to judge it by
			continue
		}
		switch {
		case u.Power == 0 && !record[string(pubkey)]:
			k.logger.Error("validator-set guard: dropped a removal of a consensus key that holds no power (CometBFT would refuse the block and every node would halt)",
				"consensus_key", strings.ToUpper(hex.EncodeToString(pubkey)), "height", ctx.BlockHeight())
			withheld(pubkey, "holds_no_power")
			continue
		case u.Power == 0:
			left--
		case !record[string(pubkey)]:
			left++
		}
		out = append(out, u)
	}
	if left <= 0 {
		// Every key would lose its power and none would gain any: keep
		// them all, and try the removals again each block.
		for _, u := range out {
			pubkey := u.PubKey.GetEd25519()
			if u.Power != 0 || len(pubkey) == 0 {
				continue
			}
			store.Set(heldRemovalKey(pubkey), []byte{1})
			if !containsKey(held, pubkey) {
				k.logger.Error("validator-set guard: withheld a removal that would leave no validator; it is tried again each block",
					"consensus_key", strings.ToUpper(hex.EncodeToString(pubkey)), "height", ctx.BlockHeight())
				withheld(pubkey, "would_empty_the_set")
			}
		}
		kept := out[:0]
		for _, u := range out {
			if u.Power != 0 || len(u.PubKey.GetEd25519()) == 0 {
				kept = append(kept, u)
			}
		}
		out = kept
	}
	for _, u := range out {
		pubkey := u.PubKey.GetEd25519()
		if len(pubkey) == 0 {
			continue
		}
		if u.Power == 0 {
			store.Delete(cometKeyKey(pubkey))
		} else {
			k.recordCometKey(ctx, pubkey, u.Power)
		}
	}
	return out
}

func containsKey(keys [][]byte, key []byte) bool {
	for _, k := range keys {
		if string(k) == string(key) {
			return true
		}
	}
	return false
}

// onlyActiveValidator reports whether minerAddr is the one active
// validator.
func (k Keeper) onlyActiveValidator(ctx sdk.Context, minerAddr sdk.AccAddress) bool {
	active := k.IterateActiveValidators(ctx)
	return len(active) == 1 && active[0].Equals(minerAddr)
}
