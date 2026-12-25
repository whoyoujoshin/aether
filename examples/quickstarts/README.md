# Quickstarts

Short, copy-paste starts for paying aether-1 over standard x402 v2
(`cosmos:aether-1`). Each snippet is under ten lines. The paying account
needs AETH: the [opener](https://open.aethchain.org/request) sends
0.001 AETH once to a new address.

| | |
|---|---|
| TypeScript | [typescript.ts](typescript.ts): discover, pay, verify the receipt |
| Python | [python.py](python.py): the same in Python |
| MCP | [mcp.md](mcp.md): hosted read-only server, or `agentmcp` to spend |
| OpenAI Agents / tool calling | [openai-agents.py](openai-agents.py), [openai-tools.ts](openai-tools.ts) |
| ElizaOS | [eliza.md](eliza.md) |
| LangChain | [langchain.py](langchain.py) |

On a devnet, build the client with `AetherClient.fromNode({ rpc })` /
`AetherClient.from_node(rpc)` so the chain ID comes from the node. A
client left on the default `aether-1` refuses a `cosmos:aether-rc-…`
offer and names that fix.

Core packages stay light: `@x402/core`, the Python `x402` package,
OpenAI Agents, LangChain and ElizaOS are optional. `fetchExact` /
`fetch_exact` pay a 402 with no extra dependency.

Shared fixtures: [`clients/testdata/x402v2.json`](../../clients/testdata/x402v2.json),
run by `npm test` and `pytest`.
