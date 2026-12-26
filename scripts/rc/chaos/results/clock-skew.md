### Part 1: four equal validators and a full node

| Node (its share) | Its clock error | Blocks made | Mean block time by header (s) | Blocks decided after round 0 | Its precommits: commit / nil / absent | Blocks it proposed | Chain time minus real time (s) | "Too far in the future" refusals: it / the others | CONSENSUS FAILURE lines | It ends this many blocks behind |
|---|---|---|---|---|---|---|---|---|---|---|
| v1 (25.0%) | 0s | 41 in 53 s | 1.31 | 0 (highest round 0) | 40 / 0 / 0 | 10 | -2 | 0 / 0 | 0 | 0 |
| v1 (25.0%) | 30s | 40 in 53 s | 1.32 | 0 (highest round 0) | 39 / 0 / 0 | 10 | -1 | 0 / 0 | 0 | 0 |
| v1 (25.0%) | 10m | 40 in 52 s | 1.31 | 0 (highest round 0) | 39 / 0 / 0 | 10 | -2 | 0 / 0 | 0 | 0 |
| v1 (25.0%) | -30s | 40 in 53 s | 1.32 | 0 (highest round 0) | 39 / 0 / 0 | 9 | -3 | 0 / 0 | 0 | 0 |
| v1 (25.0%) | -50s | 40 in 52 s | 1.31 | 0 (highest round 0) | 39 / 0 / 0 | 10 | -2 | 0 / 0 | 0 | 0 |
| v1 (25.0%) | -70s | 40 in 97 s | 2.55 | 10 (highest round 1) | 0 / 0 / 39 | 0 | -2 | 2 / 0 | 1 | 44 |
| v1 (25.0%) | -10m | 40 in 98 s | 2.50 | 10 (highest round 1) | 0 / 0 / 39 | 0 | -3 | 0 / 0 | 0 | 323 |
| v1 (25.0%) | -10m, tolerance 15m | 40 in 78 s | 2.04 | 6 (highest round 1) | 15 / 1 / 23 | 4 | -2 | 0 / 0 | 0 | 0 |
| full (0%) | 10m | 40 in 52 s | 1.31 | 0 (highest round 0) | - | 0 | -2 | 0 / 0 | 0 | 0 |
| full (0%) | -70s | 40 in 51 s | 1.31 | 0 (highest round 0) | - | 0 | -2 | 1 / 0 | 1 | 46 |
| full (0%) | -10m | 40 in 52 s | 1.31 | 0 (highest round 0) | - | 0 | -3 | 4 / 0 | 0 | 92 |

App hashes: v1 B2BA8D80F88A  v2 B2BA8D80F88A  v3 B2BA8D80F88A  v4 B2BA8D80F88A  full B2BA8D80F88A

### Part 2: the skewed validator holds over half the power

| Node (its share) | Its clock error | Blocks made | Mean block time by header (s) | Blocks decided after round 0 | Its precommits: commit / nil / absent | Blocks it proposed | Chain time minus real time (s) | "Too far in the future" refusals: it / the others | CONSENSUS FAILURE lines | It ends this many blocks behind |
|---|---|---|---|---|---|---|---|---|---|---|
| big (59.9%) | 0s | 40 in 51 s | 1.29 | 0 (highest round 0) | 39 / 0 / 0 | 22 | -2 | 0 / 0 | 0 | 0 |
| big (53.8%) | 30s | 40 in 53 s | 1.30 | 0 (highest round 0) | 39 / 0 / 0 | 22 | +28 | 0 / 0 | 0 | 0 |
| big (61.3%) | 50s | 40 in 51 s | 1.29 | 0 (highest round 0) | 39 / 0 / 0 | 25 | +49 | 0 / 0 | 0 | 0 |
| big (62.6%) | 90s | 3 in 105 s | 30.53 | 2 (highest round 6) | 2 / 0 / 0 | 1 | +39 | 0 / 46 | 0 | 0 |
| big (52.6%) | 10m | 0 in 105 s | - | - | - | - | -115 | 0 / 28 | 0 | 0 |
| big (43.6%) | -10m | 0 in 105 s | - | - | - | - | -116 | 14 / 0 | 0 | 0 |

App hashes: big 23FE09E7498D  a 23FE09E7498D  b 23FE09E7498D  

### Part 3: the skewed validator holds over two thirds

| Node (its share) | Its clock error | Blocks made | Mean block time by header (s) | Blocks decided after round 0 | Its precommits: commit / nil / absent | Blocks it proposed | Chain time minus real time (s) | "Too far in the future" refusals: it / the others | CONSENSUS FAILURE lines | It ends this many blocks behind |
|---|---|---|---|---|---|---|---|---|---|---|
| big (73.2%) | 0s | 40 in 42 s | 1.06 | 0 (highest round 0) | 39 / 0 / 0 | 29 | -2 | 0 / 0 | 0 | 0 |
| big (73.2%) | 30s | 40 in 42 s | 1.06 | 0 (highest round 0) | 39 / 0 / 0 | 29 | +29 | 0 / 0 | 0 | 0 |
| big (73.4%) | 90s | 40 in 82 s | 2.06 | 11 (highest round 1) | 39 / 0 / 0 | 39 | +89 | 0 / 1 | 1 | 0 |

a's log: `CONSENSUS FAILURE!!! err="+2/3 committed an invalid block: block time 2026-12-26 09:01:27.703582664 +0000 UTC is too far in the future (wall clock 2026-12-26 08`

big back on the real clock, 100 s later: big at height 336, a at height 263 (process up), chain time minus real time -2 s.
a restarted: a at height 360, big at 360.
