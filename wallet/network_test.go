package wallet

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type vecUSDC struct {
	Channel   string `json:"channel,omitempty"`
	Path      string `json:"path,omitempty"`
	BaseDenom string `json:"baseDenom,omitempty"`
	Issuer    string `json:"issuer,omitempty"`
}

func (v vecUSDC) setting() USDCSetting {
	return USDCSetting{Channel: v.Channel, Path: v.Path, BaseDenom: v.BaseDenom, Issuer: v.Issuer}
}

// clients/testdata/networks.json: the public networks every client names.
func TestNetworks_SharedVectors(t *testing.T) {
	bz, err := os.ReadFile("../clients/testdata/networks.json")
	require.NoError(t, err)
	var file struct {
		Networks []struct {
			Name, ChainID, RPC, GRPC, Faucet, Opener, JobBoard string
			USDC                                               vecUSDC
			Real                                               bool
		}
		UsdcWith []struct {
			Name, Network string
			Given, USDC   vecUSDC
		}
		UsdcAssets []struct {
			Network string
			Asset
		}
		Retired []string
	}
	require.NoError(t, json.Unmarshal(bz, &file))

	require.Len(t, file.Networks, len(Networks()))
	for i, n := range Networks() {
		v := file.Networks[i]
		require.Equal(t, v.Name, n.Name)
		require.Equal(t, v.ChainID, n.ChainID, n.Name)
		require.Equal(t, v.RPC, n.RPC, n.Name)
		require.Equal(t, v.GRPC, n.GRPC, n.Name)
		require.Equal(t, v.Faucet, n.Faucet, n.Name)
		require.Equal(t, v.Opener, n.Opener, n.Name)
		require.Equal(t, v.JobBoard, n.JobBoard, n.Name)
		require.Equal(t, v.USDC.setting(), n.USDC, n.Name)
		require.Equal(t, v.Real, n.Real, n.Name)

		byName, err := NetworkByName(n.Name)
		require.NoError(t, err)
		require.Equal(t, n, byName)
		byChain, ok := NetworkForChain(n.ChainID)
		require.True(t, ok)
		require.Equal(t, n, byChain)
	}
	for _, c := range file.UsdcWith {
		n, err := NetworkByName(c.Network)
		require.NoError(t, err)
		got := n.USDCWith(c.Given.setting())
		require.Equal(t, c.USDC.setting(), got, c.Name)
		_, _, err = got.Asset()
		require.NoError(t, err, c.Name)
	}

	require.NotEmpty(t, file.UsdcAssets)
	for _, c := range file.UsdcAssets {
		n, err := NetworkByName(c.Network)
		require.NoError(t, err)
		got, ok, err := n.USDCWith(USDCSetting{}).Asset()
		require.NoError(t, err)
		require.True(t, ok, c.Network)
		require.Equal(t, c.Asset, got, c.Network)
	}

	_, err = NetworkByName("devnet")
	require.Error(t, err)
	require.NotEmpty(t, file.Retired)
	for _, retired := range file.Retired {
		_, err = NetworkByName(retired)
		require.ErrorContains(t, err, "retired", retired)
	}
	_, ok := NetworkForChain("aether-testnet-1")
	require.False(t, ok, "the retired testnet gets no public defaults")
	require.Equal(t, MainnetNetwork, DefaultNetwork)
	_, ok = NetworkForChain("aether-rc-1")
	require.False(t, ok, "a rehearsal gets no public defaults")
}

// The mainnet USDC tools accept is the one x/inflowcap would list:
// wallet.MainnetUSDC for the same channel.
func TestNetworks_MainnetUSDCMatchesTheListedOne(t *testing.T) {
	got, ok, err := MainnetNetwork.USDCWith(USDCSetting{Path: "transfer/channel-7"}).Asset()
	require.NoError(t, err)
	require.True(t, ok)
	want, _, err := MainnetUSDC("channel-7").Asset()
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, "Injective over transfer/channel-7", got.Origin)
}

// aether-1's USDC: Circle's USDC on Injective over Aether's channel-1,
// the entry governance proposal 3 lists in x/inflowcap. Its denom on
// Aether is ibc/ plus the sha256 of its trace, worked out here without
// ibc-go so a wrong constant, channel or base denom can't hide.
func TestNetworks_MainnetUSDCDenom(t *testing.T) {
	const trace = "transfer/channel-1/erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a"
	sum := sha256.Sum256([]byte(trace))
	want := "ibc/" + strings.ToUpper(hex.EncodeToString(sum[:]))
	require.Equal(t, "ibc/ED4C195406CEFBAC6CF3AA64BBF84292910D27B51C78D81374101F9424BC1EC1", want)
	require.Equal(t, want, MainnetUSDCDenom)

	require.Equal(t, "channel-1", MainnetUSDCChannel, "channel-0 is Osmosis's")
	require.Equal(t, MainnetUSDC(MainnetUSDCChannel), MainnetNetwork.USDC)
	usdc, ok, err := MainnetNetwork.USDCWith(USDCSetting{}).Asset()
	require.NoError(t, err)
	require.True(t, ok, "aether-1 has USDC with nothing given")
	require.Equal(t, Asset{Symbol: "USDC", Denom: want, BaseUnit: "uusdc", Decimals: 6, Origin: "Injective over transfer/channel-1"}, usdc)

	// A tool on the default network names it by symbol and by denom.
	assets, err := NewAssetsFor(DefaultNetwork.USDCWith(USDCSetting{}))
	require.NoError(t, err)
	bySymbol, ok := assets.BySymbol("usdc")
	require.True(t, ok)
	require.Equal(t, usdc, bySymbol)
	_, ok = assets.ByDenom(want)
	require.True(t, ok)
	// Osmosis's USDC.inj sent on over channel-0 is a different token and
	// stays unrecognized.
	viaOsmosis, err := USDCAt("transfer/channel-0/transfer/channel-122", InjectiveMainnetUSDCBaseDenom)
	require.NoError(t, err)
	_, ok = assets.ByDenom(viaOsmosis.Denom)
	require.False(t, ok)
}

// Tools that take --chain-id but no --network: the chain's own USDC on a
// public network, nothing filled in on a devnet or rehearsal.
func TestUSDCForChain(t *testing.T) {
	require.Equal(t, MainnetNetwork.USDC, USDCForChain("aether-1", USDCSetting{}))
	require.Equal(t, MainnetUSDC("channel-7"), USDCForChain("aether-1", USDCSetting{Path: "transfer/channel-7"}), "a path given wins")
	require.Equal(t, USDCSetting{Channel: "channel-3"}, USDCForChain("aether-1", USDCSetting{Channel: "channel-3"}))
	// What the paywall does with --price "0.01 USDC" --chain-id aether-1
	// and no --usdc-* flag: the price is in aether-1's USDC.
	assets, err := NewAssetsFor(USDCForChain("aether-1", USDCSetting{}))
	require.NoError(t, err)
	asset, amount, err := assets.Parse("0.01 USDC")
	require.NoError(t, err)
	require.Equal(t, MainnetUSDCDenom, asset.Denom)
	require.Equal(t, int64(10_000), amount.Int64())
	// On a devnet the same price is refused: it knows only AETH.
	assets, err = NewAssetsFor(USDCForChain("aether-rc-dev", USDCSetting{}))
	require.NoError(t, err)
	_, _, err = assets.Parse("0.01 USDC")
	require.Error(t, err)
	for _, chain := range []string{"aether-rc-dev", "aether-testnet-1", ""} {
		require.Equal(t, USDCSetting{}, USDCForChain(chain, USDCSetting{}), chain)
		require.Equal(t, USDCSetting{Path: "transfer/channel-2"}, USDCForChain(chain, USDCSetting{Path: "transfer/channel-2"}), chain)
	}
}
