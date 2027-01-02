"""clients/testdata/networks.json: the public networks every client names (the Go wallet's
wallet/network.go, the TypeScript client's src/networks.ts)."""
import json
import pathlib
import unittest

from aether_client import NETWORKS, AetherClient, network_by_name, network_for_chain, usdc_with

FILE = json.loads((pathlib.Path(__file__).parents[2] / "testdata" / "networks.json").read_text())


def kwargs(u):
    keys = {"channel": "usdc_channel", "path": "usdc_path", "baseDenom": "usdc_base_denom", "issuer": "usdc_issuer"}
    return {keys[k]: v for k, v in u.items() if v}


class TestNetworks(unittest.TestCase):
    def test_networks_match_the_shared_vectors(self):
        self.assertEqual(len(NETWORKS), len(FILE["networks"]))
        for n, v in zip(NETWORKS, FILE["networks"]):
            self.assertEqual(n.name, v["name"])
            self.assertEqual(n.chain_id, v["chainId"])
            self.assertEqual(n.rpc, v["rpc"])
            self.assertEqual(n.grpc, v["grpc"])
            self.assertEqual(n.faucet, v["faucet"])
            self.assertEqual(n.opener, v["opener"])
            self.assertEqual(n.job_board, v["jobBoard"])
            self.assertEqual((n.usdc.path, n.usdc.base_denom, n.usdc.issuer),
                             (v["usdc"]["path"], v["usdc"]["baseDenom"], v["usdc"]["issuer"]))
            self.assertEqual(n.real, v["real"])
            self.assertIs(network_by_name(n.name), n)
            self.assertIs(network_by_name(n.chain_id), n)
            self.assertIs(network_for_chain(n.chain_id), n)
        with self.assertRaises(ValueError):
            network_by_name("devnet")
        self.assertIsNone(network_for_chain("aether-rc-1"))
        self.assertTrue(FILE["retired"])
        for r in FILE["retired"]:
            with self.assertRaisesRegex(ValueError, "retired"):
                network_by_name(r)
        self.assertIsNone(network_for_chain("aether-testnet-1"))

    def test_usdc_with_matches_the_shared_vectors(self):
        for c in FILE["usdcWith"]:
            g = c["given"]
            got = usdc_with(network_by_name(c["network"]), g.get("channel"), g.get("path"), g.get("baseDenom"),
                            g.get("issuer"))
            self.assertEqual(got, kwargs(c["usdc"]), c["name"])

    def test_a_client_on_a_network(self):
        with self.assertRaisesRegex(ValueError, "retired"):
            AetherClient(network="testnet")
        with self.assertRaisesRegex(ValueError, "retired"):
            AetherClient(chain_id="aether-testnet-1")
        self.assertEqual(AetherClient("http://x", chain_id="aether-testnet-1").chain_id, "aether-testnet-1",
                         "a node of one's own still works")

        self.assertEqual(AetherClient(network="mainnet").chain_id, "aether-1", "its public RPC")
        m = AetherClient("http://localhost:26657", network="mainnet", usdc_path="transfer/channel-7")
        self.assertEqual(m.chain_id, "aether-1")
        self.assertEqual(m.assets.by_symbol("USDC").origin, "Injective over transfer/channel-7")
        for c in FILE["usdcAssets"]:
            n = network_by_name(c["network"])
            for client in (AetherClient(network=n.name), AetherClient("http://localhost:26657", network=n.name),
                           AetherClient(chain_id=n.chain_id), AetherClient()):
                usdc = client.assets.by_symbol("USDC")
                self.assertEqual((usdc.symbol, usdc.denom, usdc.base_unit, usdc.decimals, usdc.origin),
                                 (c["symbol"], c["denom"], c["baseUnit"], c["decimals"], c["origin"]))
        self.assertIsNone(AetherClient("http://x", chain_id="aether-rc-dev").assets.by_symbol("USDC"),
                          "a devnet has none unless given")
        with self.assertRaisesRegex(ValueError, "is chain aether-1"):
            AetherClient("http://x", chain_id="aether-testnet-1", network="mainnet")
        self.assertEqual(AetherClient().chain_id, "aether-1", "no network: aether-1")
        self.assertEqual(AetherClient("http://x").chain_id, "aether-1", "no network, an rpc: still aether-1")
        with self.assertRaisesRegex(ValueError, "rpc is required"):
            AetherClient(chain_id="aether-rc-dev")


if __name__ == "__main__":
    unittest.main()
