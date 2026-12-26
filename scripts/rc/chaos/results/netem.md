
**timeout_commit 5 s (aether-1)**

| Fault on v1's links | Blocks | Mean block time (s) | Longest gap (s) | Blocks decided after round 0 | v1's precommits: commit / nil / absent | v1 missed | Blocks v1 proposed |
|---|---|---|---|---|---|---|---|
| none (baseline) | 35 | 5.31 | 5.3 | 0 (highest round 0) | 35 / 0 / 0 | 0% | 9 |
| 100 ms delay | 35 | 5.37 | 5.5 | 0 (highest round 0) | 35 / 0 / 0 | 0% | 8 |
| 300 ms delay, 100 ms jitter | 35 | 5.51 | 6.1 | 0 (highest round 0) | 35 / 0 / 0 | 0% | 9 |
| 1 s delay | 35 | 5.86 | 7.3 | 0 (highest round 0) | 35 / 0 / 0 | 0% | 9 |
| 2.5 s delay | 35 | 6.36 | 9.9 | 9 (highest round 1) | 10 / 1 / 24 | 71% | 0 |
| 50 ms delay, 5% loss | 35 | 5.36 | 5.5 | 0 (highest round 0) | 35 / 0 / 0 | 0% | 8 |
| 200 ms delay, 200 ms jitter, 20% loss (peer-1's 2.4 GHz link) | 35 | 5.52 | 6.2 | 0 (highest round 0) | 35 / 0 / 0 | 0% | 9 |
| link passes nothing for 20 s of every 60 s | 35 | 5.73 | 9.7 | 3 (highest round 1) | 25 / 3 / 7 | 29% | 6 |

**timeout_commit 1 s**

| Fault on v1's links | Blocks | Mean block time (s) | Longest gap (s) | Blocks decided after round 0 | v1's precommits: commit / nil / absent | v1 missed | Blocks v1 proposed |
|---|---|---|---|---|---|---|---|
| none (baseline) | 107 | 1.31 | 1.7 | 0 (highest round 0) | 107 / 0 / 0 | 0% | 27 |
| 300 ms delay, 100 ms jitter | 107 | 1.51 | 2.1 | 0 (highest round 0) | 107 / 0 / 0 | 0% | 27 |
| 1 s delay | 107 | 2.42 | 5.8 | 26 (highest round 1) | 0 / 0 / 107 | 100% | 0 |
| 200 ms delay, 200 ms jitter, 20% loss (peer-1's 2.4 GHz link) | 107 | 1.52 | 2.4 | 0 (highest round 0) | 102 / 3 / 2 | 5% | 27 |
| link passes nothing for 20 s of every 60 s | 107 | 1.53 | 5.8 | 4 (highest round 1) | 86 / 2 / 19 | 20% | 23 |

App hashes: v1 2EDA63669062  v2 2EDA63669062  v3 2EDA63669062  v4 2EDA63669062  
