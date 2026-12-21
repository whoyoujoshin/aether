package main

import (
	"os"
	"testing"

	"github.com/whoyoujoshin/aether/app"
)

func TestMain(m *testing.M) {
	app.SetAddressPrefixes()
	os.Exit(m.Run())
}
