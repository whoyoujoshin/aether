"""x402 extension adapters match the shared Go vectors."""

import json
import os
import unittest

from aether_client.x402_extensions import ExtensionError, run_vector

VECTORS = os.path.join(os.path.dirname(__file__), "..", "..", "..", "x402", "extensions", "testdata", "vectors.json")


def canon(v):
    return json.dumps(v, sort_keys=True, separators=(",", ":"))


class X402ExtensionVectors(unittest.TestCase):
    def test_vectors(self):
        with open(VECTORS) as f:
            data = json.load(f)
        self.assertTrue(data["vectors"])
        for v in data["vectors"]:
            if v["ok"]:
                got = run_vector(v)
                if "mapped" in v:
                    self.assertEqual(canon(got), canon(v["mapped"]), v["id"])
            else:
                with self.assertRaises(ExtensionError, msg=v["id"]) as cm:
                    run_vector(v)
                if v.get("reason"):
                    self.assertEqual(cm.exception.reason, v["reason"], v["id"])


if __name__ == "__main__":
    unittest.main()
