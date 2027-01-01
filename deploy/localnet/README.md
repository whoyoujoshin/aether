# Localnet

A whole Aether network on one machine, for development: see
[docs/LOCALNET.md](../../docs/LOCALNET.md).

```bash
docker compose up --build    # start it; the banner lists the endpoints and the dev keys
bash smoke.sh                # check it end to end
docker compose down -v       # stop it and forget everything
```

Dev only: its keys are made at first start, unencrypted, and printed to
the log. Never use one on aether-1.
