# Node locations on the explorer's Validators globe

The Validators page's globe and its "voting power by region" bar show
where accounts run, **as someone chose to publish it**. Two sources are
merged into `GET /api/locations`:

1. **Operator file** (`--node-locations`). A cron job on the server writes
   this. The explorer never writes it.
2. **Opt-in file** (`--opt-in-locations`). Aether Pay and the web miner
   post a signed request; the explorer writes this file. The cron job
   must not touch it.

An account with no entry is "location not shared". That is the normal
case. Nothing is published until an operator adds a line or the account
ticks the checkbox.

## The operator file

One entry per miner account (the `aether1...` address the Validators page
lists the validator or miner under):

```json
[
  {"address": "aether13cfj5jny6h8r09rffmgwcp0vem4e7ud3uw9r72x050ce8y26d3csjzw5f6", "label": "seed",   "city": "New York",      "country": "US", "region": "N. America", "lat": 40.71, "lon": -74.01},
  {"address": "aether1jkh9gszgme73wwlm0xscs92s5epgjktl8w8dqw7rfl2krfecjyasufs6ny", "label": "sync3",  "city": "San Francisco", "country": "US", "region": "N. America", "lat": 37.77, "lon": -122.42},
  {"address": "aether1ara7r8dlyvzjrzzhxx0x6794544efjw9cw5454fjjym575t2nfyqgv3t0e", "label": "sync4",  "city": "Amsterdam",     "country": "NL", "region": "Europe",     "lat": 52.37, "lon": 4.90},
  {"address": "aether1k05ymu3zkf6lrhmufncckth8tafkw8sxytm0f9l7dy78pdmnpjvs8ke7eu", "label": "peer-1", "country": "US", "region": "N. America", "lat": 39.8, "lon": -98.6, "precision": "country"}
]
```

- `address`, `country`, `region`, `lat`, `lon` are required. `label` is the
  name shown when a row is hovered.
- `precision: "country"` publishes only the country: the city is dropped
  even if present, and the pin goes wherever `lat`/`lon` say, so use the
  country's middle.
- The loader refuses an entry with an `ip`, `host` or `remote_ip` field,
  coordinates off the globe, or an address that isn't `aether1...`.
- Use the city of the data centre, not anything finer. Coordinates to two
  decimals (about 1 km) are plenty.

On aether-1 the file is `/opt/aether/node-locations.json`. The cron that
refreshes it may rewrite the whole file. It must keep writing only this
path. The explorer merges the opt-in file beside it, so the cron does not
have to preserve lines it did not create.

## Opt-in from Aether Pay and the web miner

Both show a checkbox, **off by default**:

> Show my approximate location on the explorer map

Country only is the default. City is the other choice. Ticking publishes
that account. Unticking removes the pin, including an operator-file pin
for the same account (a tombstone in the opt-in file). Ticking again
clears the tombstone and publishes a new pin. An address on the denylist
cannot do either, so an operator pin for that address stays.

The account can also type a country (ISO code) or, for a city pin, a city
name. A country that isn't where the connection is gets that country's
middle and no city: the connection can't vouch for a city there. A city
name replaces the label, not the point.

No transaction and no fee. The account signs a short message with its
ML-DSA-44 key (`locshare`, the same bytes in `clients/ts`). The explorer
checks the signature against the key stored on the account. Until the
account has signed a transaction, the key the address derives from is
accepted, but the account must already exist on chain. The message carries
a timestamp (five minutes either way) and a nonce, so a captured request
can't be sent again.

`POST /api/locations` is that signed body. `GET /api/locations/self?address=`
is what the checkbox reads back: `shared` (a pin is showing), `optIn`
(the account published it), `operatorListed` (the operator file has it).

Pins for opted-in accounts are drawn on both globe tabs, including the
Signers tab, even when the account is not a validator and not on the
current epoch's leaderboard. Those extra pins are smaller. Hovering the
list under the globe turns the map toward one.

### What is stored

The explorer looks the visitor up in `--geoip-db` and keeps the country,
maybe the city, and a point. A city point is rounded to two decimals. A
country point is the middle of the country from `locshare`, not the
lookup's point, so a country pin is not the city in disguise.

The visitor's address is used for that lookup and as a rate-limit key.
The rate-limit map stores a hash of it, with a salt that lives only in
the process. The address is not written to the opt-in file, not put in a
response, and not logged. The file is rejected on the way in and on the
way out if an entry has an `ip`, `host` or `remote_ip` field. A bad file
makes `GET /api/locations` fail until the line is removed, same as a bad
operator file, so a hand edit can't publish one of those fields.

Limits, per process: 8 updates per visitor per 10 minutes, 6 per account
per hour, 60 in total per minute, and 20,000 opted-in accounts. A body
over 16 KiB is refused. Replacing `--geoip-db` is picked up on the next
opt-in (the file's modification time); a restart is not required for that.

### Denylist

`--location-denylist` is a text file, one `aether1...` address per line,
`#` comments. It is not compiled in. Put the founder address there. A
listed address gets `403` on opt-in and opt-out. Its operator-file pin,
if any, still shows, and a tombstone cannot hide it.

```
# founder miner account; the public checkbox must not move this pin
aether1...
```

The file is reread when it changes.

### Merge

For each address, the opt-in entry wins over the operator entry, unless
the address is denylisted (operator entry only) or the account has opted
out (neither). `optIn: true` on a pin means the account published it.

## Running it

The explorer has to be the process that sees the visitor. Behind Caddy,
bind it to loopback (`--listen 127.0.0.1`). Only then is the last
`X-Forwarded-For` entry taken as the visitor. A public bind ignores that
header.

```
--node-locations /opt/aether/node-locations.json
--opt-in-locations /opt/aether/opt-in-locations.json
--location-denylist /opt/aether/location-denylist.txt
--geoip-db /opt/aether/GeoLite2-City.mmdb
```

`--geoip-db` is a MaxMind GeoLite2-City or GeoLite2-Country database, or
another `.mmdb` with the same fields (`country.iso_code`, `city.names.en`,
`location.latitude`, `location.longitude`). GeoLite2-Country can only place
country pins; a city choice falls back to the country. Without the file,
opt-in is refused and the operator file still serves. GeoLite2's licence
asks for attribution wherever the database is used.

Create the opt-in file's directory writable by the explorer's user (the
first opt-in creates the file, mode `0644`), or precreate
`{"entries":[]}`. The denylist can be root-owned and world-readable; the
explorer only reads it.

`curl -s localhost:8081/api/locations | jq` shows the merge. An edit to
the operator file shows within a minute without a restart. The opt-in
file is read on each request.

This does not change consensus. `aetherd` is not part of it.

## Rollout

1. Download the `.mmdb` and write `/opt/aether/location-denylist.txt`
   with the founder address. Do not commit that address or the database.
2. Add the three flags above to `aether-explorer.service`'s `ExecStart`,
   beside the existing `--node-locations`. Leave the cron writing only
   `/opt/aether/node-locations.json`.
3. `systemctl daemon-reload`. Then rebuild and restart the explorer and
   `explorer-web` together (`scripts/deploy-explorer.sh` restarts the unit
   as it stands, so the flags have to be in the unit first). The web
   miner's checkbox is in that frontend build.
4. Aether Pay's checkbox is in the desktop app (`web/aether-pay-desktop.html`
   and `cmd/walletapi`). It uses the explorer URL the wallet already has
   (`--explorer`, `https://explorer.aethchain.org` on mainnet). No new
   walletapi flag. It ships in the next desktop release; until then the
   web miner is the only checkbox.
5. Check, from the server: `GET /api/locations` still lists the operator
   file; a non-founder account can opt in and the new file has no `ip`,
   `host` or `remote_ip`; opting out removes the pin; the founder address
   gets `403` and its operator pin stays; `GET /api/locations/self?address=`
   matches the checkbox.
