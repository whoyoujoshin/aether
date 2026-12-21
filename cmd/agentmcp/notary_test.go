package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/notary"
	"github.com/whoyoujoshin/aether/wallet"
)

// verify_notarization takes a notary's receipt as an object or a string,
// checks it against the chain, and is valid only from a trusted notary.
func TestVerifyNotarization(t *testing.T) {
	prev := chainID
	f := setupAgent(t)
	chainID = "aether-1"
	t.Cleanup(func() { chainID = prev })
	const notaryAddr = "aether1notarytest"
	hashes := make([]notary.Hash, 5)
	leaves := make([]notary.Hash, 5)
	for i := range hashes {
		hashes[i] = sha256.Sum256([]byte(fmt.Sprint("doc", i)))
		leaves[i] = notary.Leaf(hashes[i], "")
	}
	root, _ := notary.Root(leaves)
	f.mu.Lock()
	f.blocks["ANCHOR"] = &wallet.TransactionDetail{Hash: "ANCHOR", Height: 500, Memo: notary.Memo(root, 5), Timestamp: "2026-12-20T15:00:00Z",
		Transfers: []wallet.Transfer{{From: notaryAddr, To: notaryAddr, Amount: "1uaeth"}}}
	f.mu.Unlock()
	r, err := notary.NewReceipt(hashes[2], "", leaves, 2)
	require.NoError(t, err)
	r.ChainID, r.TxHash, r.Height, r.Notary = "aether-1", "ANCHOR", 500, notaryAddr

	ctx := context.Background()
	trustedNotaries = nil
	_, out, err := toolVerifyNotarization(ctx, nil, verifyNotarizationInput{Receipt: &r})
	require.NoError(t, err)
	require.True(t, out.Proof && out.Anchored)
	require.False(t, out.Valid, "an account nobody said to trust")

	trustedNotaries = []string{notaryAddr}
	t.Cleanup(func() { trustedNotaries = nil })
	b, _ := json.Marshal(r)
	_, out, err = toolVerifyNotarization(ctx, nil, verifyNotarizationInput{ReceiptJSON: string(b), Hash: fmt.Sprintf("%x", hashes[2])})
	require.NoError(t, err)
	require.True(t, out.Valid, out.Problems)
	require.Equal(t, int64(500), out.Height)

	_, out, err = toolVerifyNotarization(ctx, nil, verifyNotarizationInput{Receipt: &r, Hash: fmt.Sprintf("%x", hashes[3])})
	require.NoError(t, err)
	require.False(t, out.Valid, "the receipt is for another hash")

	forged := r
	forged.Hash = fmt.Sprintf("%x", hashes[3])
	_, out, err = toolVerifyNotarization(ctx, nil, verifyNotarizationInput{Receipt: &forged})
	require.NoError(t, err)
	require.False(t, out.Valid || out.Proof)

	elsewhere := r
	elsewhere.TxHash = "MISSING"
	_, out, err = toolVerifyNotarization(ctx, nil, verifyNotarizationInput{Receipt: &elsewhere})
	require.NoError(t, err)
	require.False(t, out.Valid || out.Anchored)

	_, _, err = toolVerifyNotarization(ctx, nil, verifyNotarizationInput{ReceiptJSON: "nope"})
	require.Error(t, err)
}

// On the hosted server and its A2A endpoint, verify_notarization trusts
// the notary accounts in notary.Known with no flag, and never opens a
// keyring.
func TestVerifyNotarization_Public(t *testing.T) {
	prev := chainID
	f := setupAgent(t)
	chainID = "aether-1"
	trustedNotaries = nil
	t.Cleanup(func() { chainID = prev })
	require.NotEmpty(t, notary.Known["aether-1"])
	notaryAddr := notary.Known["aether-1"][0]

	h := sha256.Sum256([]byte("hosted"))
	leaves := []notary.Hash{notary.Leaf(h, "8453:1237117")}
	root, _ := notary.Root(leaves)
	f.mu.Lock()
	f.blocks["HOSTED"] = &wallet.TransactionDetail{Hash: "HOSTED", Height: 261274, Memo: notary.Memo(root, 1), Timestamp: "2026-12-21T01:09:09Z",
		Transfers: []wallet.Transfer{{From: notaryAddr, To: notaryAddr, Amount: "1uaeth"}}}
	f.mu.Unlock()
	r, err := notary.NewReceipt(h, "8453:1237117", leaves, 0)
	require.NoError(t, err)
	r.ChainID, r.TxHash, r.Height, r.Notary = "aether-1", "HOSTED", 261274, notaryAddr

	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := newPublicServer().Connect(ctx, serverT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { ss.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "notary-test"}, nil).Connect(ctx, clientT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { session.Close() })
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "verify_notarization", Arguments: map[string]any{"receipt": r}})
	require.NoError(t, err)
	require.False(t, res.IsError)
	var out verifyNotarizationOutput
	bz, _ := json.Marshal(res.StructuredContent)
	require.NoError(t, json.Unmarshal(bz, &out))
	require.True(t, out.Valid && out.TrustedNotary, out.Problems)

	in, _ := json.Marshal(map[string]any{"receipt": r, "hash": fmt.Sprintf("%x", h)})
	got, err := a2aSkills["verify_notarization"](ctx, in)
	require.NoError(t, err)
	require.True(t, got.(verifyNotarizationOutput).Valid)

	_, statErr := os.Stat(keyringDir)
	require.True(t, os.IsNotExist(statErr), "verify_notarization opened a keyring at %s", keyringDir)
}
