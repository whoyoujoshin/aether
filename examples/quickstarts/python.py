import os
from aether_client import AetherClient, Key, discover_resources, fetch_exact

client = AetherClient(network="mainnet")
key = Key.from_mnemonic(os.environ["AETHER_MNEMONIC"])
svc = discover_resources(network="cosmos:aether-1")["items"][0]
paid = fetch_exact(client, key, svc["resource"], max_amount="0.01 AETH")
print(paid["response"].status, paid.get("tx_hash"), getattr(paid.get("receipt"), "verified", None))
