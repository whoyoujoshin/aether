# MCP

Read-only, nothing to install:

```bash
claude mcp add --transport http aether https://mcp.aethchain.org/mcp
```

Spend from your own key (`agentmcp init` prints the client config):

```bash
go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest && agentmcp init
```

Then ask the agent to `find_services` and `fetch_paid` a listed URL.
