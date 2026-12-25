"""The light client against a running node (scripts/rc/light-client.sh runs it
against a devnet; not a pytest file: the test suite stays offline):

    LIGHT_RPC=http://127.0.0.1:26657 LIGHT_CHAIN=aether-rc-light LIGHT_FROM=34 \\
      LIGHT_ACCOUNTS=aether1...,aether1... python3 tests/live_light_client.py

It trusts the block at LIGHT_FROM (its hash read from the node here; in real
use it comes from a source you trust), follows the chain to the node's newest
block and proves each account's balance and stored key.
"""

import os
import pathlib
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[1]))

from aether_client import LightClient, LightClientError, RpcLightProvider, header_hash  # noqa: E402
from aether_client.tendermint import to_hex  # noqa: E402


def main() -> int:
    rpc, chain = os.environ.get("LIGHT_RPC", ""), os.environ.get("LIGHT_CHAIN", "")
    start = int(os.environ.get("LIGHT_FROM", "0"))
    accounts = [a for a in os.environ.get("LIGHT_ACCOUNTS", "").split(",") if a]
    if not rpc or not chain or start < 1:
        print("set LIGHT_RPC, LIGHT_CHAIN and LIGHT_FROM", file=sys.stderr)
        return 2
    provider = RpcLightProvider(rpc)
    requests = [0]
    call = provider.rpc.call

    def counting(*a, **k):
        requests[0] += 1
        return call(*a, **k)
    provider.rpc.call = counting

    anchor = to_hex(header_hash(provider.light_block(start).header))
    client = LightClient(start, anchor, chain_id=chain, provider=provider)
    tip = client.verify_header()
    print(f"trusted {start} {anchor[:16]}… -> verified {tip.height} {tip.hash[:16]}… ({tip.height - start} blocks, {requests[0]} requests)")
    if tip.height <= start:
        raise SystemExit("the node has nothing above the trusted block")
    for address in accounts:
        try:
            balance = client.verify_balance(address)
            account = client.verify_account(address)
            rotation = client.verify_rotation(address)
        except LightClientError as e:
            if e.code != "unprovable_absence":
                raise
            print(f"{address}: {e}")
            continue
        key = "no account" if account is None else (f"key {to_hex(account.pub_key)[:16]}…" if account.pub_key else "no key stored")
        line = f"{address}: {balance} uaeth, {key}"
        if account:
            line += f", sequence {account.sequence}"
        if rotation.pending_rotation:
            line += f", key change pending at {rotation.pending_rotation.apply_height}"
        print(line)
    try:  # a wrong trusted hash is refused
        LightClient(start, "00" * 32, chain_id=chain, provider=provider)
        raise SystemExit("a wrong trusted hash was accepted")
    except LightClientError as e:
        if e.code != "trusted_hash_mismatch":
            raise
    print(f"Python light client: ok at {client.latest_trusted().height}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
