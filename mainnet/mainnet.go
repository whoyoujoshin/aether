// Package mainnet carries what a new aether-1 node needs that isn't in the
// binary's code: the published genesis, byte for byte, and the public
// peers to find the network through. `aetherd init --chain-id aether-1`
// writes both (cmd/aetherd/init.go).
package mainnet

import _ "embed"

// ChainID is aether-1's chain ID.
const ChainID = "aether-1"

// GenesisSHA256 is the sha256 of the published genesis (docs/SOLO-LAUNCH.md,
// docs/OPERATOR.md). A test holds Genesis to it, so the file can't change
// by accident.
const GenesisSHA256 = "d61e98355f456efbf97b10c08915e09bcc51731237331e0df1dbd8907dda760c"

// Genesis is mainnet/genesis.json, exactly as published.
//
//go:embed genesis.json
var Genesis []byte

// Seeds are the public nodes a new node first dials, in CometBFT's
// id@host:port form: seed1 is Tokyo's main node, seed2 is sync4 (Gitty,
// 2026-12-10; DNS-only records under aethchain.org, so a server can move
// without changing anyone's config, as long as its node ID stays). The
// validators are never listed.
var Seeds = []string{
	"efdb976786d53f350f639e963faa9fc18d4086c8@seed1.aethchain.org:26656",
	"5c9d635182242bee185bfb582892c29a68770d49@seed2.aethchain.org:26656",
}

// MinGasPrices is the chain's minimum gas price (decided 2026-11-03).
const MinGasPrices = "0.0001uaeth"

// TimeoutCommit is the commit timeout every aether-1 node runs with.
const TimeoutCommit = "5s"
