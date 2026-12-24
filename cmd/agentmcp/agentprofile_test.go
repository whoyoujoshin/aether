package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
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
