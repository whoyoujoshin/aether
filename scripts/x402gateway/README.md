# Public x402 gateway

Examples for running `cmd/x402gateway` as a public HTTPS gateway. Nothing
here is deployed: the gateway has never been run in public.

- `aether-x402gateway.service` — a hardened systemd unit. The process
  listens on loopback, keeps settlement claims on disk, and requires
  separate gateway and console hosts.
- `Caddyfile.pay` — HTTPS for the paid `/g/` host.
- `Caddyfile.console` — HTTPS for the developer console.

Operator docs: [docs/X402-GATEWAY.md](../../docs/X402-GATEWAY.md).
