package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/app"
)

func TestMain(m *testing.M) {
	app.SetAddressPrefixes()
	os.Exit(m.Run())
}

func TestCheckPublicFlags(t *testing.T) {
	require.NoError(t, checkPublicFlags(true, true, "", "", "", "127.0.0.1:8408"))
	require.Error(t, checkPublicFlags(false, true, "https://pay.example", "pay.example", "console.example", "0.0.0.0:8408"))
	require.NoError(t, checkPublicFlags(false, true, "http://pay.e2e.local", "pay.e2e.local", "console.e2e.local", "127.0.0.1:8408"))
	require.Error(t, checkPublicFlags(false, false, "", "pay.example", "console.example", "127.0.0.1:8408"))
	require.Error(t, checkPublicFlags(false, false, "https://pay.example", "", "console.example", "127.0.0.1:8408"))
	require.Error(t, checkPublicFlags(false, false, "https://pay.example", "same.example", "same.example", "127.0.0.1:8408"))
	require.NoError(t, checkPublicFlags(false, false, "https://pay.example", "pay.example", "console.example", "127.0.0.1:8408"))
}
