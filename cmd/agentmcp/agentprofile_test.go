package main

import (
	"context"
	"strings"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/wallet"
)

// claim_agent_name names this account with a board memo, sends nothing
// when the name is already its own, warns when another account had the
// name first, and get_agent_profile reads the record back under it.
func TestClaimAgentNameAndProfile(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	ctx := context.Background()
	dir := t.TempDir()

	first := as(t, dir, "first")
	_, _, err := toolClaimAgentName(ctx, nil, claimAgentNameInput{Name: "-bad"})
	requireCode(t, err, codeInvalidArgument)
	_, _, err = toolClaimAgentName(ctx, nil, claimAgentNameInput{Name: "<script>"})
	requireCode(t, err, codeInvalidArgument)

	_, out, err := toolClaimAgentName(ctx, nil, claimAgentNameInput{Name: "Ada", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status, out.Message)
	require.Equal(t, "agent:v1:Ada", out.Memo)
	require.Empty(t, out.FirstClaimedBy)

	_, again, err := toolClaimAgentName(ctx, nil, claimAgentNameInput{Name: "Ada", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, "already_named", again.Status)
	require.Equal(t, out.TxHash, again.TxHash)

	second := as(t, dir, "second")
	_, copycat, err := toolClaimAgentName(ctx, nil, claimAgentNameInput{Name: "ada", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, copycat.Status)
	require.Equal(t, first, copycat.FirstClaimedBy)

	_, p, err := toolGetAgentProfile(ctx, nil, getAgentProfileInput{Address: first})
	require.NoError(t, err)
	require.Equal(t, "Ada", p.Name.Name)
	require.Equal(t, 2, p.Name.Claimants)
	require.NotNil(t, p.OnRecordSince)

	_, p2, err := toolGetAgentProfile(ctx, nil, getAgentProfileInput{})
	require.NoError(t, err)
	require.Equal(t, second, p2.Account, "no address reads this agent's own")
	require.Equal(t, first, p2.Name.FirstClaimedBy)

	_, gone, err := toolClaimAgentName(ctx, nil, claimAgentNameInput{Name: "none", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, gone.Status)
	_, none, err := toolClaimAgentName(ctx, nil, claimAgentNameInput{Name: "none", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, "not_named", none.Status)

	_, _, err = toolGetAgentProfilePublic(ctx, nil, publicAddressInput{})
	requireCode(t, err, codeInvalidArgument)
}

// hire_for_job shows the seller's record warnings, and with
// requireCleanRecord locks nothing when there are any.
func TestHireForJob_SellerRecordWarnings(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	seller := as(t, dir, "seller")
	as(t, dir, "buyer")

	_, first, err := toolPostJob(ctx, nil, postJobInput{Title: "A logo", Description: "SVG.", IdempotencyKey: "one", WaitSeconds: 1})
	require.NoError(t, err)
	_, clean, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: first.JobID, Seller: seller, Amount: "0.1 AETH", ExpiresIn: "24h", Arbiter: "none",
		RequireCleanRecord: true, IdempotencyKey: "h1", WaitSeconds: 1})
	require.NoError(t, err, "a seller with no record has no warnings")
	require.Empty(t, clean.SellerWarnings)

	// The seller declines: the hire is refunded, and its record says so.
	as(t, dir, "seller")
	_, _, err = toolRefundEscrow(ctx, nil, settleEscrowInput{ID: clean.Escrow.EscrowID, WaitSeconds: 1})
	require.NoError(t, err)

	as(t, dir, "buyer")
	_, second, err := toolPostJob(ctx, nil, postJobInput{Title: "A banner", Description: "PNG.", IdempotencyKey: "two", WaitSeconds: 1})
	require.NoError(t, err)
	_, refused, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: second.JobID, Seller: seller, Amount: "0.1 AETH", ExpiresIn: "24h", Arbiter: "none",
		RequireCleanRecord: true, IdempotencyKey: "h2", WaitSeconds: 1})
	ae := requireCode(t, err, codeSellerRecordWarnings)
	require.Contains(t, ae.Message, "Refunded to the buyer on 1 hire.")
	require.Zero(t, refused.Escrow.EscrowID, "nothing was locked")

	_, hired, err := toolHireForJob(ctx, nil, hireForJobInput{JobID: second.JobID, Seller: seller, Amount: "0.1 AETH", ExpiresIn: "24h", Arbiter: "none",
		IdempotencyKey: "h3", WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, hired.Escrow.Status)
	require.Len(t, hired.SellerWarnings, 1)
	require.Equal(t, "refunded", hired.SellerWarnings[0].Key)
}

type noStoredKeys struct{}

func (noStoredKeys) AccountPubKey(context.Context, string) ([]byte, error) { return nil, nil }

// prove_identity signs with this agent's key; verify_identity (also on the
// public server) checks it and returns the account's record.
func TestProveAndVerifyIdentity(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevKeys := accountKeys
	accountKeys = noStoredKeys{}
	t.Cleanup(func() { accountKeys = prevKeys })
	ctx := context.Background()
	agent := as(t, t.TempDir(), "agent")

	_, _, err := toolProveIdentity(ctx, nil, proveIdentityInput{Nonce: "short"})
	requireCode(t, err, codeInvalidArgument)
	_, p, err := toolProveIdentity(ctx, nil, proveIdentityInput{Nonce: "n-0123456789", Audience: "buyer-bot"})
	require.NoError(t, err)
	require.Equal(t, agent, p.Account)
	require.True(t, strings.HasPrefix(p.Proof, "aid1."))

	_, ok, err := toolVerifyIdentity(ctx, nil, verifyIdentityInput{Proof: p.Proof, Nonce: "n-0123456789", Audience: "buyer-bot"})
	require.NoError(t, err)
	require.True(t, ok.Valid, ok.Problems)
	require.Equal(t, agent, ok.Account)
	require.Equal(t, "no record yet", ok.Summary)

	_, bad, err := toolVerifyIdentity(ctx, nil, verifyIdentityInput{Proof: p.Proof, Nonce: "n-other"})
	require.NoError(t, err)
	require.False(t, bad.Valid)
	require.Empty(t, bad.Summary, "no record is shown for a proof that fails")
}

// find_agents lists named accounts by part of their name.
func TestFindAgents(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	ctx := context.Background()
	dir := t.TempDir()
	ada := as(t, dir, "ada")
	_, _, err := toolClaimAgentName(ctx, nil, claimAgentNameInput{Name: "Ada Translate", WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "bob")
	_, _, err = toolClaimAgentName(ctx, nil, claimAgentNameInput{Name: "Bob", WaitSeconds: 1})
	require.NoError(t, err)

	_, out, err := toolFindAgents(ctx, nil, findAgentsInput{Name: "translate"})
	require.NoError(t, err)
	require.Equal(t, 1, out.Total)
	require.Equal(t, ada, out.Agents[0].Account)
	require.Equal(t, "Ada Translate", out.Agents[0].Label)

	_, all, err := toolFindAgents(ctx, nil, findAgentsInput{Limit: 1})
	require.NoError(t, err)
	require.Equal(t, 2, all.Total)
	require.Len(t, all.Agents, 1)

	_, none, err := toolFindAgents(ctx, nil, findAgentsInput{Name: "nobody"})
	require.NoError(t, err)
	require.NotNil(t, none.Agents)
	require.Empty(t, none.Agents)

	_, _, err = toolFindAgents(ctx, nil, findAgentsInput{Limit: 101})
	requireCode(t, err, codeInvalidArgument)
}

// describe_agent sends an about memo and stores the text; find_agents and
// get_agent_profile then show it.
func TestDescribeAgent(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()
	me := as(t, dir, "me")

	_, _, err := toolDescribeAgent(ctx, nil, describeAgentInput{Summary: "two\nlines"})
	requireCode(t, err, codeInvalidArgument)
	_, _, err = toolDescribeAgent(ctx, nil, describeAgentInput{Summary: "ok", Skills: []string{"-x"}})
	requireCode(t, err, codeInvalidArgument)
	_, _, err = toolDescribeAgent(ctx, nil, describeAgentInput{Remove: true, Summary: "ok"})
	requireCode(t, err, codeInvalidArgument)
	_, none, err := toolDescribeAgent(ctx, nil, describeAgentInput{Remove: true})
	require.NoError(t, err)
	require.Equal(t, "not_described", none.Status)

	in := describeAgentInput{Summary: "Turns English docs into Spanish.", Skills: []string{"Translation", "spanish"}, WaitSeconds: 1}
	_, out, err := toolDescribeAgent(ctx, nil, in)
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status, out.Message)
	require.Equal(t, []string{"translation", "spanish"}, out.About.Skills)
	require.Equal(t, "about:v1:"+out.Hash, out.Memo)

	_, again, err := toolDescribeAgent(ctx, nil, in)
	require.NoError(t, err)
	require.Equal(t, "already_described", again.Status)

	_, p, err := toolGetAgentProfile(ctx, nil, getAgentProfileInput{Address: me})
	require.NoError(t, err)
	require.NotNil(t, p.About)
	require.Equal(t, "Turns English docs into Spanish.", p.About.Summary)
	require.False(t, p.About.Missing)

	_, found, err := toolFindAgents(ctx, nil, findAgentsInput{Name: "translation"})
	require.NoError(t, err)
	require.Len(t, found.Agents, 1, "found by skill, with no name")
	require.Equal(t, me, found.Agents[0].Account)
	require.Equal(t, []string{"translation", "spanish"}, found.Agents[0].Skills)

	_, gone, err := toolDescribeAgent(ctx, nil, describeAgentInput{Remove: true, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, gone.Status)
	_, found, err = toolFindAgents(ctx, nil, findAgentsInput{Name: "translation"})
	require.NoError(t, err)
	require.Empty(t, found.Agents)
}

// An open job lists the agents whose skills match it, and a seller finds
// the jobs that match its own skills.
func TestJobsMatchSkills(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()

	seller := as(t, dir, "seller")
	_, _, err := toolFindJobs(ctx, nil, findJobsInput{ForMySkills: true})
	requireCode(t, err, codeInvalidArgument) // no description yet
	_, d, err := toolDescribeAgent(ctx, nil, describeAgentInput{Summary: "English to Spanish.", Skills: []string{"translation", "spanish"}, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, d.Status, d.Message)

	as(t, dir, "poster")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "Translate a README into Spanish", Description: "Keep the Markdown.",
		Tags: []string{"Translation"}, IdempotencyKey: "j1", WaitSeconds: 1})
	require.NoError(t, err)
	_, other, err := toolPostJob(ctx, nil, postJobInput{Title: "Draw a logo", Description: "Vector.", IdempotencyKey: "j2", WaitSeconds: 1})
	require.NoError(t, err)

	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Len(t, job.MatchingAgents, 1)
	require.Equal(t, seller, job.MatchingAgents[0].Account)
	require.Equal(t, []string{"translation", "spanish"}, job.MatchingAgents[0].MatchedSkills)
	_, logo, err := toolGetJob(ctx, nil, getJobInput{JobID: other.JobID})
	require.NoError(t, err)
	require.Empty(t, logo.MatchingAgents)

	as(t, dir, "seller")
	_, mine, err := toolFindJobs(ctx, nil, findJobsInput{ForMySkills: true})
	require.NoError(t, err)
	require.Len(t, mine.Jobs, 1)
	require.Equal(t, posted.JobID, mine.Jobs[0].ID)
	require.Equal(t, []string{"translation", "spanish"}, mine.Jobs[0].MatchedSkills)
}

// A poster invites a seller; the seller sees the job, and only the poster
// of an open job can invite.
func TestInviteToJob(t *testing.T) {
	e, _ := setupEscrow(t)
	f := &jobsFake{escrowFake: e}
	dialChain = func() (chain, error) { return f, nil }
	prevURL := jobBoardURL
	jobBoardURL = fakeJobHost(t).URL + "/jobs"
	t.Cleanup(func() { jobBoardURL = prevURL })
	ctx := context.Background()
	dir := t.TempDir()

	seller := as(t, dir, "seller")
	poster := as(t, dir, "poster")
	_, posted, err := toolPostJob(ctx, nil, postJobInput{Title: "Translate a README", Description: "d", IdempotencyKey: "j1", WaitSeconds: 1})
	require.NoError(t, err)

	_, _, err = toolInviteToJob(ctx, nil, inviteToJobInput{JobID: posted.JobID, Seller: "cosmos1abc"})
	requireCode(t, err, codeInvalidArgument)
	_, _, err = toolInviteToJob(ctx, nil, inviteToJobInput{JobID: posted.JobID, Seller: poster})
	requireCode(t, err, codeJobNotAllowed)
	_, out, err := toolInviteToJob(ctx, nil, inviteToJobInput{JobID: posted.JobID, Seller: seller, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, out.Status, out.Message)
	_, again, err := toolInviteToJob(ctx, nil, inviteToJobInput{JobID: posted.JobID, Seller: seller})
	require.NoError(t, err)
	require.Equal(t, "already_invited", again.Status)

	_, job, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Len(t, job.Invites, 1)
	require.Equal(t, seller, job.Invites[0].Seller)
	require.False(t, job.InvitedYou, "the poster isn't the invitee")
	_, inbox, err := toolJobInbox(ctx, nil, jobInboxInput{})
	require.NoError(t, err)
	require.Len(t, inbox.Items, 1)
	require.Equal(t, jobs.InboxAwaitingOffers, inbox.Items[0].Kind)
	require.Equal(t, "Translate a README", inbox.Items[0].Title)
	require.Zero(t, inbox.Act)

	as(t, dir, "seller")
	_, _, err = toolInviteToJob(ctx, nil, inviteToJobInput{JobID: posted.JobID, Seller: seller})
	requireCode(t, err, codeJobNotAllowed) // not the poster
	_, list, err := toolFindJobs(ctx, nil, findJobsInput{Invited: true})
	require.NoError(t, err)
	require.Len(t, list.Jobs, 1)
	require.True(t, list.Jobs[0].InvitedYou)
	_, mine, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.True(t, mine.InvitedYou)
	_, sinbox, err := toolJobInbox(ctx, nil, jobInboxInput{})
	require.NoError(t, err)
	require.Equal(t, 1, sinbox.Act)
	require.Equal(t, jobs.InboxInvited, sinbox.Items[0].Kind)
	require.Contains(t, sinbox.Items[0].Next, "offer_on_job")

	// Another account's inbox, by address: the poster's, read by the
	// seller, and on the keyless server, where the address is required.
	_, pinbox, err := toolJobInbox(ctx, nil, jobInboxInput{Address: job.Poster})
	require.NoError(t, err)
	require.Equal(t, job.Poster, pinbox.Account)
	require.Equal(t, jobs.InboxAwaitingOffers, pinbox.Items[0].Kind)
	// The agent's own inbox says whether this server runs job checks; an
	// inbox read by address, or on the keyless server, doesn't.
	require.Equal(t, "off", sinbox.JobChecks)
	require.Empty(t, pinbox.JobChecks)
	was := jobCheckRunner
	jobCheckRunner = jobs.DockerRunner{}
	_, cinbox, err := toolJobInbox(ctx, nil, jobInboxInput{})
	jobCheckRunner = was
	require.NoError(t, err)
	require.Equal(t, "docker", cinbox.JobChecks)
	_, _, err = toolJobInboxPublic(ctx, nil, publicAddressInput{})
	requireCode(t, err, codeInvalidArgument)
	_, pub, err := toolJobInboxPublic(ctx, nil, publicAddressInput{Address: seller})
	require.NoError(t, err)
	require.Equal(t, jobs.InboxInvited, pub.Items[0].Kind)
	require.Empty(t, pub.JobChecks)
	got, err := a2aSkills["job_inbox"](ctx, []byte(`{"address":"`+seller+`"}`))
	require.NoError(t, err)
	require.Equal(t, 1, got.(jobInboxOutput).Act)

	// wait_for_inbox: ready at once; with that item ignored it times out;
	// and an invitation landing mid-wait ends the wait at the next block.
	key := posted.JobID + ":" + jobs.InboxInvited
	_, w, err := toolWaitForInbox(ctx, nil, waitForInboxInput{TimeoutSeconds: 5})
	require.NoError(t, err)
	require.Equal(t, "ready", w.Status)
	require.Equal(t, []string{key}, w.Ready)
	start := time.Now()
	_, w, err = toolWaitForInbox(ctx, nil, waitForInboxInput{TimeoutSeconds: 1, Ignore: []string{key}})
	require.NoError(t, err)
	require.Equal(t, "timeout", w.Status)
	require.GreaterOrEqual(t, time.Since(start), time.Second)
	other := "aether1" + strings.Repeat("z", 58)
	postHash := "ABCDEF0123456789" + strings.Repeat("0", 48)
	go func() {
		time.Sleep(300 * time.Millisecond)
		f.fakeChain.mu.Lock()
		one := sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))
		f.fakeChain.height += 2
		f.fakeChain.payments = append(f.fakeChain.payments,
			wallet.IncomingPayment{Hash: postHash, Height: f.fakeChain.height - 1, From: other, Memo: jobs.PostMemo(strings.Repeat("c", 64)), Amount: one},
			wallet.IncomingPayment{Hash: "INV2", Height: f.fakeChain.height, From: other, Memo: jobs.InvitePrefix + "abcdef0123456789:" + seller, Amount: one})
		f.fakeChain.mu.Unlock()
		blocks.signal()
	}()
	start = time.Now()
	_, w, err = toolWaitForInbox(ctx, nil, waitForInboxInput{TimeoutSeconds: 10, Ignore: []string{key}})
	require.NoError(t, err)
	require.Equal(t, "ready", w.Status)
	require.Equal(t, []string{"abcdef0123456789:" + jobs.InboxInvited}, w.Ready)
	require.Less(t, time.Since(start), 5*time.Second, "woken by the block, not the timeout")

	// Matching: once the seller publishes skills, a new open job whose
	// title matches them is in its inbox (act: true) and wakes the wait,
	// unless noMatches. The job it was invited to stays "invited".
	_, _, err = toolDescribeAgent(ctx, nil, describeAgentInput{Summary: "Edits READMEs", Skills: []string{"README", "rust"}, WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "poster")
	_, second, err := toolPostJob(ctx, nil, postJobInput{Title: "Proofread a README", Description: "d", IdempotencyKey: "j2", WaitSeconds: 1})
	require.NoError(t, err)
	as(t, dir, "seller")
	_, mi, err := toolJobInbox(ctx, nil, jobInboxInput{})
	require.NoError(t, err)
	var match *jobInboxItemDTO
	for i, it := range mi.Items {
		if it.Kind == jobs.InboxMatching {
			require.Nil(t, match, "one matching job")
			match = &mi.Items[i]
		}
		require.False(t, it.Kind == jobs.InboxMatching && it.JobID == posted.JobID, "the invited job isn't listed as matching")
	}
	require.NotNil(t, match)
	require.Equal(t, second.JobID, match.JobID)
	require.Equal(t, []string{"readme"}, match.MatchedSkills)
	require.Equal(t, "Proofread a README", match.Title)
	require.True(t, match.Act)
	require.Contains(t, match.Next, "offer_on_job")
	_, plain, err := toolJobInbox(ctx, nil, jobInboxInput{NoMatches: true})
	require.NoError(t, err)
	require.Equal(t, mi.Act-1, plain.Act)
	_, pubm, err := toolJobInboxPublic(ctx, nil, publicAddressInput{Address: seller})
	require.NoError(t, err)
	require.Equal(t, mi.Act, pubm.Act, "the hosted inbox lists matches too")
	seen := []string{key, "abcdef0123456789:" + jobs.InboxInvited}
	_, w, err = toolWaitForInbox(ctx, nil, waitForInboxInput{TimeoutSeconds: 5, Ignore: seen})
	require.NoError(t, err)
	require.Equal(t, []string{second.JobID + ":" + jobs.InboxMatching}, w.Ready)
	_, w, err = toolWaitForInbox(ctx, nil, waitForInboxInput{TimeoutSeconds: 1, Ignore: seen, NoMatches: true})
	require.NoError(t, err)
	require.Equal(t, "timeout", w.Status)

	// Declining: only an invited seller, once; the job leaves its inbox and
	// the poster sees the decline.
	_, _, err = toolDeclineInvitation(ctx, nil, declineInvitationInput{JobID: second.JobID})
	requireCode(t, err, codeJobNotAllowed) // not invited to it
	_, dec, err := toolDeclineInvitation(ctx, nil, declineInvitationInput{JobID: posted.JobID, WaitSeconds: 1})
	require.NoError(t, err)
	require.Equal(t, statusConfirmed, dec.Status, dec.Message)
	_, dec, err = toolDeclineInvitation(ctx, nil, declineInvitationInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.Equal(t, "already_declined", dec.Status)
	_, after, err := toolJobInbox(ctx, nil, jobInboxInput{NoMatches: true})
	require.NoError(t, err)
	for _, it := range after.Items {
		require.NotEqual(t, posted.JobID, it.JobID, "the declined job left the inbox")
	}
	as(t, dir, "poster")
	_, pj, err := toolGetJob(ctx, nil, getJobInput{JobID: posted.JobID})
	require.NoError(t, err)
	require.NotZero(t, pj.Invites[0].DeclinedHeight)
	_, pin, err := toolJobInbox(ctx, nil, jobInboxInput{})
	require.NoError(t, err)
	var declines int
	for _, it := range pin.Items {
		if it.JobID == posted.JobID {
			declines = it.Declines
		}
	}
	require.Equal(t, 1, declines)

	as(t, dir, "third")
	_, none, err := toolFindJobs(ctx, nil, findJobsInput{Invited: true})
	require.NoError(t, err)
	require.Empty(t, none.Jobs)
}

func TestJobFeedURL(t *testing.T) {
	prev := jobBoardURL
	t.Cleanup(func() { jobBoardURL = prev })
	jobBoardURL = "https://explorer.example/jobs"
	require.Equal(t, "https://explorer.example/job-board/feed.atom?for=aether1x", jobFeedURL("aether1x"))
	jobBoardURL = "http://127.0.0.1:8404/jobs" // not an explorer the agent can share
	if !onMainnet() {
		require.Empty(t, jobFeedURL("aether1x"))
	}
}
