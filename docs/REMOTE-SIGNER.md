# A remote signer for an Aether validator (tmkms)

A remote signer keeps the validator's consensus key off the node: the
node asks the signer for every vote and proposal over a socket, and the
signer refuses to sign anything that would double-sign. Aether's
consensus keys are ordinary ed25519 and its consensus is CometBFT v0.38,
so tmkms works unchanged.

## Checked on a devnet (2026-12-12)

tmkms 0.15.0 (`cargo install tmkms --features softsign --locked`,
`protocol_version = "v0.38"`) on a one-validator `aether-rc-kms` devnet:

| check | result |
|---|---|
| the node holds no copy of the validator key | its `priv_validator_key.json` was moved into tmkms before the first start |
| blocks with tmkms signing | tip 10 in 22 s; block 10's commit signed (`block_id_flag` 2) by the genesis validator's key |
| the key the node reports | the genesis validator's (`+5RjUQl…`), from tmkms |
| tmkms's double-sign state | advances with each signature (`height`, `round`, `step`, `block_id`) |
| tmkms stopped | blocks stop (tip 10, still 10 ten seconds later) |
| tmkms started again | blocks resume (tip 17 fifteen seconds later) |

Not tried: tmkms on another machine over a private network (the same
protocol, over TCP), YubiHSM or Ledger providers, horcrux (threshold
signing).

## Setting it up

On the signer machine (a small server, or the same one for a start):

```bash
cargo install tmkms --features softsign --locked     # Rust 1.81 or later
tmkms init /etc/tmkms                                  # a config skeleton
tmkms softsign import <node home>/config/priv_validator_key.json /etc/tmkms/secrets/consensus.key
tmkms softsign keygen -t secret /etc/tmkms/secrets/identity.key   # the signer's own connection key
```

Then move the original `priv_validator_key.json` off the node to an
encrypted offline backup. The node must not keep it.

`/etc/tmkms/tmkms.toml`:

```toml
[[chain]]
id = "aether-1"
key_format = { type = "bech32", account_key_prefix = "aetherpub", consensus_key_prefix = "aethervalconspub" }
state_file = "/etc/tmkms/state/aether-1-consensus.json"

[[validator]]
chain_id = "aether-1"
addr = "tcp://<node's private address>:26659"
secret_key = "/etc/tmkms/secrets/identity.key"
protocol_version = "v0.38"
reconnect = true

[[providers.softsign]]
chain_ids = ["aether-1"]
key_type = "consensus"
path = "/etc/tmkms/secrets/consensus.key"
```

On the node, `config/config.toml`:

```toml
priv_validator_laddr = "tcp://<node's private address>:26659"
```

Firewall that port to the signer only.

## Things to know

- **Start the signer first.** The node waits only a few seconds for the
  signer when it starts, then exits ("can't get pubkey: endpoint
  connection timed out"). tmkms retries every second until the node
  listens, so start tmkms, then the node; a systemd unit with
  `Restart=always` on the node also gets there.
- **The node makes a decoy key.** `aetherd start` writes a new
  `priv_validator_key.json` whenever the file is missing (the SDK loads or
  generates one before CometBFT sees `priv_validator_laddr`). On the
  devnet it was a different key (`uCaS8X…`), never used: with
  `priv_validator_laddr` set, every signature comes from tmkms. Leave it,
  but **never put the real key back on the node while tmkms runs**: that
  is two signers for one key, which double-signs, bans the validator and
  burns its escrow.
- **The state file is the protection.** tmkms refuses to sign a height,
  round and step at or below the last one it signed. Moving tmkms to a
  new machine means moving its state file with it.
- **When the signer is down, the validator misses every block.** With
  one validator over a third of the power that stops the chain, as an
  offline node does.
- **Moving an existing validator onto tmkms:** stop the node, import the
  key, move the key file off, set `priv_validator_laddr`, start tmkms,
  then the node. The validator misses the blocks while it's down, as for
  any restart (docs/OPERATOR.md section 8).

## Reproduce

`bash scripts/rc/tmkms-devnet.sh` (a one-validator `aether-rc-kms` chain
from `cmd/rcgenesis`, tmkms with softsign, the checks above): about a
minute once tmkms is built (about 6 minutes on 2 cores).
