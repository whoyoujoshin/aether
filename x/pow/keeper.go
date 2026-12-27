package pow

import (
	"bytes"
	"encoding/json"
	"sort"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cometcrypto "github.com/cometbft/cometbft/crypto"
	cometed25519 "github.com/cometbft/cometbft/crypto/ed25519"
	cometencoding "github.com/cometbft/cometbft/crypto/encoding"
	cryptoproto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/whoyoujoshin/aether/gates"
	"github.com/whoyoujoshin/aether/x/pow/types"
	"github.com/whoyoujoshin/aether/x/treasury"
	"golang.org/x/crypto/scrypt"
)

type Keeper struct {
	cdc            codec.BinaryCodec
	storeKey       storetypes.StoreKey
	logger         log.Logger
	bankKeeper     types.BankKeeper
	treasuryKeeper types.TreasuryKeeper
	authority      string
}

// NewKeeper's authority parameter is the address MsgUpdateParams
// requires as its signer -- the governance module's own account,
// passed in from app.go exactly the way x/consensus's keeper already
// takes it, rather than x/pow importing x/governance directly (which
// would create an import cycle, since x/governance already imports
// x/pow for PowKeeper).
func NewKeeper(cdc codec.BinaryCodec, storeKey storetypes.StoreKey, logger log.Logger, bankKeeper types.BankKeeper, treasuryKeeper types.TreasuryKeeper, authority string) Keeper {
	return Keeper{
		cdc:            cdc,
		storeKey:       storeKey,
		logger:         logger,
		bankKeeper:     bankKeeper,
		treasuryKeeper: treasuryKeeper,
		authority:      authority,
	}
}

func (k Keeper) GetAuthority() string {
	return k.authority
}

// --- Difficulty ---

func (k Keeper) SetDifficulty(ctx sdk.Context, difficulty math.Int) {
	bz, _ := json.Marshal(difficulty.Int64())
	ctx.KVStore(k.storeKey).Set(KeyDifficulty, bz)
}

func (k Keeper) GetDifficulty(ctx sdk.Context) math.Int {
	bz := ctx.KVStore(k.storeKey).Get(KeyDifficulty)
	if bz == nil {
		return math.NewInt(int64(DefaultGenesisState().Params.Difficulty))
	}
	var d int64
	_ = json.Unmarshal(bz, &d)
	return math.NewInt(d)
}

func (k Keeper) SetMinDifficulty(ctx sdk.Context, minDifficulty int64) {
	bz, _ := json.Marshal(minDifficulty)
	ctx.KVStore(k.storeKey).Set(KeyMinDifficulty, bz)
}

func (k Keeper) GetMinDifficulty(ctx sdk.Context) math.Int {
	bz := ctx.KVStore(k.storeKey).Get(KeyMinDifficulty)
	if bz == nil {
		return math.NewInt(int64(DefaultGenesisState().Params.MinDifficulty))
	}
	var d int64
	_ = json.Unmarshal(bz, &d)
	return math.NewInt(d)
}

func (k Keeper) SetMaxDifficulty(ctx sdk.Context, maxDifficulty int64) {
	bz, _ := json.Marshal(maxDifficulty)
	ctx.KVStore(k.storeKey).Set(KeyMaxDifficulty, bz)
}

func (k Keeper) GetMaxDifficulty(ctx sdk.Context) math.Int {
	bz := ctx.KVStore(k.storeKey).Get(KeyMaxDifficulty)
	if bz == nil {
		return math.NewInt(int64(DefaultGenesisState().Params.MaxDifficulty))
	}
	var d int64
	_ = json.Unmarshal(bz, &d)
	return math.NewInt(d)
}

func (k Keeper) SetTargetBlockTime(ctx sdk.Context, targetBlockTime int64) {
	bz, _ := json.Marshal(targetBlockTime)
	ctx.KVStore(k.storeKey).Set(KeyTargetBlockTime, bz)
}

func (k Keeper) GetTargetBlockTime(ctx sdk.Context) int64 {
	bz := ctx.KVStore(k.storeKey).Get(KeyTargetBlockTime)
	if bz == nil {
		return DefaultGenesisState().Params.TargetBlockTime
	}
	var t int64
	_ = json.Unmarshal(bz, &t)
	return t
}

func (k Keeper) SetLastBlockTime(ctx sdk.Context, t int64) {
	bz, _ := json.Marshal(t)
	ctx.KVStore(k.storeKey).Set(KeyLastBlockTime, bz)
}

func (k Keeper) GetLastBlockTime(ctx sdk.Context) (int64, bool) {
	bz := ctx.KVStore(k.storeKey).Get(KeyLastBlockTime)
	if bz == nil {
		return 0, false
	}
	var t int64
	_ = json.Unmarshal(bz, &t)
	return t, true
}

// SetLastAcceptedSubmissionHeight and GetLastAcceptedSubmissionHeight
// track the block height of the most recently accepted PoW submission
// (native or AuxPoW) -- used to enforce at most one accepted
// submission per block height. Found live: nothing previously limited
// this, which at low real difficulty allowed many rapid, cheap
// submissions to each mint a full, uncapped block reward within a
// single block, faster than difficulty retargeting could react.
func (k Keeper) SetLastAcceptedSubmissionHeight(ctx sdk.Context, height int64) {
	bz, _ := json.Marshal(height)
	ctx.KVStore(k.storeKey).Set(KeyLastAcceptedSubmissionHeight, bz)
}

func (k Keeper) GetLastAcceptedSubmissionHeight(ctx sdk.Context) (int64, bool) {
	bz := ctx.KVStore(k.storeKey).Get(KeyLastAcceptedSubmissionHeight)
	if bz == nil {
		return 0, false
	}
	var height int64
	_ = json.Unmarshal(bz, &height)
	return height, true
}

func validatorPubkeyKey(minerAddr sdk.AccAddress) []byte {
	return append(KeyValidatorPubkeyPrefix, minerAddr.Bytes()...)
}

func (k Keeper) SetValidatorPubkey(ctx sdk.Context, minerAddr sdk.AccAddress, consensusPubkey []byte) {
	ctx.KVStore(k.storeKey).Set(validatorPubkeyKey(minerAddr), consensusPubkey)
}

func (k Keeper) GetValidatorPubkey(ctx sdk.Context, minerAddr sdk.AccAddress) ([]byte, bool) {
	bz := ctx.KVStore(k.storeKey).Get(validatorPubkeyKey(minerAddr))
	if bz == nil {
		return nil, false
	}
	return bz, true
}

func (k Keeper) SetEpochLength(ctx sdk.Context, epochLength int64) {
	bz, _ := json.Marshal(epochLength)
	ctx.KVStore(k.storeKey).Set(KeyEpochLength, bz)
}

func (k Keeper) GetEpochLength(ctx sdk.Context) int64 {
	bz := ctx.KVStore(k.storeKey).Get(KeyEpochLength)
	if bz == nil {
		return DefaultGenesisState().Params.EpochLength
	}
	var e int64
	_ = json.Unmarshal(bz, &e)
	return e
}

// CurrentEpoch derives the epoch number from real chain height
// (ctx.BlockHeight()), never from user-supplied message fields -- those
// aren't validated against actual chain state and can't be trusted here.
func (k Keeper) CurrentEpoch(ctx sdk.Context) int64 {
	epochLength := k.GetEpochLength(ctx)
	if epochLength <= 0 {
		epochLength = 1 // defensive: avoid divide-by-zero if misconfigured
	}
	return ctx.BlockHeight() / epochLength
}

func epochWorkKey(epoch int64, minerAddr sdk.AccAddress) []byte {
	epochBytes := sdk.Uint64ToBigEndian(uint64(epoch))
	key := make([]byte, 0, len(KeyEpochWorkPrefix)+len(epochBytes)+len(minerAddr.Bytes()))
	key = append(key, KeyEpochWorkPrefix...)
	key = append(key, epochBytes...)
	key = append(key, minerAddr.Bytes()...)
	return key
}

// AddMiningWork increments recorded work for minerAddr in the given epoch.
// Called from SubmitPoW's success path -- this is the raw input Top-K
// validator selection will later rank addresses by. Starts as a simple
// raw submission count; difficulty-weighting is an explicitly deferred
// decision (see design doc open questions), not decided here.
func (k Keeper) AddMiningWork(ctx sdk.Context, epoch int64, minerAddr sdk.AccAddress, amount uint64) {
	newTotal := k.GetMiningWork(ctx, epoch, minerAddr) + amount
	ctx.KVStore(k.storeKey).Set(epochWorkKey(epoch, minerAddr), sdk.Uint64ToBigEndian(newTotal))
}

func (k Keeper) GetMiningWork(ctx sdk.Context, epoch int64, minerAddr sdk.AccAddress) uint64 {
	bz := ctx.KVStore(k.storeKey).Get(epochWorkKey(epoch, minerAddr))
	if bz == nil {
		return 0
	}
	return sdk.BigEndianToUint64(bz)
}

// MiningWorkEntry pairs a miner address with accumulated work in an epoch.
type MiningWorkEntry struct {
	MinerAddr sdk.AccAddress
	Work      uint64
}

// IterateEpochWork returns every address with recorded work in the given
// epoch. Not used yet -- exists now so the epoch_work/ key layout gets
// verified against real iteration today, rather than assumed correct
// until Top-K selection (component 4) is built on top of it.
func (k Keeper) IterateEpochWork(ctx sdk.Context, epoch int64) []MiningWorkEntry {
	epochBytes := sdk.Uint64ToBigEndian(uint64(epoch))
	prefix := append(append([]byte{}, KeyEpochWorkPrefix...), epochBytes...)

	store := ctx.KVStore(k.storeKey)
	iterator := store.Iterator(prefix, storetypes.PrefixEndBytes(prefix))
	defer iterator.Close()

	var entries []MiningWorkEntry
	for ; iterator.Valid(); iterator.Next() {
		addrBytes := iterator.Key()[len(prefix):]
		entries = append(entries, MiningWorkEntry{
			MinerAddr: sdk.AccAddress(addrBytes),
			Work:      sdk.BigEndianToUint64(iterator.Value()),
		})
	}
	return entries
}

// SetActiveValidator/RemoveActiveValidator/IterateActiveValidators track
// which addresses are *currently* validators (i.e., were granted power in
// the last emitted ValidatorUpdates), so the next epoch's computation knows
// who needs an explicit power=0 removal update if they fall out of Top-K.
// TenureRampDuration is the real-time window over which a validator's
// voting-power weight (used by x/governance, not live consensus power --
// see the design discussion in the project's governance planning) ramps
// linearly from 0 to a full 1.0 ratio. Deliberately a constant for now,
// not a genesis param -- can become one later if tuning is needed.
const TenureRampDuration = 30 * 24 * time.Hour

func (k Keeper) SetActiveValidator(ctx sdk.Context, minerAddr sdk.AccAddress) {
	k.noteActiveKey(ctx, minerAddr) // set_guard.go; nothing before its height
	store := ctx.KVStore(k.storeKey)
	key := append(KeyActiveValidatorPrefix, minerAddr.Bytes()...)

	// Only stamp entry time if this validator isn't ALREADY active --
	// SetActiveValidator is called every epoch for every still-qualifying
	// validator (see ComputeValidatorUpdates), including ones who were
	// already active last epoch. Re-stamping on every call would reset
	// tenure to zero every single epoch, defeating the entire mechanism.
	if !store.Has(key) {
		entryKey := append(KeyValidatorEnteredAtPrefix, minerAddr.Bytes()...)
		timestampBz := sdk.Uint64ToBigEndian(uint64(ctx.BlockTime().UnixNano()))
		store.Set(entryKey, timestampBz)
	}

	store.Set(key, []byte{1})
}

func (k Keeper) RemoveActiveValidator(ctx sdk.Context, minerAddr sdk.AccAddress) {
	store := ctx.KVStore(k.storeKey)
	store.Delete(append(KeyActiveValidatorPrefix, minerAddr.Bytes()...))
	store.Delete(append(KeyValidatorEnteredAtPrefix, minerAddr.Bytes()...))
}

// GetValidatorTenureRatio returns how far through the tenure ramp this
// validator is, as a value from 0.0 to 1.0. Returns 0 for an address
// that isn't currently active (no entry timestamp recorded). Computed
// fresh from real elapsed time on every call -- not pre-computed or
// cached -- matching the same "derive from real chain state when
// needed" principle used throughout this project (e.g. CurrentEpoch).
func (k Keeper) GetValidatorTenureRatio(ctx sdk.Context, minerAddr sdk.AccAddress) math.LegacyDec {
	store := ctx.KVStore(k.storeKey)
	entryKey := append(KeyValidatorEnteredAtPrefix, minerAddr.Bytes()...)
	bz := store.Get(entryKey)
	if bz == nil {
		return math.LegacyZeroDec()
	}

	enteredAt := time.Unix(0, int64(sdk.BigEndianToUint64(bz)))
	elapsed := ctx.BlockTime().Sub(enteredAt)
	if elapsed <= 0 {
		return math.LegacyZeroDec()
	}

	ratio := math.LegacyNewDec(int64(elapsed)).QuoInt64(int64(TenureRampDuration))
	if ratio.GT(math.LegacyOneDec()) {
		return math.LegacyOneDec()
	}
	return ratio
}

// GetValidatorEnteredAt returns the real block-time timestamp (unix
// seconds) this validator last became active, and whether one is
// recorded at all -- the same underlying value GetValidatorTenureRatio
// derives its ratio from, exposed directly for display purposes (e.g.
// "active since").
func (k Keeper) GetValidatorEnteredAt(ctx sdk.Context, minerAddr sdk.AccAddress) (int64, bool) {
	store := ctx.KVStore(k.storeKey)
	entryKey := append(KeyValidatorEnteredAtPrefix, minerAddr.Bytes()...)
	bz := store.Get(entryKey)
	if bz == nil {
		return 0, false
	}
	enteredAt := time.Unix(0, int64(sdk.BigEndianToUint64(bz)))
	return enteredAt.Unix(), true
}

func (k Keeper) IsActiveValidator(ctx sdk.Context, minerAddr sdk.AccAddress) bool {
	return ctx.KVStore(k.storeKey).Has(append(KeyActiveValidatorPrefix, minerAddr.Bytes()...))
}

func (k Keeper) IterateActiveValidators(ctx sdk.Context) []sdk.AccAddress {
	store := ctx.KVStore(k.storeKey)
	iterator := store.Iterator(KeyActiveValidatorPrefix, storetypes.PrefixEndBytes(KeyActiveValidatorPrefix))
	defer iterator.Close()

	var addrs []sdk.AccAddress
	for ; iterator.Valid(); iterator.Next() {
		addrBytes := iterator.Key()[len(KeyActiveValidatorPrefix):]
		addrs = append(addrs, sdk.AccAddress(addrBytes))
	}
	return addrs
}

// GetActiveValidatorCount returns how many validators are actually
// bonded right now, as opposed to GetTopKSize's fixed target slot
// count -- see x/governance's QuorumActiveValidatorCountActivationHeight
// for why the distinction matters for governance quorum.
func (k Keeper) GetActiveValidatorCount(ctx sdk.Context) int64 {
	store := ctx.KVStore(k.storeKey)
	iterator := store.Iterator(KeyActiveValidatorPrefix, storetypes.PrefixEndBytes(KeyActiveValidatorPrefix))
	defer iterator.Close()

	var count int64
	for ; iterator.Valid(); iterator.Next() {
		count++
	}
	return count
}

// --- Block reward ---

func (k Keeper) SetBlockReward(ctx sdk.Context, reward math.Int) {
	bz, _ := json.Marshal(reward.Int64())
	ctx.KVStore(k.storeKey).Set(KeyBlockReward, bz)
}

func (k Keeper) GetBlockReward(ctx sdk.Context) math.Int {
	bz := ctx.KVStore(k.storeKey).Get(KeyBlockReward)
	if bz == nil {
		// No explicit override has ever been set (via SetBlockReward) --
		// use the real, locked height-based decay schedule. Every
		// existing test that explicitly calls SetBlockReward continues
		// to get exactly that value, unchanged; real genesis-started
		// chains (which no longer call SetBlockReward at genesis -- see
		// module.go) always fall through to the real schedule.
		return k.ComputeScheduledBlockReward(ctx, ctx.BlockHeight())
	}
	var r int64
	_ = json.Unmarshal(bz, &r)
	return math.NewInt(r)
}

func (k Keeper) Heartbeat(ctx sdk.Context) {
	ctx.KVStore(k.storeKey).Set([]byte("last_seen_height"), sdk.Uint64ToBigEndian(uint64(ctx.BlockHeight())))
}

// --- PoW logic (placeholder verification — see note below) ---

// ScryptN, ScryptR, ScryptP are Litecoin's real, battle-tested Scrypt
// parameters (N=1024, r=1, p=1) -- chosen deliberately over lighter
// devnet-only values, since using different parameters for testing
// versus production would mean redoing all difficulty tuning twice,
// and matching Litecoin's real parameters keeps the door open for
// genuine LTC-family AuxPoW compatibility later (see the locked
// consensus design decision: Scrypt-native, AuxPoW targeting LTC/DOGE).
const (
	ScryptN = 1024
	ScryptR = 1
	ScryptP = 1
)

func (k Keeper) VerifyMiningHeader(ctx sdk.Context, header MiningHeader) bool {
	if header.Difficulty == 0 {
		return false
	}

	data := headerToBytes(header)

	// Matches Litecoin's convention: the header itself serves as both
	// the scrypt password and salt (scrypt(header, header, N, r, p, 32)).
	hash, err := scrypt.Key(data, data, ScryptN, ScryptR, ScryptP, 32)
	if err != nil {
		k.logger.Error("scrypt hashing failed during header verification", "error", err)
		return false
	}

	return meetsdifficulty(hash, header.Difficulty)
}

func (k Keeper) AdjustDifficulty(ctx sdk.Context) math.Int {
	lastTime, ok := k.GetLastBlockTime(ctx)
	return k.retarget(ctx, k.GetDifficulty(ctx), lastTime, ok, k.NativeMaxDifficultyAt(ctx))
}

func (k Keeper) DistributeBlockReward(ctx sdk.Context, miner sdk.AccAddress) error {
	return k.DistributeReward(ctx, miner, k.GetBlockReward(ctx))
}

// DistributeReward mints reward and splits it exactly as a block reward:
// the treasury cut, then the miner's part paid out or escrowed. From
// MergedMiningActivationHeight a submission's reward may be a share of the
// block reward (NativeReward, AuxReward).
func (k Keeper) DistributeReward(ctx sdk.Context, miner sdk.AccAddress, reward math.Int) error {
	if reward.IsZero() {
		return nil
	}
	coins := sdk.NewCoins(sdk.NewCoin("uaeth", reward))
	if err := k.bankKeeper.MintCoins(ctx, ModuleName, coins); err != nil {
		k.logger.Error("failed to mint block reward", "error", err)
		return err
	}
	treasuryCut := math.LegacyNewDecFromInt(reward).
		Mul(math.LegacyMustNewDecFromStr("0.15")).
		TruncateInt()
	minerAmount := reward.Sub(treasuryCut)
	minerCoins := sdk.NewCoins(sdk.NewCoin("uaeth", minerAmount))
	if k.IsActiveValidator(ctx, miner) {
		k.escrowReward(ctx, miner, minerAmount)
	} else {
		if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, ModuleName, miner, minerCoins); err != nil {
			return err
		}
	}
	// Treasury cut (15% of reward) splits 13/2 between active validators
	// and the fee collector once validators exist; falls back to 100% fee
	// collector if nobody is currently an active validator.
	validatorShareTotal := treasuryCut.MulRaw(13).QuoRaw(15)
	actuallyCredited := k.CreditTreasuryShareToValidators(ctx, validatorShareTotal)
	feeCollectorAmount := treasuryCut.Sub(actuallyCredited)
	if !feeCollectorAmount.IsZero() {
		feeCollectorCoins := sdk.NewCoins(sdk.NewCoin("uaeth", feeCollectorAmount))
		// Redirected from the fee collector (which had no real consumer --
		// no staking module distributes from it, nothing else spends it) to
		// x/treasury instead, giving governance's treasury-spend proposals
		// genuine, honest inflow to work with. Does not touch the validator
		// incentive split above (still exactly 13/15 to active validators).
		if err := k.bankKeeper.SendCoinsFromModuleToModule(ctx, ModuleName, treasury.ModuleName, feeCollectorCoins); err != nil {
			return err
		}
		k.treasuryKeeper.FundTreasury(ctx, feeCollectorAmount)
	}
	k.logger.Info("block reward distributed",
		"miner", miner.String(),
		"miner_amount", minerAmount.String(),
		"treasury_cut", treasuryCut.String(),
		"validator_share", actuallyCredited.String(),
		"treasury_fund_amount", feeCollectorAmount.String(),
		"escrowed", k.IsActiveValidator(ctx, miner),
	)
	return nil
}

func headerToBytes(h MiningHeader) []byte {
	buf := make([]byte, 0, 64)
	var tmp [8]byte
	putU64 := func(v uint64) {
		for i := 0; i < 8; i++ {
			tmp[i] = byte(v >> (8 * i))
		}
		buf = append(buf, tmp[:]...)
	}
	putU64(h.Height)
	putU64(uint64(h.Timestamp))
	buf = append(buf, h.PrevHash...)
	buf = append(buf, h.MerkleRoot...)
	putU64(h.Nonce)
	putU64(h.Difficulty)
	buf = append(buf, h.MinerAddress.Bytes()...)
	return buf
}

var (
	KeyTopKSize = []byte("top_k_size")
)

func (k Keeper) SetTopKSize(ctx sdk.Context, topK int64) {
	bz, _ := json.Marshal(topK)
	ctx.KVStore(k.storeKey).Set(KeyTopKSize, bz)
}

func (k Keeper) GetTopKSize(ctx sdk.Context) int64 {
	bz := ctx.KVStore(k.storeKey).Get(KeyTopKSize)
	if bz == nil {
		return DefaultGenesisState().Params.TopKSize
	}
	var v int64
	_ = json.Unmarshal(bz, &v)
	return v
}

// ValidatorVotingPower defines fixed voting power granted to every selected
// validator this phase. Proportional-to-work weighting is an explicitly
// deferred decision (see randomness-beacon design doc), not made here --
// starting with equal power per selected validator keeps this phase's
// logic simple and testable, matching the "ships a working multi-validator
// devnet" goal for Phase 1 specifically.
const ValidatorVotingPower = 1_000_000

// toValidatorUpdate converts a raw 32-byte ed25519 pubkey and a power value
// into an abci.ValidatorUpdate, handling the proto encoding step explicitly
// so a malformed pubkey is caught here (logged, skipped) rather than
// silently producing an update CometBFT rejects at the ABCI boundary.
func (k Keeper) toValidatorUpdate(rawPubkey []byte, power int64, minerAddr sdk.AccAddress) (abci.ValidatorUpdate, bool) {
	var cometPubkey cometcrypto.PubKey = cometed25519.PubKey(rawPubkey)

	protoPubkey, err := cometencoding.PubKeyToProto(cometPubkey)
	if err != nil {
		k.logger.Error("failed to encode validator pubkey to proto, skipping",
			"miner", minerAddr.String(), "error", err)
		return abci.ValidatorUpdate{}, false
	}

	return abci.ValidatorUpdate{
		PubKey: protoPubkey,
		Power:  power,
	}, true
}

// DedupeValidatorUpdates keeps one update per consensus key -- the last
// one, since EndBlock appends immediate removals and revocations first
// and the epoch's selection last, so the last update for a key is the
// state that key should end the block in. It returns how many it
// dropped.
//
// CometBFT refuses a block whose updates list a key twice, and that
// refusal halts every node (see ConsensusKeyGuardActivationHeight). This
// backstop runs at every height, ungated: a list with a repeated key
// could never have been committed, so no finalized block's updates
// change, and a fresh replay computes exactly what the chain did.
func DedupeValidatorUpdates(updates []abci.ValidatorUpdate) ([]abci.ValidatorUpdate, int) {
	keys := make([]string, len(updates))
	last := make(map[string]int, len(updates))
	for i, u := range updates {
		bz, _ := u.PubKey.Marshal() // a proto oneof of fixed-size key bytes: can't fail
		keys[i] = string(bz)
		last[keys[i]] = i
	}
	if len(last) == len(updates) {
		return updates, 0
	}
	out := make([]abci.ValidatorUpdate, 0, len(last))
	for i, u := range updates {
		if last[keys[i]] == i {
			out = append(out, u)
		}
	}
	return out, len(updates) - len(out)
}

// qualifiedEntry is a candidate for this epoch's validator set: has
// mined real work, holds a registered consensus pubkey, and isn't
// banned. Shared between ComputeValidatorUpdates and beacon.go's
// weighted sampling, which both need the same candidate shape.
type qualifiedEntry struct {
	MinerAddr sdk.AccAddress
	Pubkey    []byte
	Work      uint64
}

func (k Keeper) ComputeValidatorUpdates(ctx sdk.Context, epoch int64) []abci.ValidatorUpdate {
	// From SeatRuleActivationHeight power follows the hashes proved, on
	// both tracks: see seats.go.
	if gates.On(ctx, SeatRuleActivationHeight) {
		return k.computeSeatUpdates(ctx, epoch)
	}

	workEntries := k.IterateEpochWork(ctx, epoch)

	var qualified []qualifiedEntry
	for _, entry := range workEntries {
		if k.IsBanned(ctx, entry.MinerAddr) {
			continue // permanently banned for equivocation -- never eligible again
		}
		pubkey, ok := k.GetValidatorPubkey(ctx, entry.MinerAddr)
		if !ok {
			continue // mined, but never registered a consensus pubkey -- not eligible
		}
		qualified = append(qualified, qualifiedEntry{
			MinerAddr: entry.MinerAddr,
			Pubkey:    pubkey,
			Work:      entry.Work,
		})
	}

	if len(qualified) == 0 {
		k.logger.Info("no qualified validator candidates this epoch, leaving validator set unchanged", "epoch", epoch)
		return nil
	}

	sort.Slice(qualified, func(i, j int) bool {
		if qualified[i].Work != qualified[j].Work {
			return qualified[i].Work > qualified[j].Work
		}
		return bytes.Compare(qualified[i].MinerAddr.Bytes(), qualified[j].MinerAddr.Bytes()) < 0
	})

	topK := k.GetTopKSize(ctx)

	// Before RandomnessBeaconActivationHeight: unchanged, deterministic
	// top-K-by-work truncation, exactly as Phase 1 always did -- a fresh
	// node replaying pre-activation history must compute this identically
	// to a continuously-running node, same discipline as every other gate
	// in this file.
	//
	// At and after it: sample topK winners from the FULL qualified pool
	// (not pre-truncated) using the beacon seed FINALIZED A FULL EPOCH
	// EARLIER (epoch-1, not this epoch's own seed) -- see beacon.go's
	// AdvanceBeacon and SampleValidatorsWithBeacon doc comments for why
	// the one-epoch lag matters (it denies whoever mines this epoch's
	// last block any way to know, at grinding time, what this epoch's
	// own candidate pool and work totals will even be).
	if gates.On(ctx, RandomnessBeaconActivationHeight) {
		seed, ok := k.GetBeaconSeed(ctx, epoch-1)
		if ok {
			qualified = k.SampleValidatorsWithBeacon(seed, qualified, topK)
		} else {
			k.logger.Info("randomness beacon has no finalized seed yet for this epoch transition (expected only immediately after activation) -- falling back to deterministic Top-K for this one transition",
				"epoch", epoch)
			if int64(len(qualified)) > topK {
				qualified = qualified[:topK]
			}
		}
	} else {
		if int64(len(qualified)) > topK {
			qualified = qualified[:topK]
		}
	}

	selected := make(map[string]qualifiedEntry, len(qualified))
	for _, q := range qualified {
		selected[q.MinerAddr.String()] = q
	}

	var updates []abci.ValidatorUpdate

	// Removals: anyone currently active who didn't make this epoch's cut.
	for _, activeAddr := range k.IterateActiveValidators(ctx) {
		if _, stillSelected := selected[activeAddr.String()]; !stillSelected {
			pubkey, ok := k.GetValidatorPubkey(ctx, activeAddr)
			if !ok {
				continue // shouldn't happen, but don't panic on it
			}
			if update, ok := k.toValidatorUpdate(pubkey, 0, activeAddr); ok {
				updates = append(updates, update)
			}
			k.RemoveActiveValidator(ctx, activeAddr)
		}
	}

	// Additions/unchanged: everyone selected this epoch (re-)gets power.
	for _, q := range qualified {
		if update, ok := k.toValidatorUpdate(q.Pubkey, ValidatorVotingPower, q.MinerAddr); ok {
			updates = append(updates, update)
			k.SetActiveValidator(ctx, q.MinerAddr)
		}
	}

	return updates
}

// The reverse index: given a consensus address (what CometBFT's evidence
// reports identify offenders by), find the miner address that registered
// it. Built alongside the existing minerAddress -> consensusPubkey index.
func (k Keeper) SetConsensusToMiner(ctx sdk.Context, consensusAddr []byte, minerAddr sdk.AccAddress) {
	ctx.KVStore(k.storeKey).Set(append(KeyConsensusToMinerPrefix, consensusAddr...), minerAddr.Bytes())
}

func (k Keeper) GetMinerByConsensusAddr(ctx sdk.Context, consensusAddr []byte) (sdk.AccAddress, bool) {
	bz := ctx.KVStore(k.storeKey).Get(append(KeyConsensusToMinerPrefix, consensusAddr...))
	if bz == nil {
		return nil, false
	}
	return sdk.AccAddress(bz), true
}

// PendingKeyRevocationEntry pairs a miner with the specific old
// consensus pubkey that needs its real CometBFT voting power revoked
// -- see MarkPendingKeyRevocation.
type PendingKeyRevocationEntry struct {
	MinerAddr sdk.AccAddress
	OldPubkey []byte
}

// MarkPendingKeyRevocation records that minerAddr's OLD consensus
// pubkey -- specifically the one passed here, not whatever
// GetValidatorPubkey returns later -- needs its real CometBFT voting
// power revoked. This is the fix for a real, live-flagged gap (Gitty,
// Section 3 item 1): RegisterValidatorPubkey never emitted any
// abci.ValidatorUpdate, so an active miner rotating consensus keys
// left their OLD key's real power live forever -- nothing in this
// module ever built a revocation from anything other than the
// CURRENT registered pubkey, which by the time any removal ran would
// already be the NEW key (which never held power).
//
// Keyed by miner address, storing the specific old pubkey as the
// value, precisely so the EndBlock revocation (see module.go) targets
// the key that actually held power, not whatever's current by then.
func (k Keeper) MarkPendingKeyRevocation(ctx sdk.Context, minerAddr sdk.AccAddress, oldPubkey []byte) {
	ctx.KVStore(k.storeKey).Set(append(KeyPendingKeyRevocationPrefix, minerAddr.Bytes()...), oldPubkey)
}

func (k Keeper) IteratePendingKeyRevocations(ctx sdk.Context) []PendingKeyRevocationEntry {
	store := ctx.KVStore(k.storeKey)
	iterator := store.Iterator(KeyPendingKeyRevocationPrefix, storetypes.PrefixEndBytes(KeyPendingKeyRevocationPrefix))
	defer iterator.Close()

	var entries []PendingKeyRevocationEntry
	for ; iterator.Valid(); iterator.Next() {
		addrBytes := iterator.Key()[len(KeyPendingKeyRevocationPrefix):]
		oldPubkey := make([]byte, len(iterator.Value()))
		copy(oldPubkey, iterator.Value())
		entries = append(entries, PendingKeyRevocationEntry{
			MinerAddr: sdk.AccAddress(addrBytes),
			OldPubkey: oldPubkey,
		})
	}
	return entries
}

func (k Keeper) ClearPendingKeyRevocation(ctx sdk.Context, minerAddr sdk.AccAddress) {
	ctx.KVStore(k.storeKey).Delete(append(KeyPendingKeyRevocationPrefix, minerAddr.Bytes()...))
}

// Permanent ban -- once set, never cleared. A banned address must never be
// selected as a validator again, regardless of future mining work.
func (k Keeper) SetBanned(ctx sdk.Context, minerAddr sdk.AccAddress) {
	ctx.KVStore(k.storeKey).Set(append(KeyBannedPrefix, minerAddr.Bytes()...), []byte{1})
}

func (k Keeper) IsBanned(ctx sdk.Context, minerAddr sdk.AccAddress) bool {
	return ctx.KVStore(k.storeKey).Has(append(KeyBannedPrefix, minerAddr.Bytes()...))
}

func (k Keeper) SetBondCooldown(ctx sdk.Context, cooldown int64) {
	bz, _ := json.Marshal(cooldown)
	ctx.KVStore(k.storeKey).Set(KeyBondCooldown, bz)
}

func (k Keeper) GetBondCooldown(ctx sdk.Context) int64 {
	bz := ctx.KVStore(k.storeKey).Get(KeyBondCooldown)
	if bz == nil {
		return DefaultGenesisState().Params.BondCooldown
	}
	var c int64
	_ = json.Unmarshal(bz, &c)
	return c
}

// AddEscrow credits amount to a validator's escrow balance, and resets
// their unlock height forward by a full BondCooldown from the CURRENT
// block -- every single time, including for a validator who is already
// actively earning and re-crediting escrow continuously. This is
// intentional bonding behavior, not an oversight: a continuously
// active validator's bond stays perpetually locked for as long as they
// remain active, which is precisely the security property bonding is
// meant to provide -- you do not want an actively-signing validator's
// bond to unlock and become withdrawable while they still have a real,
// ongoing opportunity to equivocate. The unlock height only stops
// resetting, and the cooldown timer finally starts counting down for
// real, once a validator stops earning new escrow (e.g. after leaving
// the active set) -- see ReleaseMaturedEscrows.
func (k Keeper) AddEscrow(ctx sdk.Context, minerAddr sdk.AccAddress, amount math.Int) {
	current := k.GetEscrowBalance(ctx, minerAddr)
	newBalance := current.Add(amount)
	bz, _ := newBalance.Marshal()
	ctx.KVStore(k.storeKey).Set(append(KeyEscrowPrefix, minerAddr.Bytes()...), bz)

	k.setEscrowUnlock(ctx, minerAddr)
}

// setEscrowUnlock moves minerAddr's escrow unlock to a bond cooldown from
// this block.
func (k Keeper) setEscrowUnlock(ctx sdk.Context, minerAddr sdk.AccAddress) {
	unlockHeight := ctx.BlockHeight() + k.GetBondCooldown(ctx)
	unlockBz := sdk.Uint64ToBigEndian(uint64(unlockHeight))
	ctx.KVStore(k.storeKey).Set(append(KeyEscrowUnlockPrefix, minerAddr.Bytes()...), unlockBz)
}

func (k Keeper) GetEscrowBalance(ctx sdk.Context, minerAddr sdk.AccAddress) math.Int {
	bz := ctx.KVStore(k.storeKey).Get(append(KeyEscrowPrefix, minerAddr.Bytes()...))
	if bz == nil {
		return math.ZeroInt()
	}
	var amount math.Int
	if err := amount.Unmarshal(bz); err != nil {
		return math.ZeroInt()
	}
	return amount
}

func (k Keeper) GetEscrowUnlockHeight(ctx sdk.Context, minerAddr sdk.AccAddress) (int64, bool) {
	bz := ctx.KVStore(k.storeKey).Get(append(KeyEscrowUnlockPrefix, minerAddr.Bytes()...))
	if bz == nil {
		return 0, false
	}
	return int64(sdk.BigEndianToUint64(bz)), true
}

// ClearEscrow zeroes out minerAddr's pending escrow and unlock height --
// used both by forfeiture (burn, balance goes to zero) and by release
// (paid out, balance goes to zero) since both end with nothing left
// pending.
func (k Keeper) ClearEscrow(ctx sdk.Context, minerAddr sdk.AccAddress) {
	ctx.KVStore(k.storeKey).Delete(append(KeyEscrowPrefix, minerAddr.Bytes()...))
	ctx.KVStore(k.storeKey).Delete(append(KeyEscrowUnlockPrefix, minerAddr.Bytes()...))
}

// IterateEscrows returns every address with a nonzero pending escrow
// balance, for use by the automatic release check in EndBlock.
func (k Keeper) IterateEscrows(ctx sdk.Context) []sdk.AccAddress {
	store := ctx.KVStore(k.storeKey)
	iterator := store.Iterator(KeyEscrowPrefix, storetypes.PrefixEndBytes(KeyEscrowPrefix))
	defer iterator.Close()

	var addrs []sdk.AccAddress
	for ; iterator.Valid(); iterator.Next() {
		addrBytes := iterator.Key()[len(KeyEscrowPrefix):]
		addrs = append(addrs, sdk.AccAddress(addrBytes))
	}
	return addrs
}

// Pending removal: populated by misbehavior consumption (BeginBlock),
// drained unconditionally by EndBlock every single block -- independent
// of the epoch-boundary Top-K logic, since a banned validator must lose
// power immediately, not wait for the next epoch transition.
func (k Keeper) MarkPendingRemoval(ctx sdk.Context, minerAddr sdk.AccAddress) {
	ctx.KVStore(k.storeKey).Set(append(KeyPendingRemovalPrefix, minerAddr.Bytes()...), []byte{1})
}

func (k Keeper) IteratePendingRemovals(ctx sdk.Context) []sdk.AccAddress {
	store := ctx.KVStore(k.storeKey)
	iterator := store.Iterator(KeyPendingRemovalPrefix, storetypes.PrefixEndBytes(KeyPendingRemovalPrefix))
	defer iterator.Close()

	var addrs []sdk.AccAddress
	for ; iterator.Valid(); iterator.Next() {
		addrBytes := iterator.Key()[len(KeyPendingRemovalPrefix):]
		addrs = append(addrs, sdk.AccAddress(addrBytes))
	}
	return addrs
}

func (k Keeper) ClearPendingRemoval(ctx sdk.Context, minerAddr sdk.AccAddress) {
	ctx.KVStore(k.storeKey).Delete(append(KeyPendingRemovalPrefix, minerAddr.Bytes()...))
}

// ProcessMisbehavior reads CometBFT's reported evidence for this block
// (already cryptographically verified by CometBFT itself before it ever
// reaches the app -- see aether-randomness-beacon-design.md) and, for each
// offending validator we can identify, permanently bans them and burns
// their entire pending escrow. Called from BeginBlock so the ban takes
// effect before any transactions in this same block are processed.
func (k Keeper) ProcessMisbehavior(ctx sdk.Context) {
	evidenceList := ctx.CometInfo().GetEvidence()

	for i := 0; i < evidenceList.Len(); i++ {
		evidence := evidenceList.Get(i)
		consensusAddr := evidence.Validator().Address()

		minerAddr, ok := k.GetMinerByConsensusAddr(ctx, consensusAddr)
		if !ok {
			// Evidence against a validator we have no record of registering.
			// Can't act on it, but log it -- this shouldn't normally happen
			// on a chain where only our own registered addresses ever hold
			// voting power.
			k.logger.Error("misbehavior evidence for unrecognized consensus address, cannot act on it")
			continue
		}

		if k.IsBanned(ctx, minerAddr) {
			continue // already banned, nothing further to do
		}
		if rescueForgives(ctx, evidence.Height()) {
			// A halt rescue's restart re-votes the rescue height under the
			// new set (rescue.go): the old votes for it aren't equivocation.
			k.logger.Info("halt rescue: evidence at the rescue height not punished",
				"miner", minerAddr.String(), "evidence_height", evidence.Height())
			continue
		}

		k.logger.Error("validator equivocation detected, permanently banning and forfeiting escrow",
			"miner", minerAddr.String(),
			"misbehavior_type", int32(evidence.Type()),
			"evidence_height", evidence.Height(),
		)

		forfeited := k.GetEscrowBalance(ctx, minerAddr)
		if !forfeited.IsZero() {
			k.burnForfeited(ctx, minerAddr, sdk.NewCoins(sdk.NewCoin("uaeth", forfeited)))
		}
		k.ClearEscrow(ctx, minerAddr)

		// Only a miner CometBFT holds is removed from its set: evidence can
		// name a key whose miner already left (a boundary, a downtime
		// removal, or a new consensus key), and a power-0 update for a key
		// CometBFT doesn't hold is refused, halting every node.
		wasActive := k.IsActiveValidator(ctx, minerAddr)
		k.SetBanned(ctx, minerAddr)
		k.RemoveActiveValidator(ctx, minerAddr)
		if wasActive {
			k.MarkPendingRemoval(ctx, minerAddr)
		} else {
			k.removeTakenOverKey(ctx, minerAddr, consensusAddr)
		}
	}
}

// CreditTreasuryShareToValidators splits amount evenly across every
// currently active validator, adding each share to their escrow (subject
// to the same cooldown as their own mining rewards). Returns the amount
// actually credited to validators, so the caller can send the remainder
// (including any leftover from integer-division truncation) to the fee
// collector rather than letting it silently vanish.
func (k Keeper) CreditTreasuryShareToValidators(ctx sdk.Context, amount math.Int) math.Int {
	validators := k.IterateActiveValidators(ctx)
	if len(validators) == 0 {
		return math.ZeroInt()
	}

	share := amount.QuoRaw(int64(len(validators)))
	if share.IsZero() {
		return math.ZeroInt() // amount too small to meaningfully divide
	}

	for _, addr := range validators {
		k.escrowReward(ctx, addr, share)
	}
	return share.MulRaw(int64(len(validators)))
}

// ReleaseMaturedEscrows pays out any pending escrow whose unlock height
// has passed, to the validator's own account. Skips (and permanently
// leaves locked) any address that's since been banned -- a banned
// validator's escrow was already forfeited and burned in
// ProcessMisbehavior, so there should be nothing left to release for
// them, but this guard exists in case of ordering edge cases within a
// single block.
func (k Keeper) ReleaseMaturedEscrows(ctx sdk.Context) {
	for _, minerAddr := range k.IterateEscrows(ctx) {
		if k.IsBanned(ctx, minerAddr) {
			continue
		}

		unlockHeight, ok := k.GetEscrowUnlockHeight(ctx, minerAddr)
		if !ok || ctx.BlockHeight() < unlockHeight {
			continue
		}

		balance := k.GetEscrowBalance(ctx, minerAddr)
		if balance.IsZero() {
			k.ClearEscrow(ctx, minerAddr)
			continue
		}

		coins := sdk.NewCoins(sdk.NewCoin("uaeth", balance))
		if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, ModuleName, k.payee(ctx, minerAddr), coins); err != nil {
			k.logger.Error("failed to release matured escrow", "miner", minerAddr.String(), "error", err)
			continue
		}

		k.ClearEscrow(ctx, minerAddr)
	}
}

func (k Keeper) SetRecencyWindowK(ctx sdk.Context, kWindow int64) {
	bz, _ := json.Marshal(kWindow)
	ctx.KVStore(k.storeKey).Set(KeyRecencyWindowK, bz)
}

func (k Keeper) GetRecencyWindowK(ctx sdk.Context) int64 {
	bz := ctx.KVStore(k.storeKey).Get(KeyRecencyWindowK)
	if bz == nil {
		return DefaultGenesisState().Params.RecencyWindowK
	}
	var v int64
	_ = json.Unmarshal(bz, &v)
	return v
}

func recentHashKey(height int64) []byte {
	return append(KeyRecentHashPrefix, sdk.Uint64ToBigEndian(uint64(height))...)
}

func recentDifficultyKey(height int64) []byte {
	return append(KeyRecentDifficultyPrefix, sdk.Uint64ToBigEndian(uint64(height))...)
}

// RecordRecentBlock stores this block's real hash and post-adjustment
// difficulty, called from EndBlock every block. Retention is K+2 heights;
// older entries are pruned immediately (this window is small and
// unconditionally bounded, unlike AcceptedWork).
func (k Keeper) RecordRecentBlock(ctx sdk.Context) {
	height := ctx.BlockHeight()
	ctx.KVStore(k.storeKey).Set(recentHashKey(height), ctx.HeaderHash())
	ctx.KVStore(k.storeKey).Set(recentDifficultyKey(height), []byte(k.GetDifficulty(ctx).String()))

	retain := k.GetRecencyWindowK(ctx) + 2
	pruneHeight := height - retain
	if pruneHeight >= 0 {
		ctx.KVStore(k.storeKey).Delete(recentHashKey(pruneHeight))
		ctx.KVStore(k.storeKey).Delete(recentDifficultyKey(pruneHeight))
	}
}

func (k Keeper) GetRecentHash(ctx sdk.Context, height int64) ([]byte, bool) {
	bz := ctx.KVStore(k.storeKey).Get(recentHashKey(height))
	if bz == nil {
		return nil, false
	}
	return bz, true
}

func (k Keeper) GetRecentDifficulty(ctx sdk.Context, height int64) (math.Int, bool) {
	bz := ctx.KVStore(k.storeKey).Get(recentDifficultyKey(height))
	if bz == nil {
		return math.ZeroInt(), false
	}
	d, ok := math.NewIntFromString(string(bz))
	if !ok {
		return math.ZeroInt(), false
	}
	return d, true
}

func acceptedWorkKey(headerHash []byte) []byte {
	return append(KeyAcceptedWorkPrefix, headerHash...)
}

func (k Keeper) IsWorkAccepted(ctx sdk.Context, headerHash []byte) bool {
	return ctx.KVStore(k.storeKey).Has(acceptedWorkKey(headerHash))
}

func (k Keeper) MarkWorkAccepted(ctx sdk.Context, headerHash []byte) {
	ctx.KVStore(k.storeKey).Set(acceptedWorkKey(headerHash), []byte{1})
}

// BootstrapValidator registers a genesis-declared validator (placed
// directly into genesis.json's consensus.validators, never through
// MsgRegisterValidatorPubkey) into x/pow's own tracked validator state.
// Without this, the bootstrap validator is permanently exempt from Top-K
// removal (ComputeValidatorUpdates only ever considers addresses already
// in IterateActiveValidators) and invisible to equivocation slashing
// (ProcessMisbehavior maps evidence's consensus address back to a miner
// address via the same reverse index this populates).
//
// Since a genesis validator has no natural miner account, a stable,
// deterministic miner address is derived directly from its consensus
// address bytes -- this makes it behave identically to any other
// validator for every existing mechanism, with zero special-casing
// required anywhere else in the codebase.
//
// Voting power is intentionally NOT preserved from genesis here -- it's
// set to the same flat ValidatorVotingPower constant every other
// validator receives. The old, large genesis power value was only ever
// needed to bootstrap a single-node devnet; once tracked, this validator
// is subject to the exact same rules (equal power, Top-K removal,
// slashing) as anyone else. No permanent privilege.
func (k Keeper) BootstrapValidator(ctx sdk.Context, pubKeyProto cryptoproto.PublicKey) error {
	cometPubKey, err := cometencoding.PubKeyFromProto(pubKeyProto)
	if err != nil {
		return err
	}
	rawPubKey := cometPubKey.Bytes()
	consensusAddr := cometPubKey.Address()
	derivedMinerAddr := sdk.AccAddress(consensusAddr)

	if k.IsActiveValidator(ctx, derivedMinerAddr) {
		return nil // already bootstrapped (e.g. re-run on a restart); idempotent
	}

	k.SetValidatorPubkey(ctx, derivedMinerAddr, rawPubKey)
	k.SetConsensusToMiner(ctx, consensusAddr, derivedMinerAddr)
	k.SetActiveValidator(ctx, derivedMinerAddr)

	return nil
}

// RecordValidatorSigning updates a validator's rolling liveness window
// with whether they signed the just-finalized block, using a circular
// buffer of the last LivenessWindowSize results -- the same standard
// pattern real Cosmos liveness tracking uses. Returns true if the
// validator's miss rate within the window now exceeds
// LivenessMissThreshold, signaling they should be immediately removed.
func (k Keeper) RecordValidatorSigning(ctx sdk.Context, minerAddr sdk.AccAddress, signed bool) bool {
	if seatHardened(ctx) {
		return k.recordSigningLong(ctx, minerAddr, signed)
	}
	store := ctx.KVStore(k.storeKey)

	bitmapKey := append(KeyLivenessBitmapPrefix, minerAddr.Bytes()...)
	indexKey := append(KeyLivenessIndexPrefix, minerAddr.Bytes()...)
	missedKey := append(KeyLivenessMissedPrefix, minerAddr.Bytes()...)

	bitmap := store.Get(bitmapKey)
	if bitmap == nil {
		bitmap = make([]byte, LivenessWindowSize) // all zero = treated as "signed" for not-yet-observed slots
	}

	index := int64(0)
	if idxBz := store.Get(indexKey); idxBz != nil {
		index = int64(sdk.BigEndianToUint64(idxBz))
	}

	missed := int64(0)
	if missedBz := store.Get(missedKey); missedBz != nil {
		missed = int64(sdk.BigEndianToUint64(missedBz))
	}

	// The slot we're about to overwrite held the OLDEST result in the
	// window; if it was a miss, it's aging out, so decrement first.
	if bitmap[index] == 1 {
		missed--
	}

	// Record the NEW result at that same slot.
	if signed {
		bitmap[index] = 0
	} else {
		bitmap[index] = 1
		missed++
	}

	index = (index + 1) % LivenessWindowSize

	store.Set(bitmapKey, bitmap)
	store.Set(indexKey, sdk.Uint64ToBigEndian(uint64(index)))
	store.Set(missedKey, sdk.Uint64ToBigEndian(uint64(missed)))

	// Pure integer comparison -- confirmed mathematically exact
	// equivalent to "missed/LivenessWindowSize > LivenessMissThreshold"
	// (0.5) for all integer values of missed from 0 to LivenessWindowSize.
	// Avoids float64 in this consensus-critical path entirely, matching
	// this project's consistent principle (see BlockRewardDecayFactor's
	// own doc comment in types.go for another instance of it) of never
	// relying on floating-point arithmetic where deterministic
	// integer/Dec math is available -- the practical risk here was
	// genuinely low (small-integer division is bit-exact under IEEE 754
	// across real platforms), but there's no reason to make an exception
	// to the rule when an exact integer equivalent costs nothing.
	return missed*2 > LivenessWindowSize
}

// ClearValidatorLiveness resets a validator's liveness tracking
// entirely -- called on removal (whether for downtime or
// equivocation), so re-entry always starts with a clean window rather
// than carrying over stale history from a prior stint in the active set.
func (k Keeper) ClearValidatorLiveness(ctx sdk.Context, minerAddr sdk.AccAddress) {
	store := ctx.KVStore(k.storeKey)
	store.Delete(append(KeyLivenessBitmapPrefix, minerAddr.Bytes()...))
	store.Delete(append(KeyLivenessIndexPrefix, minerAddr.Bytes()...))
	store.Delete(append(KeyLivenessMissedPrefix, minerAddr.Bytes()...))
}

// CheckValidatorLiveness reads the just-finalized block's real commit
// info (the same interface Phase 2 already uses for equivocation
// evidence) and updates every active validator's liveness window.
// Any validator whose miss rate now exceeds the threshold is
// immediately removed from the active set -- reusing the exact same
// removal path Phase 2 built for equivocation, but with none of its
// consequences (no ban, no escrow forfeiture). Called from EndBlock
// every block, alongside the existing equivocation check.
func (k Keeper) CheckValidatorLiveness(ctx sdk.Context) {
	votes := ctx.CometInfo().GetLastCommit().Votes()
	k.recordProofBlock(ctx)

	for i := 0; i < votes.Len(); i++ {
		vote := votes.Get(i)
		consensusAddr := vote.Validator().Address()

		minerAddr, found := k.GetMinerByConsensusAddr(ctx, consensusAddr)
		if !found {
			continue
		}
		signed := countsAsSigned(ctx, vote.GetBlockIDFlag())
		if signed {
			k.recordProofSignature(ctx, minerAddr)
		}
		if !k.IsActiveValidator(ctx, minerAddr) {
			continue
		}

		shouldRemove := k.RecordValidatorSigning(ctx, minerAddr, signed)

		if shouldRemove && !k.mayRemoveForDowntime(ctx, minerAddr) {
			// Past this epoch's removal cap: it stays in the set, still
			// counted as missing, until the next boundary.
			k.logger.Debug("validator over the liveness threshold kept: this epoch's downtime removals are at the cap",
				"miner", minerAddr.String())
			continue
		}
		if shouldRemove {
			k.logger.Info("validator exceeded liveness miss threshold, removing from active set (downtime, not equivocation -- no ban, no escrow forfeiture)",
				"miner", minerAddr.String(), "window_size", livenessWindow(ctx), "threshold", LivenessMissThreshold)
			k.reserveDowntimePower(ctx, minerAddr)
			k.RemoveActiveValidator(ctx, minerAddr)
			k.MarkPendingRemoval(ctx, minerAddr)
			k.ClearValidatorLiveness(ctx, minerAddr)
		}
	}
}

// ComputeScheduledBlockReward returns the real, locked block reward
// for a given height, per the locked decay schedule constants in
// types.go: 5.00 AETH decaying ~34%/year (multiplicative,
// discrete yearly steps, not smooth per-block decay) for 8 years, then
// a permanent 0.20 AETH tail. Deterministic: on a fresh chain a year is
// SecondsPerYear of consensus block time since genesis, elsewhere
// SecondsPerYear / TargetBlockTime blocks (reward_schedule.go) -- every
// node computes an identical result for the same block.
func (k Keeper) ComputeScheduledBlockReward(ctx sdk.Context, height int64) math.Int {
	yearsElapsed := k.rewardYearsElapsed(ctx, height)
	if yearsElapsed >= BlockRewardDecayYears {
		return math.NewInt(TailBlockReward)
	}

	reward := math.LegacyNewDec(InitialBlockReward)
	for i := int64(0); i < yearsElapsed; i++ {
		reward = reward.Mul(BlockRewardDecayFactor)
	}
	return reward.TruncateInt()
}

// CorrectBootstrapPower is a genuine, one-time, idempotent live
// correction for a real gap: the genesis bootstrap validator's actual
// CometBFT-visible voting power was never reduced from its large
// genesis placeholder value down to the same flat ValidatorVotingPower
// every other Top-K-selected validator receives. BootstrapValidator
// (called once, at genesis) only ever updated this module's own
// internal state tracking -- it never emitted the real
// abci.ValidatorUpdate needed to correct the value CometBFT itself
// actually uses for proposer selection and voting weight. Confirmed
// live on the real public testnet (an external node's own /validators
// query still showed the original placeholder power at real height
// 40,000+), not something caught in earlier devnet testing.
//
// Gated on BootstrapPowerCorrectionHeight -- the real, fixed height
// this correction actually fired at on the live seed -- not on a
// store flag. A store-flag gate ("has this node ever run this
// before") is not equivalent to a height gate for a replicated state
// machine: a fresh node replaying history from genesis hits its own
// "first time" at height 1, while a continuously-running node already
// hit it at the real historical height, so the two would compute
// different state and diverge AppHash permanently. See
// BootstrapPowerCorrectionHeight's doc comment.
//
// The persisted flag is kept as a secondary, defense-in-depth guard
// so this can never double-apply even if EndBlock were somehow
// invoked twice for the same height; it is not what makes this
// correct across a fresh replay -- the height check is.
func (k Keeper) CorrectBootstrapPower(ctx sdk.Context) []abci.ValidatorUpdate {
	if !gates.At(ctx, BootstrapPowerCorrectionHeight) {
		return nil
	}

	store := ctx.KVStore(k.storeKey)
	if store.Get(KeyBootstrapPowerCorrected) != nil {
		return nil
	}

	var updates []abci.ValidatorUpdate
	for _, minerAddr := range k.IterateActiveValidators(ctx) {
		pubkey, ok := k.GetValidatorPubkey(ctx, minerAddr)
		if !ok {
			continue
		}
		if update, ok := k.toValidatorUpdate(pubkey, ValidatorVotingPower, minerAddr); ok {
			updates = append(updates, update)
		}
	}

	store.Set(KeyBootstrapPowerCorrected, []byte{1})
	return updates
}
