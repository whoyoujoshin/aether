#!/bin/bash
# An aether-1 node and its miner on Linux, as two systemd services, in one
# command (docs/OPERATOR.md, "Joining aether-1"). Run as root on a fresh
# Ubuntu or Debian server:
#
#   sudo bash install-aether-node.sh --version v1.0.10 --name my-validator
#   sudo bash install-aether-node.sh --version v1.0.10 --name my-validator --threads 2
#   sudo bash install-aether-node.sh --binaries ./dist --name my-validator   # your own build
#   sudo bash install-aether-node.sh --no-miner --version v1.0.10 --name sentry-1
#   bash install-aether-node.sh --dry-run --binaries ./dist --name test      # writes nothing outside ./aether-dry-run
#
# What it does, each step checked:
#   1. downloads the release archive and SHA256SUMS from GitHub and checks
#      both (or takes --binaries, a folder with aetherd, powminer, wallet
#      and validatorkeygen you built with scripts/rc/build-aetherd.sh);
#   2. installs them as /opt/aether/bin/<name>-<version>, so an upgrade
#      never overwrites the running file;
#   3. makes a system user `aether` (no shell, home /var/lib/aether);
#   4. `aetherd init --chain-id aether-1`, which writes the mainnet genesis
#      (sha256 checked), the public seeds, 5 s blocks and the minimum gas
#      price; RPC and gRPC stay on localhost;
#   5. with the miner: makes the miner key in an encrypted file keyring
#      (you type its password and write down its recovery words), seals
#      the password as a systemd credential so the miner starts unattended,
#      and opens the miner's account through the account opener;
#   6. writes aether-node.service and aether-miner.service and starts the
#      node (the miner starts once the node has caught up: the script tells
#      you the command).
#
# It never touches a consensus key it didn't make: if the node home exists
# it stops. Registering the consensus key to the miner (the step that
# gives the miner a seat) comes after the first reward; the script prints
# the command.
set -euo pipefail

VERSION=""; BINARIES=""; NAME=$(hostname -s 2>/dev/null || echo aether-node)
THREADS=2; MINER=yes; DRY=no; REPO=whoyoujoshin/aether
GENESIS_SHA=d61e98355f456efbf97b10c08915e09bcc51731237331e0df1dbd8907dda760c
OPENER=https://open.aethchain.org/request
while [ $# -gt 0 ]; do
  case "$1" in
    --version) VERSION=$2; shift 2 ;;
    --binaries) BINARIES=$2; shift 2 ;;
    --name) NAME=$2; shift 2 ;;
    --threads) THREADS=$2; shift 2 ;;
    --no-miner) MINER=no; shift ;;
    --opener) OPENER=$2; shift 2 ;;
    --dry-run) DRY=yes; shift ;;
    -h|--help) sed -n '2,32p' "$0"; exit 0 ;;
    *) echo "unknown option $1 (see --help)" >&2; exit 2 ;;
  esac
done
say() { printf '\n== %s\n' "$*"; }
die() { printf 'stopped: %s\n' "$*" >&2; exit 1; }
[ -n "$VERSION" ] || [ -n "$BINARIES" ] || die "give --version vX.Y.Z (a release) or --binaries <folder>"
[[ "$THREADS" =~ ^[0-9]+$ ]] || die "--threads takes a number"

if [ "$DRY" = yes ]; then
  ROOT=$PWD/aether-dry-run; rm -rf "$ROOT"; mkdir -p "$ROOT"
  BIN=$ROOT/opt/aether/bin; HOMEDIR=$ROOT/var/lib/aether; UNITS=$ROOT/etc/systemd/system
  as_aether() { HOME=$HOMEDIR "$@"; }
else
  [ "$(id -u)" = 0 ] || die "run as root (sudo), or --dry-run to try it"
  command -v systemctl >/dev/null || die "this needs systemd"
  BIN=/opt/aether/bin; HOMEDIR=/var/lib/aether; UNITS=/etc/systemd/system
  as_aether() { sudo -u aether -H "$@"; }
fi
NODE=$HOMEDIR/.aether
[ -e "$NODE/config/priv_validator_key.json" ] && die "$NODE already holds a node: this script makes new ones only"
mkdir -p "$BIN" "$UNITS"

say "1. binaries"
WORK=$(mktemp -d); trap 'rm -rf "$WORK"' EXIT
if [ -n "$BINARIES" ]; then
  SRC=$(cd "$BINARIES" && pwd); TAG=${VERSION:-local}
else
  TAG=$VERSION; base=https://github.com/$REPO/releases/download/$VERSION
  curl -fsSL -o "$WORK/aether-linux-amd64.tar.gz" "$base/aether-linux-amd64.tar.gz" || die "couldn't download $VERSION's linux archive"
  curl -fsSL -o "$WORK/SHA256SUMS" "$base/SHA256SUMS" || die "couldn't download $VERSION's SHA256SUMS"
  (cd "$WORK" && sha256sum -c SHA256SUMS --ignore-missing) || die "the archive doesn't match the release's SHA256SUMS"
  mkdir -p "$WORK/x" && tar -xzf "$WORK/aether-linux-amd64.tar.gz" -C "$WORK/x"
  (cd "$WORK/x" && sha256sum -c SHA256SUMS --ignore-missing) || die "a program doesn't match the archive's SHA256SUMS"
  SRC=$WORK/x
fi
for p in aetherd powminer wallet validatorkeygen; do
  [ -x "$SRC/$p" ] || die "$SRC has no $p"
  install -m 0755 "$SRC/$p" "$BIN/$p-$TAG"
  printf '   %s-%s  %s\n' "$p" "$TAG" "$(sha256sum "$BIN/$p-$TAG" | cut -c1-16)…"
done
AETHERD=$BIN/aetherd-$TAG; POWMINER=$BIN/powminer-$TAG; WALLET=$BIN/wallet-$TAG

say "2. the aether user"
if [ "$DRY" = yes ]; then mkdir -p "$HOMEDIR"; echo "   (dry run: no user made)"
elif id aether >/dev/null 2>&1; then echo "   exists"
else useradd --system --create-home --home-dir "$HOMEDIR" --shell /usr/sbin/nologin aether; echo "   made"
fi

say "3. the node: aetherd init $NAME --chain-id aether-1"
as_aether "$AETHERD" init "$NAME" --chain-id aether-1 --home "$NODE" >"$WORK/init.log" 2>&1 || { cat "$WORK/init.log"; die "aetherd init failed (it needs v1.0.10 or later to write the mainnet genesis)"; }
got=$(sha256sum "$NODE/config/genesis.json" | cut -d' ' -f1)
[ "$got" = "$GENESIS_SHA" ] || die "genesis sha256 $got, expected $GENESIS_SHA"
echo "   genesis $got (matches)"
# Room for a busy mempool (docs/OPERATOR.md section 4).
sed -i -e '/^\[mempool\]/,/^\[/ s/^size = .*/size = 20000/' "$NODE/config/config.toml"
sed -i -e '/^\[mempool\]/,/^\[/ s/^max-txs = .*/max-txs = 20000/' "$NODE/config/app.toml"
grep -q '^seeds = ".*aethchain.org' "$NODE/config/config.toml" || die "config.toml has no aether-1 seeds: is aetherd older than v1.0.10?"
grep -q '^minimum-gas-prices = "0.0001uaeth"' "$NODE/config/app.toml" || die "app.toml's minimum gas price isn't 0.0001uaeth"
echo "   seeds, 5 s blocks, 0.0001uaeth minimum, mempool 20000: set"
MEM_MB=$(awk '/MemTotal/{print int($2/1024)}' /proc/meminfo)
GOMEMLIMIT=$((MEM_MB * 6 / 10))MiB

if [ "$MINER" = yes ]; then
  say "4. the miner key (encrypted file keyring in $NODE)"
  if [ "$DRY" = yes ]; then
    printf 'dry-run-passphrase\n' >"$WORK/pass"
    as_aether "$WALLET" create miner --keyring-backend test --keyring-dir "$NODE" >"$WORK/key.log"
    KEYRING=test
  else
    echo "   Choose the miner keyring's password (8 characters or more). You'll type it twice."
    read -rsp '   password: ' P1; echo; read -rsp '   again:    ' P2; echo
    [ "$P1" = "$P2" ] || die "the passwords differ"
    [ ${#P1} -ge 8 ] || die "the password is shorter than 8 characters"
    umask 077; printf '%s' "$P1" >"$WORK/pass"; unset P1 P2
    mkdir -p /etc/credstore.encrypted
    systemd-creds encrypt --name=keyring "$WORK/pass" /etc/credstore.encrypted/aether-miner-keyring
    chown aether "$WORK/pass" "$WORK"
    as_aether env AETHER_KEYRING_PASSPHRASE_FILE="$WORK/pass" "$WALLET" create miner --keyring-backend file --keyring-dir "$NODE" >"$WORK/key.log"
    shred -u "$WORK/pass"
    KEYRING=file
  fi
  ADDR=$(awk '/^Address/{print $2}' "$WORK/key.log")
  [ -n "$ADDR" ] || { cat "$WORK/key.log"; die "making the miner key failed"; }
  echo "   miner address: $ADDR"
  echo
  echo "   WRITE DOWN these recovery words, offline, now. They restore the miner"
  echo "   account and are shown only once; nobody can recover them for you:"
  echo
  tail -1 "$WORK/key.log" | sed 's/^/      /'
  echo
  [ "$DRY" = yes ] || read -rp '   Press Enter once they are written down. ' _

  say "5. open the miner's account (0.001 AETH, once)"
  if [ "$DRY" = yes ]; then echo "   (dry run: $WALLET open-account $ADDR --opener $OPENER)"
  else "$WALLET" open-account "$ADDR" --opener "$OPENER" || echo "   the opener didn't answer: run '$WALLET open-account $ADDR' later"
  fi
fi

say "6. services"
cat >"$UNITS/aether-node.service" <<EOF
[Unit]
Description=Aether node (aether-1)
After=network-online.target
Wants=network-online.target

[Service]
User=aether
Environment=GOMEMLIMIT=$GOMEMLIMIT
ExecStart=$AETHERD start --home $NODE
Restart=always
RestartSec=10
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
EOF
echo "   $UNITS/aether-node.service (GOMEMLIMIT $GOMEMLIMIT)"
if [ "$MINER" = yes ]; then
  CRED=""
  [ "$KEYRING" = file ] && CRED=$'LoadCredentialEncrypted=keyring:/etc/credstore.encrypted/aether-miner-keyring\nEnvironment=AETHER_KEYRING_PASSPHRASE_FILE=%d/keyring'
  cat >"$UNITS/aether-miner.service" <<EOF
[Unit]
Description=Aether miner for $ADDR
After=aether-node.service
Requires=aether-node.service

[Service]
User=aether
$CRED
ExecStart=$POWMINER --miner $ADDR --from miner --keyring-backend $KEYRING --chain-id aether-1 --rpc http://127.0.0.1:26657 --grpc localhost:9090 --auto-submit --loop --threads $THREADS --fees 0uaeth
Nice=19
Restart=always
RestartSec=30

[Install]
WantedBy=multi-user.target
EOF
  echo "   $UNITS/aether-miner.service ($THREADS threads, Nice=19)"
fi
if [ "$DRY" = yes ]; then
  say "dry run done: everything is under $ROOT"
  exit 0
fi
systemctl daemon-reload
systemctl enable --now aether-node
[ "$MINER" = yes ] && systemctl enable aether-miner >/dev/null

say "next"
cat <<EOF
The node is syncing from block 1. Watch it with
   journalctl -u aether-node -f
   curl -s localhost:26657/status | grep catching_up
When catching_up is false:
EOF
[ "$MINER" = yes ] && cat <<EOF
   systemctl start aether-miner                 # mine for $ADDR
   journalctl -u aether-miner -f                # each accepted find pays 85% of a block reward
After the first reward (about 4 AETH), register this node's consensus key to
the miner so its work earns this node a seat (docs/OPERATOR.md section 6):
   systemctl stop aether-miner
   sudo -u aether -H $BIN/validatorkeygen-$TAG --miner $ADDR --home $NODE --chain-id aether-1 --fees 200uaeth --keyring-backend file
   # run the 'aetherd tx pow register-validator-pubkey ...' command it prints as the aether user, adding --gas 400000
   systemctl start aether-miner
Then check: $AETHERD q pow seat-work $ADDR --home $NODE
EOF
echo "Back up $NODE/config/priv_validator_key.json encrypted and offline. It must only ever run in one place."
