package governance

import (
	"fmt"

	sdkerrors "cosmossdk.io/errors"
	"cosmossdk.io/log"
	"cosmossdk.io/math"
	"cosmossdk.io/store/types"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/whoyoujoshin/aether/gates"
)

type Keeper struct {
	cdc            codec.Codec
	storeKey       types.StoreKey
	bankKeeper     BankKeeper
	powKeeper      PowKeeper
	treasuryKeeper TreasuryKeeper
	router         baseapp.MessageRouter
}

func NewKeeper(cdc codec.Codec, storeKey types.StoreKey, bankKeeper BankKeeper, powKeeper PowKeeper, treasuryKeeper TreasuryKeeper, router baseapp.MessageRouter) Keeper {
	return Keeper{
		cdc:            cdc,
		storeKey:       storeKey,
		bankKeeper:     bankKeeper,
		powKeeper:      powKeeper,
		treasuryKeeper: treasuryKeeper,
		router:         router,
	}
}

func (k Keeper) SubmitProposal(ctx sdk.Context, title string) {
	ctx.Logger().Info("Proposal submitted", "title", title)
}

func (k Keeper) SetVotingPeriod(ctx sdk.Context, votingPeriod int64) {
	if k.storeKey == nil {
		return
	}
	store := ctx.KVStore(k.storeKey)
	bz := sdk.Uint64ToBigEndian(uint64(votingPeriod))
	store.Set([]byte("voting_period"), bz)
}

func (k Keeper) GetVotingPeriod(ctx sdk.Context) int64 {
	if k.storeKey == nil {
		return 0
	}
	store := ctx.KVStore(k.storeKey)
	bz := store.Get([]byte("voting_period"))
	if bz == nil {
		return 0
	}
	return int64(sdk.BigEndianToUint64(bz))
}

func (k Keeper) Heartbeat(ctx sdk.Context) {
	if k.storeKey == nil {
		return
	}
	ctx.KVStore(k.storeKey).Set([]byte("last_seen_height"), sdk.Uint64ToBigEndian(uint64(ctx.BlockHeight())))
}

func (k Keeper) SetMinDeposit(ctx sdk.Context, minDeposit int64) {
	if k.storeKey == nil {
		return
	}
	store := ctx.KVStore(k.storeKey)
	store.Set([]byte("min_deposit"), sdk.Uint64ToBigEndian(uint64(minDeposit)))
}

func (k Keeper) GetMinDeposit(ctx sdk.Context) int64 {
	if k.storeKey == nil {
		return 0
	}
	store := ctx.KVStore(k.storeKey)
	bz := store.Get([]byte("min_deposit"))
	if bz == nil {
		return 0
	}
	return int64(sdk.BigEndianToUint64(bz))
}

func (k Keeper) SetDepositPeriod(ctx sdk.Context, depositPeriod int64) {
	if k.storeKey == nil {
		return
	}
	store := ctx.KVStore(k.storeKey)
	store.Set([]byte("deposit_period"), sdk.Uint64ToBigEndian(uint64(depositPeriod)))
}

func (k Keeper) GetDepositPeriod(ctx sdk.Context) int64 {
	if k.storeKey == nil {
		return 0
	}
	store := ctx.KVStore(k.storeKey)
	bz := store.Get([]byte("deposit_period"))
	if bz == nil {
		return 0
	}
	return int64(sdk.BigEndianToUint64(bz))
}

func (k Keeper) NextProposalID(ctx sdk.Context) uint64 {
	store := ctx.KVStore(k.storeKey)
	bz := store.Get(KeyNextProposalID)
	var id uint64 = 1
	if bz != nil {
		id = sdk.BigEndianToUint64(bz)
	}
	store.Set(KeyNextProposalID, sdk.Uint64ToBigEndian(id+1))
	return id
}

// addDeposit transfers amount from depositor into the governance module
// account, accumulates it against the proposal's existing deposit
// (combining with any prior contribution from the same depositor), and
// transitions the proposal into its voting period the moment MinDeposit
// is met.
func (k Keeper) addDeposit(ctx sdk.Context, proposalID uint64, depositor sdk.AccAddress, amount math.Int) error {
	coins := sdk.NewCoins(sdk.NewCoin("uaeth", amount))
	if err := k.bankKeeper.SendCoinsFromAccountToModule(ctx, depositor, ModuleName, coins); err != nil {
		return sdkerrors.Wrapf(err, "failed to transfer deposit")
	}

	existingAmount := math.ZeroInt()
	if existing, ok := k.GetDeposit(ctx, proposalID, depositor); ok {
		parsed, parseOk := math.NewIntFromString(existing.Amount)
		if parseOk {
			existingAmount = parsed
		}
	}
	newTotal := existingAmount.Add(amount)
	k.SetDeposit(ctx, Deposit{
		ProposalId: proposalID,
		Depositor:  depositor.String(),
		Amount:     newTotal.String(),
	})

	proposal, ok := k.GetProposal(ctx, proposalID)
	if !ok {
		return sdkerrors.Wrapf(ErrProposalNotFound, "proposal %d disappeared mid-deposit", proposalID)
	}

	currentTotal := math.ZeroInt()
	if parsed, parseOk := math.NewIntFromString(proposal.TotalDeposit); parseOk {
		currentTotal = parsed
	}
	newProposalTotal := currentTotal.Add(amount)
	proposal.TotalDeposit = newProposalTotal.String()

	minDeposit := k.GetMinDeposit(ctx)
	if newProposalTotal.GTE(math.NewInt(minDeposit)) && proposal.Status == ProposalStatus_PROPOSAL_STATUS_DEPOSIT_PERIOD {
		votingPeriod := k.GetVotingPeriod(ctx)
		proposal.Status = ProposalStatus_PROPOSAL_STATUS_VOTING_PERIOD
		proposal.VotingStartTime = ctx.BlockTime().Unix()
		proposal.VotingEndTime = proposal.VotingStartTime + votingPeriod
	}

	k.SetProposal(ctx, proposal)
	return nil
}
func proposalKey(id uint64) []byte {
	return append(KeyProposalPrefix, sdk.Uint64ToBigEndian(id)...)
}

func (k Keeper) SetProposal(ctx sdk.Context, proposal Proposal) {
	bz := k.cdc.MustMarshal(&proposal)
	store := ctx.KVStore(k.storeKey)
	store.Set(proposalKey(proposal.Id), bz)
	if proposalQueueOn(ctx) {
		if isOpen(proposal.Status) {
			store.Set(openProposalKey(proposal.Id), []byte{1})
		} else {
			store.Delete(openProposalKey(proposal.Id))
		}
	}
}

// ProposalQueueOn reports whether the open-proposal index, the deposit
// floor and the size limits apply to ctx's block.
func ProposalQueueOn(ctx sdk.Context) bool { return proposalQueueOn(ctx) }

func proposalQueueOn(ctx sdk.Context) bool {
	return gates.Hardening(ctx, proposalQueueHeight)
}

func isOpen(status ProposalStatus) bool {
	return status == ProposalStatus_PROPOSAL_STATUS_DEPOSIT_PERIOD || status == ProposalStatus_PROPOSAL_STATUS_VOTING_PERIOD
}

func openProposalKey(id uint64) []byte {
	return append(append([]byte{}, KeyOpenProposalPrefix...), sdk.Uint64ToBigEndian(id)...)
}

// openProposals is every proposal in its deposit or voting period, in id
// order, read through the open index. The first call from
// ProposalQueueHeight builds the index from the proposals already there.
func (k Keeper) openProposals(ctx sdk.Context) []Proposal {
	store := ctx.KVStore(k.storeKey)
	if !store.Has(KeyOpenIndexBuilt) {
		for _, p := range k.IterateProposals(ctx) {
			if isOpen(p.Status) {
				store.Set(openProposalKey(p.Id), []byte{1})
			}
		}
		store.Set(KeyOpenIndexBuilt, []byte{1})
	}
	iterator := storetypes.KVStorePrefixIterator(store, KeyOpenProposalPrefix)
	var ids []uint64
	for ; iterator.Valid(); iterator.Next() {
		ids = append(ids, sdk.BigEndianToUint64(iterator.Key()[len(KeyOpenProposalPrefix):]))
	}
	iterator.Close()
	var proposals []Proposal
	for _, id := range ids {
		if p, ok := k.GetProposal(ctx, id); ok {
			proposals = append(proposals, p)
		}
	}
	return proposals
}

// checkSubmission is what a new proposal must meet from
// ProposalQueueHeight: a first deposit of at least MinDeposit divided by
// MinInitialDepositDivisor, and a bounded size.
func (k Keeper) checkSubmission(ctx sdk.Context, deposit math.Int, amountLen, executeMsgBytes int) error {
	if !proposalQueueOn(ctx) {
		return nil
	}
	if floor := math.NewInt(k.GetMinDeposit(ctx)).QuoRaw(MinInitialDepositDivisor); deposit.LT(floor) {
		return sdkerrors.Wrapf(ErrInvalidDeposit, "a proposal's first deposit must be at least %suaeth, got %s", floor, deposit)
	}
	if amountLen > MaxSpendAmountLen {
		return sdkerrors.Wrapf(ErrInvalidAmount, "amount is %d characters, at most %d", amountLen, MaxSpendAmountLen)
	}
	if executeMsgBytes > MaxExecuteMsgBytes {
		return sdkerrors.Wrapf(ErrInvalidExecuteMsg, "execute_msg is %d bytes, at most %d", executeMsgBytes, MaxExecuteMsgBytes)
	}
	return nil
}

func (k Keeper) GetProposal(ctx sdk.Context, id uint64) (Proposal, bool) {
	bz := ctx.KVStore(k.storeKey).Get(proposalKey(id))
	if bz == nil {
		return Proposal{}, false
	}
	var proposal Proposal
	k.cdc.MustUnmarshal(bz, &proposal)
	return proposal, true
}

func (k Keeper) IterateProposals(ctx sdk.Context) []Proposal {
	store := ctx.KVStore(k.storeKey)
	iterator := storetypes.KVStorePrefixIterator(store, KeyProposalPrefix)
	defer iterator.Close()

	var proposals []Proposal
	for ; iterator.Valid(); iterator.Next() {
		var proposal Proposal
		k.cdc.MustUnmarshal(iterator.Value(), &proposal)
		proposals = append(proposals, proposal)
	}
	return proposals
}

func depositKey(proposalID uint64, depositor sdk.AccAddress) []byte {
	key := append(KeyDepositPrefix, sdk.Uint64ToBigEndian(proposalID)...)
	return append(key, depositor.Bytes()...)
}

func depositPrefixForProposal(proposalID uint64) []byte {
	return append(KeyDepositPrefix, sdk.Uint64ToBigEndian(proposalID)...)
}

func (k Keeper) SetDeposit(ctx sdk.Context, deposit Deposit) {
	bz := k.cdc.MustMarshal(&deposit)
	depositorAddr, err := sdk.AccAddressFromBech32(deposit.Depositor)
	if err != nil {
		return
	}
	ctx.KVStore(k.storeKey).Set(depositKey(deposit.ProposalId, depositorAddr), bz)
}

func (k Keeper) GetDeposit(ctx sdk.Context, proposalID uint64, depositor sdk.AccAddress) (Deposit, bool) {
	bz := ctx.KVStore(k.storeKey).Get(depositKey(proposalID, depositor))
	if bz == nil {
		return Deposit{}, false
	}
	var deposit Deposit
	k.cdc.MustUnmarshal(bz, &deposit)
	return deposit, true
}

func (k Keeper) IterateDeposits(ctx sdk.Context, proposalID uint64) []Deposit {
	store := ctx.KVStore(k.storeKey)
	prefix := depositPrefixForProposal(proposalID)
	iterator := types.KVStorePrefixIterator(store, prefix)
	defer iterator.Close()

	var deposits []Deposit
	for ; iterator.Valid(); iterator.Next() {
		var deposit Deposit
		k.cdc.MustUnmarshal(iterator.Value(), &deposit)
		deposits = append(deposits, deposit)
	}
	return deposits
}

// ExpireProposal transitions a deposit-period proposal that never met
// MinDeposit within its deposit window to expired status, burning
// whatever deposit was accumulated -- per the locked design, a deposit
// is refunded on pass, burned on fail OR expiry. There's no "refund on
// expiry" case; failing to attract enough support within the window is
// treated the same as failing outright.
func (k Keeper) ExpireProposal(ctx sdk.Context, proposal Proposal) error {
	deposits := k.IterateDeposits(ctx, proposal.Id)
	for _, d := range deposits {
		amount, ok := math.NewIntFromString(d.Amount)
		if !ok || !amount.IsPositive() {
			continue
		}
		coins := sdk.NewCoins(sdk.NewCoin("uaeth", amount))
		if err := k.bankKeeper.BurnCoins(ctx, ModuleName, coins); err != nil {
			return sdkerrors.Wrapf(err, "failed to burn deposit for expired proposal %d", proposal.Id)
		}
	}

	proposal.Status = ProposalStatus_PROPOSAL_STATUS_EXPIRED
	k.SetProposal(ctx, proposal)
	return nil
}

// ProcessProposalLifecycle checks every proposal and advances it if its
// current period has ended: deposit-period proposals that missed
// MinDeposit are expired (deposit burned), and voting-period proposals
// whose window has closed are tallied and resolved. Called from
// EndBlock every block.
func (k Keeper) ProcessProposalLifecycle(ctx sdk.Context) {
	now := ctx.BlockTime().Unix()
	quorumThreshold := k.computeQuorumThreshold(ctx)

	var proposals []Proposal
	if proposalQueueOn(ctx) {
		proposals = k.openProposals(ctx)
	} else {
		proposals = k.IterateProposals(ctx)
	}
	for _, proposal := range proposals {
		switch proposal.Status {
		case ProposalStatus_PROPOSAL_STATUS_DEPOSIT_PERIOD:
			if now > proposal.DepositEndTime {
				if err := k.ExpireProposal(ctx, proposal); err != nil {
					k.Logger(ctx).Error("failed to expire proposal", "proposal_id", proposal.Id, "error", err)
				}
			}
		case ProposalStatus_PROPOSAL_STATUS_VOTING_PERIOD:
			if now > proposal.VotingEndTime {
				if err := k.ResolveProposal(ctx, proposal, quorumThreshold); err != nil {
					k.Logger(ctx).Error("failed to resolve proposal", "proposal_id", proposal.Id, "error", err)
				}
			}
		}
	}
}

// computeQuorumThreshold returns the minimum number of validators who
// must cast a still-valid vote for a proposal's resolution to count at
// all, per the locked 60% quorum spec.
//
// Before QuorumActiveValidatorCountActivationHeight, this is 60% of
// x/pow's TopKSize (the fixed target validator-set size) -- computed
// dynamically rather than hardcoded, so a future governance-driven
// change to TopKSize doesn't silently leave this quorum number stale.
// At and after that height, it's 60% of the validators actually bonded
// right now, with a floor of 1 so that zero active validators can
// never yield a zero quorum threshold that lets a proposal with zero
// real votes trivially pass. See that constant's doc comment for why
// this is a deliberate, height-gated policy change rather than a plain
// bug fix.
func (k Keeper) computeQuorumThreshold(ctx sdk.Context) int64 {
	if gates.On(ctx, QuorumActiveValidatorCountActivationHeight) {
		active := k.powKeeper.GetActiveValidatorCount(ctx)
		if active == 0 {
			return 1
		}
		// Ceiling division: (active*6 + 9) / 10 computes ceil(active * 0.6)
		// using only integer math, avoiding any float/Dec rounding subtlety.
		return (active*6 + 9) / 10
	}
	topK := k.powKeeper.GetTopKSize(ctx)
	// Ceiling division: (topK*6 + 9) / 10 computes ceil(topK * 0.6)
	// using only integer math, avoiding any float/Dec rounding subtlety.
	return (topK*6 + 9) / 10
}

func (k Keeper) Logger(ctx sdk.Context) log.Logger {
	return ctx.Logger().With("module", "x/"+ModuleName)
}

func voteKey(proposalID uint64, voter sdk.AccAddress) []byte {
	key := append(KeyVotePrefix, sdk.Uint64ToBigEndian(proposalID)...)
	return append(key, voter.Bytes()...)
}

func votePrefixForProposal(proposalID uint64) []byte {
	return append(KeyVotePrefix, sdk.Uint64ToBigEndian(proposalID)...)
}

// SetVote stores a vote, keyed by (proposalID, voter) -- casting a second
// vote for the same proposal overwrites the first, matching standard
// Cosmos governance behavior (a validator may change their vote any time
// before voting closes).
func (k Keeper) SetVote(ctx sdk.Context, vote Vote) {
	voterAddr, err := sdk.AccAddressFromBech32(vote.Voter)
	if err != nil {
		return
	}
	bz := k.cdc.MustMarshal(&vote)
	ctx.KVStore(k.storeKey).Set(voteKey(vote.ProposalId, voterAddr), bz)
}

func (k Keeper) GetVote(ctx sdk.Context, proposalID uint64, voter sdk.AccAddress) (Vote, bool) {
	bz := ctx.KVStore(k.storeKey).Get(voteKey(proposalID, voter))
	if bz == nil {
		return Vote{}, false
	}
	var vote Vote
	k.cdc.MustUnmarshal(bz, &vote)
	return vote, true
}

func (k Keeper) IterateVotes(ctx sdk.Context, proposalID uint64) []Vote {
	store := ctx.KVStore(k.storeKey)
	iterator := types.KVStorePrefixIterator(store, votePrefixForProposal(proposalID))
	defer iterator.Close()

	var votes []Vote
	for ; iterator.Valid(); iterator.Next() {
		var vote Vote
		k.cdc.MustUnmarshal(iterator.Value(), &vote)
		votes = append(votes, vote)
	}
	return votes
}

// TallyResult holds the intermediate computed values from tallying a
// proposal's votes, useful both for resolution and for future querying
// (e.g. showing users why a proposal passed/failed).
type TallyResult struct {
	ValidVoterCount int64
	YesPower        math.LegacyDec
	NoPower         math.LegacyDec
	AbstainPower    math.LegacyDec
	VetoPower       math.LegacyDec
}

// TallyVotes re-checks each voter's CURRENT active-validator status
// (not their status at cast time) and sums tenure-weighted power by
// option. A voter who has since fallen out of Top-K or been slashed is
// excluded entirely -- not counted toward quorum, not counted toward
// any option's power. This is deliberate: a validator slashed for
// misbehavior after voting should not retain influence over the
// outcome via a vote cast before their misbehavior was caught.
func (k Keeper) TallyVotes(ctx sdk.Context, proposalID uint64) TallyResult {
	result := TallyResult{
		YesPower:     math.LegacyZeroDec(),
		NoPower:      math.LegacyZeroDec(),
		AbstainPower: math.LegacyZeroDec(),
		VetoPower:    math.LegacyZeroDec(),
	}

	for _, vote := range k.IterateVotes(ctx, proposalID) {
		voterAddr, err := sdk.AccAddressFromBech32(vote.Voter)
		if err != nil {
			continue
		}
		if !k.powKeeper.IsActiveValidator(ctx, voterAddr) {
			continue
		}

		var weight math.LegacyDec
		if gates.On(ctx, PowerWeightedVotingHeight) {
			weight = k.voteWeight(ctx, voterAddr)
		} else {
			weight, err = math.LegacyNewDecFromStr(vote.Weight)
			if err != nil {
				continue
			}
		}

		result.ValidVoterCount++
		switch vote.Option {
		case VoteOption_VOTE_OPTION_YES:
			result.YesPower = result.YesPower.Add(weight)
		case VoteOption_VOTE_OPTION_NO:
			result.NoPower = result.NoPower.Add(weight)
		case VoteOption_VOTE_OPTION_ABSTAIN:
			result.AbstainPower = result.AbstainPower.Add(weight)
		case VoteOption_VOTE_OPTION_NO_WITH_VETO:
			result.VetoPower = result.VetoPower.Add(weight)
		}
	}

	return result
}

// voteWeight is what addr's vote counts for from PowerWeightedVotingHeight:
// its current voting power times its tenure ratio, read at tally. An
// address that isn't an active validator weighs nothing.
func (k Keeper) voteWeight(ctx sdk.Context, addr sdk.AccAddress) math.LegacyDec {
	power := k.powKeeper.GetValidatorVotingPower(ctx, addr)
	if power <= 0 {
		return math.LegacyZeroDec()
	}
	return math.LegacyNewDec(power).Mul(k.powKeeper.GetValidatorTenureRatio(ctx, addr))
}

// TotalVoteWeight is the summed voteWeight of every active validator:
// the base that quorum is measured against from PowerWeightedVotingHeight.
func (k Keeper) TotalVoteWeight(ctx sdk.Context) math.LegacyDec {
	total := math.LegacyZeroDec()
	for _, addr := range k.powKeeper.IterateActiveValidators(ctx) {
		total = total.Add(k.voteWeight(ctx, addr))
	}
	return total
}

// weightQuorumMet reports whether the weight that voted, abstains
// included, reaches QuorumWeightBps of the active set's total weight.
// Never met while the total or the vote is zero.
func (k Keeper) weightQuorumMet(ctx sdk.Context, result TallyResult) bool {
	total := k.TotalVoteWeight(ctx)
	voted := result.YesPower.Add(result.NoPower).Add(result.AbstainPower).Add(result.VetoPower)
	if !total.IsPositive() || !voted.IsPositive() {
		return false
	}
	return voted.MulInt64(10_000).GTE(total.MulInt64(QuorumWeightBps))
}

// QuorumWeightNeeded is the weight that must vote for quorum from
// PowerWeightedVotingHeight, rounded up to a whole unit of power.
func (k Keeper) QuorumWeightNeeded(ctx sdk.Context) int64 {
	return k.TotalVoteWeight(ctx).MulInt64(QuorumWeightBps).QuoInt64(10_000).Ceil().TruncateInt64()
}

// ResolveProposal tallies votes for a proposal whose voting period has
// closed and transitions it to its final status:
//   - FAILED_QUORUM if fewer than QuorumThreshold validators cast a
//     still-valid vote (deposit burned)
//   - REJECTED if veto power reaches at least 1/3 of non-abstain power
//     cast, regardless of the yes/no ratio (deposit burned)
//   - PASSED if yes power reaches at least 2/3 of non-abstain power
//     cast (deposit refunded)
//   - REJECTED otherwise, including an exact tie (deposit burned) --
//     "ties fail to pass, status quo wins"
func (k Keeper) ResolveProposal(ctx sdk.Context, proposal Proposal, quorumThreshold int64) error {
	result := k.TallyVotes(ctx, proposal.Id)

	quorumFailed := result.ValidVoterCount < quorumThreshold
	if gates.On(ctx, PowerWeightedVotingHeight) {
		quorumFailed = !k.weightQuorumMet(ctx, result)
	}
	if quorumFailed {
		proposal.Status = ProposalStatus_PROPOSAL_STATUS_FAILED_QUORUM
		k.SetProposal(ctx, proposal)
		return k.burnDeposits(ctx, proposal.Id)
	}

	nonAbstainPower := result.YesPower.Add(result.NoPower).Add(result.VetoPower)

	if !nonAbstainPower.IsZero() {
		vetoRatio := result.VetoPower.Quo(nonAbstainPower)
		if vetoRatio.GTE(math.LegacyNewDec(1).QuoInt64(3)) {
			proposal.Status = ProposalStatus_PROPOSAL_STATUS_REJECTED
			k.SetProposal(ctx, proposal)
			return k.burnDeposits(ctx, proposal.Id)
		}

		yesRatio := result.YesPower.Quo(nonAbstainPower)
		if yesRatio.GTE(math.LegacyNewDec(2).QuoInt64(3)) {
			if gates.On(ctx, ParamChangeGovernanceActivationHeight) {
				return k.resolvePassedProposal(ctx, proposal)
			}

			proposal.Status = ProposalStatus_PROPOSAL_STATUS_PASSED
			k.SetProposal(ctx, proposal)

			if err := k.executeTreasurySpend(ctx, proposal); err != nil {
				// The proposal has already genuinely passed by community vote --
				// a failure here (e.g. treasury genuinely lacks sufficient funds)
				// is an execution problem, not a reason to silently pretend the
				// vote didn't happen. Logged, not swallowed; the proposal stays
				// marked PASSED (the vote outcome is a fact regardless of
				// execution success) and deposit still refunds, since the
				// depositors did nothing wrong.
				k.Logger(ctx).Error("proposal passed but treasury execution failed", "proposal_id", proposal.Id, "error", err)
			}

			return k.refundDeposits(ctx, proposal.Id)
		}
	}

	proposal.Status = ProposalStatus_PROPOSAL_STATUS_REJECTED
	k.SetProposal(ctx, proposal)
	return k.burnDeposits(ctx, proposal.Id)
}

func (k Keeper) burnDeposits(ctx sdk.Context, proposalID uint64) error {
	for _, d := range k.IterateDeposits(ctx, proposalID) {
		amount, ok := math.NewIntFromString(d.Amount)
		if !ok || !amount.IsPositive() {
			continue
		}
		coins := sdk.NewCoins(sdk.NewCoin("uaeth", amount))
		if err := k.bankKeeper.BurnCoins(ctx, ModuleName, coins); err != nil {
			return sdkerrors.Wrapf(err, "failed to burn deposit for proposal %d", proposalID)
		}
	}
	return nil
}

func (k Keeper) refundDeposits(ctx sdk.Context, proposalID uint64) error {
	for _, d := range k.IterateDeposits(ctx, proposalID) {
		depositorAddr, err := sdk.AccAddressFromBech32(d.Depositor)
		if err != nil {
			continue
		}
		amount, ok := math.NewIntFromString(d.Amount)
		if !ok || !amount.IsPositive() {
			continue
		}
		coins := sdk.NewCoins(sdk.NewCoin("uaeth", amount))
		if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, ModuleName, depositorAddr, coins); err != nil {
			return sdkerrors.Wrapf(err, "failed to refund deposit for proposal %d", proposalID)
		}
	}
	return nil
}

// executeTreasurySpend transfers a passed proposal's specified amount
// from the governance module account to its named recipient. This is
// v1 scope per the locked design -- treasury-spend only; parameter
// changes are an explicitly deferred v1.1 fast-follow.
func (k Keeper) executeTreasurySpend(ctx sdk.Context, proposal Proposal) error {
	if err := k.checkSpread(ctx, "a treasury spend"); err != nil {
		return err
	}

	recipientAddr, err := sdk.AccAddressFromBech32(proposal.Recipient)
	if err != nil {
		return sdkerrors.Wrapf(err, "invalid recipient address on passed proposal %d", proposal.Id)
	}

	if gates.On(ctx, TreasuryCoinSpendActivationHeight) {
		coin, err := ParseSpendAmount(proposal.Amount)
		if err != nil {
			return sdkerrors.Wrapf(ErrInvalidDeposit, "%s on passed proposal %d", err, proposal.Id)
		}
		if coin.Denom != SpendLedgerDenom {
			return k.treasuryKeeper.SpendCoin(ctx, recipientAddr, coin)
		}
		return k.treasuryKeeper.Spend(ctx, recipientAddr, coin.Amount)
	}

	amount, ok := math.NewIntFromString(proposal.Amount)
	if !ok || !amount.IsPositive() {
		return sdkerrors.Wrapf(ErrInvalidDeposit, "invalid or non-positive amount %q on passed proposal %d", proposal.Amount, proposal.Id)
	}

	// Routes through x/treasury's own Spend method rather than moving
	// coins directly from governance's own module account -- fixes a bug
	// found live: governance previously paid execution out of the same
	// pool holding pending deposits, which could leave insufficient
	// funds for an unrelated deposit refund. Treasury is the single
	// source of truth for spendable funds; governance only authorizes.
	return k.treasuryKeeper.Spend(ctx, recipientAddr, amount)
}

// resolvePassedProposal executes a passed proposal's action (a
// treasury spend, or for a param-change proposal, its packed
// execute_msg) in a cached context, writing state back only on
// success -- mirroring stock Cosmos SDK gov's own pattern
// (x/gov/keeper/abci.go) for the same reason: a failing execution must
// never leak partial state changes, and must land in a genuinely
// distinct status (EXECUTION_FAILED) instead of being silently
// recorded as PASSED. Gated by ParamChangeGovernanceActivationHeight
// -- see that constant's doc comment for why this differs from the
// pre-gate behavior still used for treasury-spend proposals below
// this height.
func (k Keeper) resolvePassedProposal(ctx sdk.Context, proposal Proposal) error {
	cacheCtx, writeCache := ctx.CacheContext()

	execErr := safeExecute(func() error {
		switch proposal.ProposalType {
		case ProposalType_PROPOSAL_TYPE_PARAM_CHANGE:
			return k.executeParamChange(cacheCtx, proposal)
		default:
			return k.executeTreasurySpend(cacheCtx, proposal)
		}
	})

	if execErr != nil {
		proposal.Status = ProposalStatus_PROPOSAL_STATUS_EXECUTION_FAILED
		k.SetProposal(ctx, proposal)
		k.Logger(ctx).Error("proposal passed but execution failed", "proposal_id", proposal.Id, "proposal_type", proposal.ProposalType, "error", execErr)
	} else {
		writeCache()
		proposal.Status = ProposalStatus_PROPOSAL_STATUS_PASSED
		k.SetProposal(ctx, proposal)
	}

	// Deposits refund regardless of execution outcome -- the vote
	// genuinely passed either way, and the depositors did nothing
	// wrong if the proposal's own action later failed to execute.
	return k.refundDeposits(ctx, proposal.Id)
}

// safeExecute runs a passed proposal's action and turns a panic into an
// error, as the SDK's own x/gov does (safeExecuteHandler in
// x/gov/abci.go). The action runs in EndBlock, where no transaction's
// recovery applies: a message handler that panics on the message a
// proposal carries would otherwise stop every node at that block. With
// it the proposal lands as EXECUTION_FAILED and its cached writes are
// dropped. A panic here never happened on the testnet (the chain would
// have stopped), so history replays unchanged and it needs no height.
func safeExecute(run func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("proposal execution panicked: %v", r)
		}
	}()
	return run()
}

// executeParamChange unpacks and routes a param-change proposal's
// execute_msg. Re-validating the handler exists here (not just
// trusting SubmitParamChangeProposal's own submission-time check) is
// deliberate: the message router's set of registered handlers is
// itself part of the running binary, and a proposal can sit through a
// multi-day voting period during which nothing guarantees the exact
// same binary (and therefore the exact same registered routes) is
// still running.
func (k Keeper) executeParamChange(ctx sdk.Context, proposal Proposal) error {
	var sdkMsg sdk.Msg
	if err := k.cdc.InterfaceRegistry().UnpackAny(proposal.ExecuteMsg, &sdkMsg); err != nil {
		return sdkerrors.Wrapf(ErrInvalidExecuteMsg, "could not unpack execute_msg: %s", err)
	}

	handler := k.router.Handler(sdkMsg)
	if handler == nil {
		return sdkerrors.Wrapf(ErrUnroutableProposalMsg, "no registered handler for %s", sdk.MsgTypeURL(sdkMsg))
	}

	if err := k.checkParamChange(ctx, sdkMsg); err != nil {
		return err
	}
	if err := k.checkDelegation(ctx, sdkMsg); err != nil {
		return err
	}

	_, err := handler(ctx, sdkMsg)
	return err
}
