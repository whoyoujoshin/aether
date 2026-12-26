| big's share of the power | Variant | Blocks | Mean block time (s) | a: commit / nil / absent | b: commit / nil / absent | Blocks decided after round 0 |
|---|---|---|---|---|---|---|
| 43.6% to 56.5% | default config, through the sentry (control: big under 2/3) | 80 | 2.59 | 80 / 0 / 0 (0% nil) | 79 / 1 / 0 (1% nil) | 0 |
| 78.3% to 85.8% | default config, through the sentry | 80 | 2.09 | 2 / 78 / 0 (98% nil) | 2 / 78 / 0 (98% nil) | 0 |
| 84.7% to 71.5% | 100 ms of delay on a's links | 80 | 2.12 | 1 / 79 / 0 (99% nil) | 1 / 79 / 0 (99% nil) | 0 |
| 65.7% to 70.1% | a and b also peer with big directly | 80 | 2.45 | 57 / 23 / 0 (29% nil) | 57 / 23 / 0 (29% nil) | 0 |
| 79.4% to 68.6% | peer_gossip_sleep_duration 10 ms on every node, through the sentry | 80 | 2.09 | 10 / 70 / 0 (88% nil) | 11 / 69 / 0 (86% nil) | 0 |

Powers at the end: a 14.3%  b 17.1%  big 68.6%. Seat work: a nil precommit counts as signed (x/pow/nil_signed.go), so a and b kept their seats throughout.
