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
	require.NoError(t, checkPublicFlags(true, true, "", "", ""))
	require.Error(t, checkPublicFlags(false, true, "https://pay.example", "pay.example", "console.example"))
	require.Error(t, checkPublicFlags(false, false, "", "pay.example", "console.example"))
	require.Error(t, checkPublicFlags(false, false, "https://pay.example", "", "console.example"))
	require.Error(t, checkPublicFlags(false, false, "https://pay.example", "same.example", "same.example"))
	require.NoError(t, checkPublicFlags(false, false, "https://pay.example", "pay.example", "console.example"))
}
