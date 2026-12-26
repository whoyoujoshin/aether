Writing the history (16 senders, each sending as fast as the node takes them): with `[mempool] size = 5000` (CometBFT's default) spam: 13344 sent, 0 refused and retried, 78 s; with 20000, spam: 26672 sent, 0 refused and retried, 185 s.

History: 40016 transactions. Each row: pub restarted under the regime, then 60 s of searches from 8 workers (unless the row says otherwise). The cap is a memory cgroup of 1536 MiB (what MemoryMax sets); this machine has no swap.

| Regime on the searched node | Search | Searches answered / failed | Median / slowest answer (s) | Peak memory (MiB) | Most blocks behind | /status unanswered (s of 60) | Killed and restarted | Caught up again after (s) |
|---|---|---|---|---|---|---|---|---|
| no cap, no GOMEMLIMIT | tx.height>0, 1 worker | 55 / 0 | 1.1 / 2.1 | 1007 | 1 | 0 | 0 killed, 0 restarted | 1 |
| no cap, no GOMEMLIMIT | tx.height>0 | 136 / 0 | 3.6 / 4.6 | 7604 | 0 | 0 | 0 killed, 0 restarted | 1 |
| no cap, no GOMEMLIMIT | GetTxsEvent, every bank send | 120 / 0 | 4.0 / 6.7 | 7638 | 1 | 0 | 0 killed, 0 restarted | 1 |
| no cap, no GOMEMLIMIT | GetTxsEvent, one of the 16 senders | 799 / 0 | 0.6 / 0.8 | 789 | 1 | 0 | 0 killed, 0 restarted | 1 |
| no cap, no GOMEMLIMIT | one 120-block slab (what wallet.RecentTxs asks since v1.0.28) | 12524 / 0 | 0.0 / 0.1 | 177 | 1 | 0 | 0 killed, 0 restarted | 1 |
| cap, the node stops at it (MemoryHigh or swap), no GOMEMLIMIT | tx.height>0 | 0 / 8 | 0.0 / 0.0 | 1582 | 0 | 88 | 0 killed, 0 restarted | never (in 3 min) (still stopped at the cap when the flood ended) |
| cap, the node stops at it, GOMEMLIMIT = cap (the 12-17 setting) | tx.height>0 | 0 / 8 | 0.0 / 0.0 | 1583 | 0 | 86 | 0 killed, 0 restarted | never (in 3 min) |
| cap, the node stops at it, GOMEMLIMIT = 69% of cap | tx.height>0 | 0 / 8 | 0.0 / 0.0 | 1583 | 0 | 87 | 0 killed, 0 restarted | never (in 3 min) (still stopped at the cap when the flood ended) |
| cap, killed at it, Restart=on-failure, no GOMEMLIMIT | tx.height>0 | 0 / 1968 | 0.0 / 0.0 | 1418 | 41 | 52 | 9 killed, 9 restarted | 8 |
| cap, killed at it, Restart=on-failure, GOMEMLIMIT = 69% of cap (pub's regime since 12-20) | tx.height>0 | 0 / 1448 | 0.0 / 0.0 | 1563 | 26 | 34 | 7 killed, 7 restarted | 9 |
| same | tx.height>0, 2 workers | 98 / 0 | 1.2 / 1.6 | 1062 | 1 | 0 | 0 killed, 0 restarted | 1 |
| same, behind Caddy with a 403 on /tx_search and /block_search | tx.height>0 | 0 / 2392 | 0.0 / 0.0 | 122 | 1 | 0 | 0 killed, 0 restarted | 1 |
| same, behind Caddy with a 403 on GetTxsEvent | GetTxsEvent, every bank send | 0 / 2384 | 0.0 / 0.0 | 118 | 1 | 0 | 0 killed, 0 restarted | 1 |
| same, [tx_index] indexer = "null" | tx.height>0 | 0 / 2392 | 0.0 / 0.0 | 112 | 1 | 0 | 0 killed, 0 restarted | 1 |

**The same flood (8 workers, tx.height>0, 60 s) on the sentry s1, v1's only peer:**

| Regime on s1 | Blocks made | Mean block time (s) | v1's precommits: commit / nil / absent | s1 peak memory (MiB) | s1 /status unanswered (s) |
|---|---|---|---|---|---|
| cap, the node stops at it, no GOMEMLIMIT (Tokyo main on 12-17: GOMEMLIMIT equal to its limit, swap full) | 38 | 2.28 | 3 / 0 / 35 | 1581 | 85 |
| cap, killed at it, Restart=on-failure, GOMEMLIMIT = 69% of cap | 28 | 2.16 | 7 / 1 / 20 | 1579 | 32 |
| same, [tx_index] indexer = "null" on the sentry | 44 | 1.37 | 44 / 0 / 0 | 132 | 0 |

App hashes: v1 821F81932E01  s1 821F81932E01  v2 821F81932E01  v3 821F81932E01  v4 821F81932E01  pub 821F81932E01  


The "GetTxsEvent, every bank send" row and the two rows behind Caddy are from a second run on a history written the same way (`ROWS=caddy`): in the first, the GetTxsEvent query matched nothing and the Caddy binary had not started.
