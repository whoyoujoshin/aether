The sentry stalls for 90 s.

Powers when the faults began: lon 42.2%  v2 20.9%  v3 21.1%  v4 15.8%.

| Sentries lon can reach | lon's share | Fault on s1 | Blocks made during the fault | Longest gap between blocks (s) | First block after the fault ended (s) | Blocks decided after round 0 | lon's precommits: commit / nil / absent | Public node behind s1: most blocks behind | chainwatch alerts (s after the fault began) |
|---|---|---|---|---|---|---|---|---|---|
| two (s1, s2) | 42.2% | process frozen | 56 | 1.8 | 1.0 | 0 (highest round 0) | 69 / 0 / 0 | 56 | node_behind pub +18 |
| two (s1, s2) | 41.8% | 8 s delay on every link | 56 | 1.8 | 0.7 | 0 (highest round 0) | 69 / 0 / 0 | 57 | node_behind pub +22 |
| two (s1, s2) | 44.1% | links cut | 56 | 1.9 | 0.6 | 0 (highest round 0) | 69 / 0 / 0 | 57 | node_behind pub +21 |
| one (s1) | 41.1% | process frozen | 0 | 97.2 | 6.0 | 1 (highest round 1) | 13 / 0 / 0 | 1 | tip_stalled +31, tip_resumed +96 |
| one (s1) | 41.1% | 8 s delay on every link | 0 | 100.9 | 10.7 | 1 (highest round 3) | 13 / 0 / 0 | 1 | tip_stalled +29, tip_resumed +99 |
| one (s1) | 39.5% | links cut | 0 | 96.5 | 6.1 | 1 (highest round 1) | 13 / 0 / 0 | 1 | tip_stalled +33, tip_resumed +98 |

App hashes at the end: lon 265E464591C0  s1 265E464591C0  s2 265E464591C0  v2 265E464591C0  v3 265E464591C0  v4 265E464591C0  pub 265E464591C0  
