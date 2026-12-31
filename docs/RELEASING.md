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
- `aether-<platform>.spdx.json`, an SBOM for each archive, and build provenance attestations (below)

The MCP bundle (`aether-wallet.mcpb`), its MCP Registry entry (`server.json`) and the desktop installer are built only for `-testnet` tags, so they don't ship now: an aether-1 bundle and installer hold real funds and wait for their own release decision. The rest of this page's MCP Registry steps apply only once they do. The workflow writes stock release notes; paste the real ones in with Edit afterwards.

Check the run in the Actions tab, and that the published `aetherd` matches the reproducible build.

### Provenance and SBOMs

After the release is published, the workflow's `provenance` job signs a build provenance attestation for it: a statement, signed with the run's own short-lived identity (no stored key) and kept by GitHub and in the public Sigstore log, that this repository's `release.yml`, run at this tag, produced each file, named by its sha256. It covers:

- every download `SHA256SUMS` lists (the archives, the Aether Pay installers, the extension zip);
- every program inside the archives, so a binary can be checked after unpacking;
- the SBOMs: `aether-<platform>.spdx.json`, one per archive, added to the release by the same job. Each is an SPDX 2.3 list of the Go modules, with versions, and the Go version inside every program of that archive, read from the built programs by `syft` (the `sbom` jobs).

The job reads the published files and changes none of them: the archives, `SHA256SUMS` and `aetherd`'s sha256 are what they were without it. It runs after the release, so if it fails the release is out without attestations; re-run that one job from the Actions tab (it signs the same files again and replaces the SBOMs with the same ones).

To verify a download, with a recent [GitHub CLI](https://cli.github.com):

```bash
gh attestation verify aether-linux-amd64.tar.gz -R whoyoujoshin/aether \
  --signer-workflow whoyoujoshin/aether/.github/workflows/release.yml \
  --source-ref refs/tags/v1.0.37

tar -xzf aether-linux-amd64.tar.gz aetherd
gh attestation verify aetherd -R whoyoujoshin/aether \
  --signer-workflow whoyoujoshin/aether/.github/workflows/release.yml \
  --source-ref refs/tags/v1.0.37
```

`-R` alone checks the file was built by some workflow of this repository; `--signer-workflow` and `--source-ref` pin it to the release workflow and the tag. It exits 0 and prints the run that built the file, or fails if no attestation matches the file's sha256. Add `--format json` to read the statement (the commit is `predicate.buildDefinition.resolvedDependencies[0].digest.gitCommit`). On a machine without network access, `gh attestation download <file> -R whoyoujoshin/aether` first, then `gh attestation verify <file> -R whoyoujoshin/aether --bundle <the .jsonl it wrote>`.

An attestation says where a file was built, not that the build is right. For `aetherd` the reproducible build is still the check that counts: build the tag with `scripts/rc/build-aetherd.sh` and compare sha256. Releases before the first tag with this job have no attestations.

The seller kit's image (`ghcr.io/whoyoujoshin/aether-paywall`) carries BuildKit's own provenance, attached to the image by `docker/build-push-action`; it isn't part of the attestations above.

### The workflows themselves

- Every action in `.github/workflows` is pinned to a full commit SHA, with its version in a comment beside it. A tag such as `v4` can be moved to other code by whoever controls the action's repository; a commit can't. Dependabot (`.github/dependabot.yml`) opens one grouped pull request a week moving the SHAs and comments together. Read what changed in an action before merging it, above all for the ones that run in publishing jobs (`softprops/action-gh-release`, `pypa/gh-action-pypi-publish`, `actions/attest-build-provenance`, the `docker/*` actions). When adding an action by hand, take the SHA from its repository (`git ls-remote https://github.com/<owner>/<action> refs/tags/<version>`; for an annotated tag use the `^{}` line).
- Tools a workflow downloads (`mcp-publisher`, `syft`) are fetched at a fixed version and checked against a sha256 written in the workflow.
- Every workflow's token is read-only unless a job says otherwise, and only the jobs that publish say otherwise: `release` (`contents: write`), `image` (`packages: write`), `provenance`, the registry jobs and `publish-clients.yml`'s jobs (`id-token: write`). No checkout keeps its token in `.git/config` (`persist-credentials: false`).
- A release takes nothing from a cache: the Go and npm caches are off on tag runs, so modules come from the Go proxy and the npm registry and are checked against `go.sum` and the lockfiles.
- Values that come from a tag or another job reach `run:` scripts through `env:`, never by `${{ }}` inside the script.
- No workflow uses `pull_request_target`, and none that runs on pull requests has a secret or a write token. Keep it that way: a workflow that needs either must not check out or run a pull request's code.
- Dependabot opens security updates only for Go modules, npm, pip and cargo (no routine version bumps: an SDK or CometBFT bump is a consensus decision). `scripts/rc/vulncheck.sh` and `scripts/rc/npm-audit.sh` stay the gate.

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
