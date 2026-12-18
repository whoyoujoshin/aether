# Discovery descriptions for the paid services

One file per service in `../services-mainnet.txt`, read by its paywall
with `--bazaar-file` (`install-mainnet.sh` copies them to
`/etc/aether-svc/bazaar/` and passes the flag when a service has one).
Each paywall sends its description in every `PAYMENT-REQUIRED` as x402's
`bazaar` extension, and the facilitator that settles a Base payment
(Coinbase's) catalogs the service from it.

Fields: `method`; an example `queryParams` (GET) or `bodyType` and
`body` (POST); `required`; `output` (`type` and an `example`, whose
values are illustrations, not live data); and `serviceName` (at most 32
printable ASCII characters), up to 5 `tags`, and `iconUrl`. The paywall
refuses a file that breaks the spec's rules instead of letting a catalog
drop the field quietly.
