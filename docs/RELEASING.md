# Releasing

Tags are pushed by hand, so nothing reaches `@latest`, the release downloads or the MCP Registry without someone deciding to ship it. Tag when `agentmcp`, `paywall`, the clients or anything chain-facing changes; explorer and docs changes don't need a release.

## 0. The release gate

Before a tag, and before anything is deployed from a commit, run the release gate on that commit and keep its summary with the release notes:

```bash
git checkout <merge-commit-sha>
bash scripts/rc/release-gate.sh --strict
```

It builds `aetherd` reproducibly (the two hashes in its summary are the ones the release must match), runs every test suite, and runs the rehearsals in `scripts/rc/`: the real binaries against devnets on that machine, about an hour and a half on 4 cores. A release whose gate hasn't passed isn't tagged. [RELEASE-GATE.md](RELEASE-GATE.md) lists the steps and which program each one exercises.

Also run Go's vulnerability check on the same commit:

```bash
bash scripts/rc/vulncheck.sh
```

It runs `govulncheck` (installing v1.11.0 if needed; it needs `vuln.go.dev`) over the root module, `arbiter`, `sim` and `worker`, and fails on any vulnerability our code calls that isn't allowed in the script with a reason. Fix one by updating the module or the Go toolchain. The `vulncheck` workflow runs the same check on every pull request that touches Go code and every Monday, so a new advisory against code already on main shows up within a week. `bench/` is reported, not checked: it stays on Go 1.25 and isn't shipped.

And npm's advisory check over every `package-lock.json`:

```bash
bash scripts/rc/npm-audit.sh
```

It counts only what each package ships (`npm audit --omit=dev`; build tools aren't counted) and fails on any moderate, high or critical advisory the script doesn't allow with a reason. A fix is usually `npm update <package> --package-lock-only`, or an `overrides` entry in `package.json` when the parent pins the old version. The same workflow runs it when a `package.json` or lockfile changes, and every Monday.

## 1. Tag

From a clone, on the merge commit you're releasing, named by its full hash (never a branch name):

```bash
git fetch origin
git tag v1.0.3 <merge-commit-sha>
git push origin v1.0.3
```

Versions are `vMAJOR.MINOR.PATCH` since aether-1's launch (`v1.0.0`, 2026-12-05); Go orders them, so `go install .../agentmcp@latest` picks the newest. Tags up to `v0.2.22-testnet` were the public testnet's, retired 2026-12-05: don't push `-testnet` tags any more. Each tag publishes the clients at its number, and a second tag with the same number would fail there.

Before tagging a consensus change, build `aetherd` from the commit with `scripts/rc/build-aetherd.sh` (linux and windows) on two machines and compare sha256: the release's `aetherd` must match.

## 2. Release Binaries (automatic, about 5 minutes)

`.github/workflows/release.yml` publishes a full release (not a prerelease) with:

- `aether-<platform>.tar.gz` for Linux, Windows and macOS (Intel and Apple Silicon): `aetherd` (built reproducibly), `wallet`, `faucet`, `explorer`, `agentmcp`, `paywall`, `powminer`, `validatorkeygen`, `minerwatch`, `chainwatch`
- `SHA256SUMS` for the archives

The MCP bundle (`aether-wallet.mcpb`), its MCP Registry entry (`server.json`) and the desktop installer are built only for `-testnet` tags, so they don't ship now: an aether-1 bundle and installer hold real funds and wait for their own release decision. The rest of this page's MCP Registry steps apply only once they do. The workflow writes stock release notes; paste the real ones in with Edit afterwards.

Check the run in the Actions tab, and that the published `aetherd` matches the reproducible build.

## 3. MCP Registry (automatic)

After the release is published, the workflow's `registry` job checks that the released `aether-wallet.mcpb` matches `server.json`'s SHA-256, then publishes `io.github.whoyoujoshin/aether-wallet`. It signs in as the repository's GitHub Actions run (`mcp-publisher login github-oidc`), so there's no token to store: the registry lets this repository's workflows publish `io.github.whoyoujoshin/*` names. The listing updates at https://registry.modelcontextprotocol.io within minutes; catalogs that mirror the registry pick it up on their own schedules.

If that job fails, publish by hand from an empty folder with the `whoyoujoshin` GitHub account ([`mcp-publisher`](https://github.com/modelcontextprotocol/registry/releases)):

```bash
curl -LO https://github.com/whoyoujoshin/aether/releases/download/v0.2.1-testnet/server.json
mcp-publisher login github     # device code: approve it while signed in as whoyoujoshin
mcp-publisher publish
```

## 4. npm and PyPI (automatic)

The same tag runs `publish-clients.yml`, which tests both clients and publishes them as `aether-chain-client`: the TypeScript client to [npm](https://www.npmjs.com/package/aether-chain-client), the Python client to [PyPI](https://pypi.org/project/aether-chain-client/) (imported as `aether_client`). The version is the tag's number: `v1.0.2` publishes `1.0.2` (and `v0.2.9-testnet` published `0.2.9`). A registry never accepts a version twice, so a failed release is fixed with the next tag, not a re-run.

- Neither registry needs a secret: both trust this repository's `publish-clients.yml` by name (a trusted publisher on the `aether-chain-client` package on npm and project on PyPI). Renaming the file breaks publishing until both are updated too.
- npm's package settings disallow token publishing, so a leaked token can't publish; only this workflow can.

### The ElizaOS plugin

The same workflow publishes `clients/eliza` as [`elizaos-plugin-aether`](https://www.npmjs.com/package/elizaos-plugin-aether), at the tag's version, depending on the client version that tag published. A trusted publisher is set in a package's settings on npmjs.com, so the package has to exist first: its first version goes up by hand, once; until then the job skips publishing with a warning. On a computer with Node 20 or later (DardenPC), after a tag's `aether-chain-client` is on npm (here 0.2.11), in PowerShell:

```powershell
git clone https://github.com/whoyoujoshin/aether C:\aether-publish   # a separate clone: leave C:\aether-data (peer-1's) alone
cd C:\aether-publish\clients\ts; npm ci; npm run build
cd ..\eliza; npm ci; npm test
npm version 0.2.11 --no-git-tag-version
npm pkg set "dependencies.aether-chain-client=^0.2.11"
npm login
npm publish --access public
cd C:\; Remove-Item -Recurse -Force C:\aether-publish
```

Then on npmjs.com, in the package's **Settings**: add a trusted publisher (GitHub Actions, `whoyoujoshin` / `aether`, workflow `publish-clients.yml`, no environment) and tick **Allow npm publish** (without it the workflow can only stage a version for approval), and under publishing access choose to require two-factor authentication and disallow tokens. Later tags publish it from the workflow. Done for 0.2.11 on 2026-10-11.

On Windows, run npm as `npm.cmd` if PowerShell refuses `npm.ps1` (scripts disabled), and note that `cmd` drops a `^` in arguments: the hand-published 0.2.11 depends on `aether-chain-client` `0.2.11` exactly; the workflow, on Linux, writes `^<version>`.
