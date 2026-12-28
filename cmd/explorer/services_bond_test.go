package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/directory"
	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/paywall"
)

// /api/services states every listing's bond: bonded, "no bond", or
// unknown when the chain wasn't read. Never an absent field.
func TestServicesOf_EveryListingStatesItsBond(t *testing.T) {
	listing := func(name, payee string, bond *jobs.SellerBonds) directory.Listing {
		return directory.Listing{Announcement: directory.Announcement{URL: "https://" + name + ".example", Announcer: payee, Height: 5},
			Manifest: paywall.Manifest{X402Version: 1, Name: name, PayTo: payee, Price: "500"}, Bond: bond}
	}
	bonded := jobs.SellerBonds{Status: jobs.SellerBonded, Bonded: "25 AETH", Uaeth: "25000000", Covered: "25 AETH", CoveredUaeth: "25000000",
		Arbiters: []string{"aether1arb"}, Bonds: 1, LockedThrough: 1_800_000_000, Takes: 1, Taken: "2 AETH", TakenUaeth: "2000000", LastTakeAt: 900, Note: jobs.SellerBondedNote}
	none := jobs.SellerBondsOf(nil, nil)
	got := servicesOf([]directory.Listing{listing("bonded", "aether1a", &bonded), listing("plain", "aether1b", &none), listing("unread", "aether1c", nil)})
	require.Len(t, got, 3)
	require.Equal(t, bonded, got[0].Bond)
	require.Equal(t, jobs.SellerNoBond, got[1].Bond.Status)
	require.Equal(t, jobs.SellerBondUnknown, got[2].Bond.Status)

	bz, _ := json.Marshal(got)
	var raw []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(bz, &raw))
	for _, s := range raw {
		require.Contains(t, s, "bond")
	}
	require.JSONEq(t, `{"status":"bonded","bonded":"25 AETH","uaeth":"25000000","covered":"25 AETH","coveredUaeth":"25000000","arbiters":["aether1arb"],"bonds":1,"lockedThrough":1800000000,"takes":1,"taken":"2 AETH","takenUaeth":"2000000","lastTakeAt":900,"note":`+string(mustMarshal(jobs.SellerBondedNote))+`}`, string(raw[0]["bond"]))
}

func mustMarshal(v any) []byte {
	bz, _ := json.Marshal(v)
	return bz
}
