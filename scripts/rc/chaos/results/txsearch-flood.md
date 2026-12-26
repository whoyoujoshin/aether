Writing the history (16 senders, each sending as fast as the node takes them): with `[mempool] size = 5000` (CometBFT's default) spam: 0 sent, 0 refused and retried, 0 s; with 20000, spam: 0 sent, 0 refused and retried, 0 s.

History: 0 transactions. Each row: pub restarted under the regime, then 60 s of searches from 8 workers (unless the row says otherwise). The cap is a memory cgroup of 1536 MiB (what MemoryMax sets); this machine has no swap.

| Regime on the searched node | Search | Searches answered / failed | Median / slowest answer (s) | Peak memory (MiB) | Most blocks behind | /status unanswered (s of 60) | Killed and restarted | Caught up again after (s) |
|---|---|---|---|---|---|---|---|---|
