package main

import (
	"bytes"
	"sync/atomic"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/miner"
)

func testHeader(difficulty uint64) header {
	return header{
		Height: 25_131, Timestamp: 1_765_036_800,
		PrevHash:     bytes.Repeat([]byte{0xab}, 32),
		MerkleRoot:   []byte("merkleplaceholder000000000000000000000000000000"[:32]),
		Nonce:        7,
		Difficulty:   difficulty,
		MinerAddress: sdk.AccAddress(bytes.Repeat([]byte{0x11}, 32)),
	}
}

// The shared search hashes exactly the bytes powminer submits.
func TestSharedSearchHashesPowminersHeader(t *testing.T) {
	h := testHeader(1_000)
	mh := miner.Header{Height: h.Height, Timestamp: h.Timestamp, PrevHash: h.PrevHash, MerkleRoot: h.MerkleRoot,
		Nonce: h.Nonce, Difficulty: h.Difficulty, Miner: h.MinerAddress.Bytes()}
	require.Equal(t, headerToBytes(h), mh.Bytes())
	require.Equal(t, miner.MerkleRoot, h.MerkleRoot)
}

// Every thread count finds a nonce the chain's check accepts, and counts
// each hash.
func TestSearchBatchFindsAValidNonce(t *testing.T) {
	for _, threads := range []int{1, 2, 4} {
		h := testHeader(64)
		var hashes atomic.Uint64
		n, ok := searchBatch(h, 0, 10_000, threads, &hashes)
		require.True(t, ok, "threads %d", threads)
		h.Nonce = n
		require.True(t, verify(h), "threads %d: nonce %d", threads, n)
		require.Positive(t, hashes.Load())
	}
}

// A batch tries tries×threads distinct nonces from base and reports none
// when none meets an impossible difficulty.
func TestSearchBatchCoversItsNonces(t *testing.T) {
	var hashes atomic.Uint64
	_, ok := searchBatch(testHeader(^uint64(0)), 100, 25, 4, &hashes)
	require.False(t, ok)
	require.Equal(t, uint64(100), hashes.Load())
}
