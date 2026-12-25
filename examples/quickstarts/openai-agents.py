import os
from aether_client import AetherClient, Key
from aether_client.agent_tools import AetherToolkit

kit = AetherToolkit(AetherClient(network="mainnet"), Key.from_mnemonic(os.environ["AETHER_MNEMONIC"]),
                    max_per_payment="0.1 AETH", daily_budget="1 AETH")
tools = kit.openai_agents()  # Agent(name="buyer", tools=tools)
print(len(tools), "tools; aether_call_paid_api pays a 402")
