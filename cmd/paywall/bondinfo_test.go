package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/whoyoujoshin/aether/jobs"
)

func TestBondInfoCache_KeepsTheLastReadingThenGoesQuiet(t *testing.T) {
	now := time.Unix(1_798_459_200, 0)
	reading := jobs.SellerBonds{Status: jobs.SellerBonded, Uaeth: "25000000", CoveredUaeth: "25000000", Arbiters: []string{"aether1arb"}, LockedThrough: 1_800_000_000, Takes: 1, TakenUaeth: "2000000"}
	var readErr error
	c := &bondInfoCache{now: func() time.Time { return now },
		read: func(context.Context) (jobs.SellerBonds, error) { return reading, readErr }}

	require.Nil(t, c.get(), "nothing is stated before the first reading")
	require.NoError(t, c.refresh(context.Background()))
	got := c.get()
	require.Equal(t, "25000000", got.Held)
	require.Equal(t, []string{"aether1arb"}, got.Arbiters)
	require.Equal(t, 1, got.Takes)
	require.Equal(t, now.Unix(), got.AsOf)

	// The bond is gone: the next reading says so.
	now = now.Add(bondInfoEvery)
	reading = jobs.SellerBondsOf(nil, nil)
	require.NoError(t, c.refresh(context.Background()))
	require.Equal(t, jobs.SellerNoBond, c.get().Status)
	require.Equal(t, "0", c.get().Held)

	// The node stops answering: the last reading stays, with its own
	// asOf, until it is too old to repeat.
	readErr = errors.New("node down")
	asOf := now.Unix()
	now = now.Add(bondInfoEvery)
	require.Error(t, c.refresh(context.Background()))
	require.Equal(t, asOf, c.get().AsOf)
	now = now.Add(bondInfoStale)
	require.Nil(t, c.get())
}
