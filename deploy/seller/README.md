# Seller kit: a paywall in a few minutes

Everything [docs/SELL.md](../../docs/SELL.md) has you assemble by hand, as
one Docker Compose stack:

- **`paywall`** in front of your API, charging per request in AETH on
  aether-1 and, if you want, in USDC on Base;
- **Caddy** in front of the paywall, which gets and renews the HTTPS
  certificate by itself;
- a volume for the **settlement claims**, so a restart or an upgrade keeps
  the record of which payments were served;
- every setting in one file, `.env`.

The Base offer starts on **Base Sepolia** (test USDC, no key), so a first
run can't charge anyone real money on Base. Going to Base mainnet is one
line in `.env` and one key file ([below](#usdc-on-base-mainnet)). The AETH
offer is on aether-1 from the start: it is live once you list it.

You need a server with Docker and a hostname pointing at it, with ports 80
and 443 open. Your API needs no changes.

```bash
git clone https://github.com/whoyoujoshin/aether
cd aether/deploy/seller
```

The image is `ghcr.io/whoyoujoshin/aether-paywall`, published with each
release from this folder's `Dockerfile`. It holds `paywall`, `aetherd` and
`wallet`, and runs as a user without root. To build it from the checkout
instead (or if the pull is refused), run `docker compose build`: the
commands below then use your build.

## 1. A payee key

Payments go to this account, and only it can list the service. The key
doesn't need to be on the server: the paywall only needs its address. Make
it wherever you'll keep it (your own computer is fine), in a Docker volume:

```bash
docker run --rm -it -v aether-payee-key:/keys ghcr.io/whoyoujoshin/aether-paywall \
  aetherd keys add payee --keyring-backend file --keyring-dir /keys
```

It asks for a passphrase, then prints the address (`aether1…`) and a
recovery phrase. Keep the phrase: it is the only backup. Use a key made
this way, not one from another wallet (see "A payee key" in SELL.md).

**Open it.** A new address has no account until something is sent to it.
The account opener sends 0.001 AETH, once, to an address the chain has
never seen, which pays for about 24 listings:

```bash
docker run --rm ghcr.io/whoyoujoshin/aether-paywall wallet open-account aether1...
```

## 2. Fill in `.env`

```bash
cp .env.example .env
```

| Setting | What it is |
| --- | --- |
| `UPSTREAM` | Your API, as the paywall's container reaches it |
| `NAME`, `DESCRIPTION` | What agents read in the directory |
| `FREE` | Paths served without payment, e.g. `/help` |
| `PUBLIC_HOST` | The hostname agents use; the service's URL is `https://<PUBLIC_HOST>` |
| `PAY_TO`, `PRICE` | Your payee address and the price of a request in AETH |
| `BASE_USDC_PRICE`, `BASE_PAY_TO` | The price in USDC on Base and the 0x address paid; leave the price empty for no Base offer |
| `BASE_NETWORK` | `base-sepolia` (the default) or `base` |

**Where your API is.** `UPSTREAM` is read inside a container, where
`localhost` is the container itself:

- An API on the same machine: `http://host.docker.internal:8000`. On Linux
  it must listen on Docker's bridge address (or all addresses), not only
  `127.0.0.1`; keep its port closed to the outside, or callers can skip
  paying.
- An API in a container: add it to `compose.yaml` as a service and name it,
  `http://my-api:8000`. It then needs no published port at all.

A paywall flag with no variable here (`paywall --help` lists them) goes in
`compose.yaml`, after `serve` in the paywall's `command:`.

## 3. Start it

```bash
docker compose up -d
docker compose logs -f paywall
```

The log shows the prices and the payee. Caddy asks Let's Encrypt for the
certificate as it starts, which takes a few seconds.

```bash
curl -i https://api.example.com/                  # 402, with a PAYMENT-REQUIRED header
curl https://api.example.com/.well-known/x402     # the manifest the directory reads
```

## 4. Preflight

`paywall preflight` checks the setup from the outside, as an agent and the
directory will see it. It only reads. On the server:

```bash
docker compose exec paywall paywall preflight --url https://api.example.com
```

And where the payee key is, so it also checks the manifest pays your key:

```bash
docker run --rm -it -v aether-payee-key:/keys ghcr.io/whoyoujoshin/aether-paywall \
  paywall preflight --url https://api.example.com --key payee --keyring-backend file --keyring-dir /keys
```

Fix every `FAIL` line; each says how. `settlement-claims` is always a
warning, because nothing outside can see the server's flags: here the kit
sets it. "Before you list: preflight" in SELL.md explains each line.

## 5. List it

Where the payee key is:

```bash
docker run --rm -it -v aether-payee-key:/keys ghcr.io/whoyoujoshin/aether-paywall \
  paywall list --url https://api.example.com --key payee --keyring-backend file --keyring-dir /keys
```

Agents see it within a few minutes (`find_services`, or the explorer's
Services page). Add `--delist` to withdraw it.

## USDC on Base mainnet

With `BASE_NETWORK=base-sepolia` buyers pay test USDC, settled by
x402.org's free facilitator. For real USDC:

1. Put your Coinbase Developer Platform Secret API key, the JSON file the
   portal downloads, at `secrets/cdp-key.json`, readable only by the
   paywall's user:

   ```bash
   sudo chown 65532:65532 secrets/cdp-key.json && sudo chmod 600 secrets/cdp-key.json
   ```

   The key is mounted into the container read-only as a file. It is never
   an environment variable, and `secrets/` is ignored by git.
2. In `.env`, set `BASE_NETWORK=base`.
3. `docker compose up -d`, then ask Coinbase whether it accepts the key
   from this machine:

   ```bash
   docker compose exec paywall paywall preflight --url https://api.example.com --cdp-key-file /secrets/cdp-key.json
   ```

   If the key has an IP allowlist, it must include every address the server
   connects from (IPv6 too).

The paywall refuses to start on `base` without the key file, and says so.

## Restarts, upgrades and the claims

The claims live in the `aether-seller_claims` volume. `docker compose
restart`, `down` and `up`, and a new image all keep it.
**`docker compose down -v` deletes it**, and with it the record of which
payments were served: don't use `-v` on a live service.

To upgrade, `docker compose pull && docker compose up -d` (or pin a
release: `PAYWALL_IMAGE=ghcr.io/whoyoujoshin/aether-paywall:<tag>` in `.env`).

One stack is one paywall. A second service paid to the same address must
share the same claims: add it to this `compose.yaml` as another paywall
service with the same `claims:/data` volume and its own `NAME`, not as a
second copy of the stack ("Settlement claims" in SELL.md says why).

## Try it locally

On your own computer, with no hostname. `compose.demo.yaml` adds a
stand-in API that answers every request with the same JSON. In `.env`:

```bash
UPSTREAM=http://demo-upstream:8000
SITE_ADDRESS=localhost
PUBLIC_URL=https://localhost:8443
HTTP_PORT=8080
HTTPS_PORT=8443
```

```bash
docker compose -f compose.yaml -f compose.demo.yaml up -d
curl -ik https://localhost:8443/
```

For `localhost` Caddy signs the certificate with its own local authority,
which nothing else trusts: hence curl's `-k`. `SITE_ADDRESS=:80` with
`PUBLIC_URL=http://localhost:8080` serves plain HTTP instead. Neither can
be listed: the directory and `paywall list` read the manifest only from
public HTTPS, and `paywall preflight` needs `--allow-private` to look at
either. A real hostname gets a real certificate with no extra setting.

`bash smoke-test.sh` runs this way and checks the 402, the manifest, the
claims volume across a restart, and preflight inside the container.

## Building the image

```bash
docker build -f deploy/seller/Dockerfile -t aether-paywall .   # from the repository's root
```

The programs are built as the releases are: the Go toolchain `go.mod`
names, no cgo, `-trimpath`, no VCS stamp. The final image is distroless
(static, non-root) with only busybox's shell beside the three programs.
For both architectures: `docker buildx build --platform linux/amd64,linux/arm64 …`.
