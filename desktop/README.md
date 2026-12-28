# Aether Pay Desktop

An installable desktop wrapper around the existing wallet UI
(`web/aether-pay-desktop.html`) and its backend (`cmd/walletapi`). The
Electron shell here adds no wallet logic of its own -- it just spawns
the real `walletapi` Go binary as a child process and opens the same
HTML file a developer would otherwise run with `go run ./cmd/walletapi`
and open by hand. Keys never leave the machine `walletapi` runs on.

`walletapi` signs with those keys, so it only answers requests carrying
a secret token: the desktop app makes a fresh one per launch and gives
it only to the backend and the wallet window. Run by hand, `walletapi`
prints the page URL to open, token included. Without the token, any web
page open in a browser could ask the local API to spend.

The **Agents** tab gives an agent (any account) a chain-enforced
allowance: a spend limit, an expiry, optionally only certain recipients,
and optionally its transaction fees paid. It lists what each agent may
still spend, and revokes with one click.

The **Mine** tab mines `aether-1` with this computer's CPU for one of
the wallet's accounts: `walletapi` hashes native scrypt, signs each find
and sends it, and the block reward goes to that account (`docs/MINE.md`).
A new account must exist on chain before its first find, so the tab
offers to open it: `walletapi` solves the account opener's small proof
of work and asks it for the one-time 0.001 AETH (`cmd/walletapi/opener.go`,
`docs/MAINNET.md` "Opening a new miner's account").

**Send → Osmosis** moves AETH over IBC to an `osmo1…` address, where any
Osmosis wallet holds and trades it (`cmd/walletapi/ibc.go`): Keplr and
Leap can't sign for Aether accounts (ML-DSA-44), so this direction needs
this wallet or the CLI. It shows only once `aether-1` has a transfer
channel to Osmosis (`mainnetOsmosisChannel`, `--osmosis-channel`), and
follows the packet until Osmosis acknowledges it, or it times out after
30 minutes and the AETH comes back.

## Install

Every `v*` [GitHub release](https://github.com/whoyoujoshin/aether/releases)
carries all of these (`.github/workflows/release.yml`). The **Desktop
installer** workflow in the repo's Actions tab also builds them whenever
the wallet changes, and "Run workflow" builds them on demand: they're in
the run's `aether-pay-windows`, `aether-pay-mac` and `aether-pay-linux`
artifacts (zips; need a GitHub login, kept 90 days).

| Computer | Download |
|---|---|
| Windows | `Aether-Pay-Setup-<version>.exe` |
| Mac with Apple silicon (M1 and later), macOS 13 or later | `Aether-Pay-<version>-mac-arm64.dmg` |
| Intel Mac, macOS 13 or later | `Aether-Pay-<version>-mac-x64.dmg` |
| Debian, Ubuntu and their relatives | `Aether-Pay-<version>-linux-amd64.deb` |
| Any other 64-bit Linux | `Aether-Pay-<version>-linux-x86_64.AppImage` |

### Windows

Run the installer. It installs for your user only (no admin prompt) and
adds a Start menu entry. It isn't code-signed yet, so SmartScreen shows
"Windows protected your PC" the first time: choose **More info**, then
**Run anyway**.

### macOS

Needs **macOS 13 (Ventura) or later**: the app is built on Electron 44,
which doesn't run on older macOS (macOS 11 says the app requires 13 or
later), and its wallet backend on Go 1.26, which needs macOS 12. Apple
menu → **About This Mac** shows your version and chip.

Open the `.dmg` and drag **Aether Pay** into **Applications**. The app is
signed ad hoc, not with an Apple Developer ID, so the first time you open
it macOS says it can't check it and offers only **Done** (or **Move to
Trash**). Choose **Done**, then open **System Settings → Privacy &
Security**, scroll to "Aether Pay was blocked…", choose **Open Anyway**
and confirm with your password. After that it opens normally. (On macOS
14 and older, right-click the app → **Open** → **Open** does the same.)
If macOS instead says the app "is damaged", the download lost its
signature on the way; in Terminal:

```
xattr -dr com.apple.quarantine "/Applications/Aether Pay.app"
```

### Linux

The `.deb`, on Debian, Ubuntu, Mint, Pop!_OS and the like:

```
sudo apt install ./Aether-Pay-<version>-linux-amd64.deb
```

It adds **Aether Pay** to the applications menu (`aether-pay-desktop`
from a terminal) and, on Ubuntu 24.04 and later, the AppArmor profile
Electron apps need there. Remove it with `sudo apt remove aether-pay-desktop`.

The AppImage, anywhere else: `chmod +x Aether-Pay-*.AppImage`, then run
it. It needs FUSE 2 (`libfuse2`; on Ubuntu 24.04 `libfuse2t64`). On
Ubuntu 24.04 and later an AppImage can't use Electron's sandbox, so it
stops at start unless run with `--no-sandbox`; use the `.deb` there.

### On every computer

The app talks to `aether-1`, Aether's mainnet, through its public node
over TLS, so no local node is needed (Settings → Network takes your own
node instead). Balances are real money. It keeps its own keys, encrypted
with the password you choose at first launch, in a folder named after
the app's package:

| | Keyring |
|---|---|
| Windows | `%APPDATA%\aether-pay-desktop\keyring` |
| macOS | `~/Library/Application Support/aether-pay-desktop/keyring` |
| Linux | `~/.config/aether-pay-desktop/keyring` |

So it lists only the accounts you set up in it, never every key the
command-line tools made in `~/.aether`. The first launch offers to create
an account (with a 24-word recovery phrase), recover one from its phrase,
or bring over one key from `~/.aether`; the CLI keeps its copy. To move
to another computer, recover each account from its phrase there. The
account menu also lists the agents you've given an allowance to,
read-only. It listens on `localhost:8090`: quit any `walletapi` you
started by hand first.

### Buy AETH with USDC

AETH trades against USDC in pool 3737 on Osmosis (Injective-issued USDC,
`ibc/794C7D7F…6138` there). The pool trades USDC held on Osmosis, so
**Buy AETH** keeps an Osmosis account beside your Aether accounts. (USDC
held on Aether itself, "USDC (Injective)" under an account's AETH
balance, is a different token: it arrives from Injective over Aether's
`channel-1` once governance has listed it, can be sent to other Aether
addresses from Send, and shows as "Arrived from Injective" in the
history. The pool can't trade it, and Buy and Sell never touch it.)

1. Create it in the app (24 new words, its only backup) or recover one
   from Keplr or Leap words. It's an ordinary Osmosis key at Keplr's
   path, so the same words open the same `osmo1…` account in Keplr.
2. Send USDC (that USDC, the one the pool trades) to its `osmo1…`
   address, with a little OSMO (0.1 is plenty) for Osmosis's fees.
   Without OSMO the fee is taken in USDC where Osmosis accepts USDC for
   fees.
3. Enter an amount. The app shows Osmosis's own estimate and the least
   it will accept (1% under it), then swaps in the pool and sends the
   AETH to the account you're viewing over the IBC channel. It arrives
   in under a minute. The minimum you were shown is what gets signed:
   the window sends it with the trade (`minAeth`; `minUsdc` for a sale),
   and if Osmosis's estimate at trade time is under it nothing is signed
   and your USDC stays. walletapi refuses a buy or sell request that
   names no minimum, so a window older than this walletapi can't trade
   (the two ship in one installer).

**Sell AETH** (the same screen's other tab, or **Swap**) goes the other
way: it sends AETH from the account you're viewing to the Osmosis
account over IBC, waits for it to arrive, then sells it in the pool for
USDC, never for less than the minimum you were shown. The pool can move
while the AETH is on its way; if it then pays less than that minimum,
nothing is sold and the AETH waits. The USDC stays in the Osmosis
account (Withdraw sends it to an exchange or another wallet). Osmosis
takes its swap fee in OSMO or USDC, never AETH, so the Osmosis account
needs a little of either before a first sale. If the sale fails after the
AETH arrived, it waits in the Osmosis account: **Sell waiting AETH** asks
for a new quote, shows its minimum and sells for no less, and **Send
waiting AETH home** brings it back.

If the transfer home doesn't arrive (it times out after 30 minutes and
the AETH comes back to the Osmosis account), **Send waiting AETH home**
tries again. **Withdraw** sends USDC or OSMO from the Osmosis account to
another Osmosis address. The Osmosis key is kept in its own encrypted
keyring (`keyring/osmosis`) under the same password, re-encrypted with
the rest when the password changes. walletapi talks to Osmosis over its
public REST endpoints (`--osmosis-rest`); the pool, USDC denom and
channel are `--osmosis-pool`, `--osmosis-usdc` and
`--osmosis-counterparty-channel`.

**Fee ceiling on Osmosis.** The fee of each Osmosis transaction (swap,
send home, withdraw) is worked out from what the Osmosis node says: its
base fee, the gas it simulates and, when the account has no OSMO, its
spot price for USDC. So that a wrong or dishonest node can't have the
wallet sign away the account's balance as fee, a fee above **2 OSMO**,
or above **1 USDC** when it is paid in USDC, is refused before anything
is signed, as is an answer that isn't a usable number. A normal fee is a
few thousandths of an OSMO. The two ceilings are placeholders for the
project owner to set: `DefaultMaxFeeUosmo` and `DefaultMaxFeeUSDC` in
`osmo/osmo.go` (with `MaxGas`, the most gas one transaction may ask
for). `agentmcp`'s pool trades sign through the same code and get the
same ceilings.

## Updates

The Windows app and the Linux AppImage update themselves. **Settings**
shows the app's version and whether a newer release exists; the app also
checks on launch and every 6 hours, and puts a dot on Settings when one
does. **Update** downloads it (with the previous release's `.blockmap`
on GitHub, only the blocks that changed, not the whole file), and
**Restart to update** installs it and reopens the app. Nothing downloads
or installs until you click, and your keys, in the keyring folder,
aren't touched.

The Mac app and the `.deb` don't: download the new `.dmg` and drag it
over the old app, or `sudo apt install` the new `.deb`. Settings says so.
macOS's updater (Squirrel.Mac) installs only apps signed with an Apple
Developer ID, which these aren't yet.

It reads this repo's releases (`electron-updater`, GitHub provider; a
`1.x` app takes only full releases, the `v1.x` mainnet tags, while the
retired testnet's `-testnet` builds read prereleases), which carry the
installers, the `.blockmap`s and the update-info files (`latest.yml` for
Windows, `latest-linux.yml` for the AppImage; see
`.github/workflows/desktop.yml`). Versions before 0.2.3-testnet don't
include the updater, so moving to it is one last manual install, and so
is the move from a testnet build (`0.2.x-testnet`, which pointed at the
retired testnet) to a `1.x` one. Nothing is code-signed with a
publisher's certificate, so updates aren't signature-checked beyond the
SHA-512 in the update-info file.

## Run in dev mode

From this directory:

```
npm install
npm run build-backend    # cross-compiles walletapi into resources/<os>-<arch>/
npm start
```

`build-backend` builds all four targets (win-x64, mac-arm64, mac-x64,
linux-x64) by default. Pass specific targets to build fewer, e.g.:

```
node scripts/build-backend.js linux-x64
```

## Package an installer

```
npm run dist
```

Runs `build-backend` for all targets, then `electron-builder`, which
packages for whichever platform you're building on (cross-building a
real installer for a *different* OS than the host, e.g. producing a
signed .exe from Linux, is unreliable for anything beyond the NSIS
installer itself -- code signing and some platform-specific
installer steps need to happen on that OS). Output lands in `dist/`.

## Icon

`build/icon.png` (1024x1024 master), `build/icon.ico` (Windows), and
`build/icon.icns` (macOS) are generated from the Aether "Æ" mark.
`package.json`'s `build.win.icon` / `build.mac.icon` /
`build.linux.icon` reference them, and `main.js` sets the same PNG as
the `BrowserWindow`'s icon for dev-mode/Linux (Windows and macOS pick
their icon up from the packaged executable/app bundle instead). To
regenerate from a new source image, see
`desktop/scripts/build-backend.js`'s sibling icon-generation approach
(crop to the mark's bounding box, pad to a square, export at 1024px,
then re-save as `.ico`/`.icns`) -- there's no checked-in script for
this since it only needs to run once per logo change.

## Known gaps / next steps

- Not code-signed with a publisher's certificate (the Mac app is signed
  ad hoc, which Apple silicon needs to run it at all). Windows
  SmartScreen and macOS Gatekeeper warn on first run, and the Mac app
  can't update itself until it has an Apple Developer ID ($99 a year)
  and is notarized -- something to revisit for wider distribution.
- The Mac and Linux builds are built and checked in CI (the Mac apps'
  signatures with `codesign --verify`, the AppImage started under a
  virtual display until its walletapi answers); the Linux app was also
  run through first launch by hand. Nobody has run the Mac app on a Mac
  yet.
- Keys are encrypted on disk (since 2026-11-04): the app runs walletapi
  with `--keyring-backend file`, and the window asks for a password
  (chosen on first launch, asked at each launch after). walletapi keeps
  the password in memory only and answers 423 to anything needing a key
  until it has it. Accounts an earlier version kept in the unencrypted
  `test` keyring are offered for moving in, at the same addresses, and
  then the unencrypted copies are deleted on the user's say-so
  (`cmd/walletapi/keyring.go`). No password reset: the recovery phrases
  restore accounts. Settings → Security changes the password (every key
  re-encrypted under the new one and checked before the old keyring is
  replaced), locks now, and locks after 5 min, 15 min (the default), an
  hour or never unused; a running miner counts as use, and locking stops
  it. "Used" means something was done: a request that acts (send, sign,
  create, start the miner) or typing and clicking in the window, which
  the window reports to `POST /api/keyring/activity`. Reading doesn't
  count: the window's own timers (balances, the Osmosis account, the
  account list) no longer keep an unattended wallet unlocked.
- Settings → Network picks aether-1's public node or one of your own
  (the public testnet was retired on 2026-12-05, so there is no network
  to choose). The choice lives in `settings.json` beside the keyring and
  walletapi restarts on it; walletapi refuses the unencrypted keyring on
  aether-1. The switch itself (the shell writing the setting and
  restarting walletapi) is untested in Electron so far; walletapi's side
  and the window are checked in a browser.
