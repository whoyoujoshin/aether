package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/helicase"
)

// The worker plans relay messages with the address the node's relay
// transactions carry.
func TestAudit3_HelicaseSignerIsTheRelayAddress(t *testing.T) {
	require.Equal(t, app.HelicaseAddress.String(), helicase.Signer())
}
