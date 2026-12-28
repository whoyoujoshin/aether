"""Aether's public networks, as every client names them (the Go wallet's wallet.Network; shared
vectors: clients/testdata/networks.json). Pick one with AetherClient(network="mainnet", rpc=...)."""
from dataclasses import dataclass, field
from typing import Dict, Optional, Tuple


@dataclass(frozen=True)
class NetworkUSDC:
    """The USDC a network's tools accept, path "" where the network has none. On mainnet: Circle's USDC
    on Injective over Aether's channel-1, the one x/inflowcap lists (ibc/ED4C1954…1EC1 on Aether)."""
    path: str
    base_denom: str
    issuer: str


@dataclass(frozen=True)
class Network:
    name: str
    chain_id: str
    rpc: str  # "" where none is published yet: give your own node then
    grpc: str
    faucet: str  # "" on a network with none: mainnet has no faucet
    opener: str  # the account opener's /request URL ("" where none runs): 0.001 AETH once to a new address
    job_board: str
    usdc: NetworkUSDC
    real: bool  # funds have real value: keep keys encrypted; nothing hands out free funds


MAINNET = Network(
    name="mainnet",
    chain_id="aether-1",
    rpc="https://rpc.aethchain.org",
    grpc="grpc.aethchain.org:443",
    faucet="",
    opener="https://open.aethchain.org/request",
    job_board="https://explorer.aethchain.org/jobs",
    usdc=NetworkUSDC("transfer/channel-1", "erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a", "Injective"),
    real=True,
)

NETWORKS: Tuple[Network, ...] = (MAINNET,)

DEFAULT_NETWORK = MAINNET  # used when neither a network nor a chain is given

RETIRED_TESTNET_CHAIN_ID = "aether-testnet-1"  # the public testnet, retired on 2026-12-05 and no longer listed


def network_by_name(name: str) -> Network:
    """The network called name ("mainnet") or with that chain ID."""
    for n in NETWORKS:
        if name.lower() == n.name or name == n.chain_id:
            return n
    if name.lower() == "testnet" or name == RETIRED_TESTNET_CHAIN_ID:
        raise ValueError(f"the public testnet ({RETIRED_TESTNET_CHAIN_ID}) was retired on 2026-12-05: "
                         "use mainnet (aether-1), or a devnet of your own")
    raise ValueError(f'unknown network "{name}": want mainnet')


def network_for_chain(chain_id: str) -> Optional[Network]:
    """The public network with chain_id, or None for any other chain (a devnet, a rehearsal)."""
    for n in NETWORKS:
        if n.chain_id == chain_id:
            return n
    return None


def usdc_with(n: Network, channel: Optional[str] = None, path: Optional[str] = None,
              base_denom: Optional[str] = None, issuer: Optional[str] = None) -> Dict[str, str]:
    """What the given USDC setting leaves out, from the network's, as usdc_* keyword arguments: given only
    a path on mainnet, it is Circle's USDC on Injective over it, not Noble's uusdc, which a bare path
    otherwise means. Nothing given: the network's own USDC, if it has one."""
    if not (channel or path or base_denom or issuer):
        if not n.usdc.path:
            return {}
        return {"usdc_path": n.usdc.path, "usdc_base_denom": n.usdc.base_denom, "usdc_issuer": n.usdc.issuer}
    out = {k: v for k, v in (("usdc_channel", channel), ("usdc_path", path), ("usdc_base_denom", base_denom),
                             ("usdc_issuer", issuer)) if v}
    if path and not base_denom and not channel and n.usdc.base_denom:
        out["usdc_base_denom"] = n.usdc.base_denom
        out.setdefault("usdc_issuer", n.usdc.issuer)
    return out
