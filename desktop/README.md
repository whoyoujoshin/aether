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

## Install on Windows

Download `Aether-Pay-Setup-<version>.exe` from either:

- a [GitHub release](https://github.com/whoyoujoshin/aether/releases): every
  `v*` tag attaches the installer (`.github/workflows/release.yml`), or
- the **Desktop installer** workflow in the repo's Actions tab: it runs
  whenever the wallet changes, and "Run workflow" builds one on demand.
  The installer is inside the run's `aether-pay-windows` artifact (a zip;
  needs a GitHub login, kept 90 days).

Run it. It installs for your user only (no admin prompt) and adds a
Start menu entry. It isn't code-signed yet, so SmartScreen shows
"Windows protected your PC" the first time: choose **More info**, then
**Run anyway**.

The app talks to `aether-1`, Aether's mainnet, through its public node
over TLS, so no local node is needed (Settings → Network takes your own
node instead). Balances are real money. It keeps its own keys in `%APPDATA%\Aether Pay\keyring`
(macOS: `~/Library/Application Support/Aether Pay/keyring`), so it lists
only the accounts you set up in it, never every key the command-line
tools made in `~/.aether`. The first launch offers to create an account
(with a 24-word recovery phrase), recover one from its phrase, or bring
over one key from `~/.aether`; the CLI keeps its copy. The account menu
also lists the agents you've given an allowance to, read-only. It listens
on `localhost:8090`: quit any `walletapi` you started by hand first.

## Updates

**Settings** shows the app's version and whether a newer release exists;
the app also checks on launch and every 6 hours, and puts a dot on
Settings when one does. **Update** downloads it (with the previous
release's `.blockmap` on GitHub, only the blocks that changed, not the
whole installer), and **Restart to update** installs it and reopens the
app. Nothing downloads or installs until you click, and your keys, in
the keyring folder, aren't touched.

It reads this repo's releases (`electron-updater`, GitHub provider; a
`1.x` app takes only full releases, the `v1.x` mainnet tags, while the
retired testnet's `-testnet` builds read prereleases), which carry the
installer, its `.blockmap` and the update-info `.yml` (see
`.github/workflows/desktop.yml`). Only the Windows app updates itself;
the releases carry no macOS or Linux build. Versions before
0.2.3-testnet don't include the updater, so moving to it is one last
manual install, and so is the move from a testnet build (`0.2.x-testnet`,
which pointed at the retired testnet) to a `1.x` one. The installer isn't
code-signed, so updates aren't
signature-checked beyond the SHA-512 in the update-info file.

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

- Not code-signed. Unsigned installers will trigger OS security
  warnings (Windows SmartScreen, macOS Gatekeeper) on first run --
  something to revisit for wider distribution.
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
  it.
- Settings → Network picks aether-1's public node or one of your own
  (the public testnet was retired on 2026-12-05, so there is no network
  to choose). The choice lives in `settings.json` beside the keyring and
  walletapi restarts on it; walletapi refuses the unencrypted keyring on
  aether-1. The switch itself (the shell writing the setting and
  restarting walletapi) is untested in Electron so far; walletapi's side
  and the window are checked in a browser.
