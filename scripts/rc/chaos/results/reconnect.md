s1 was down for 520 s. Times are seconds; lon's redial tries are counted from when s1 went down (the first 20, about 6.5 s apart, are left out).

| Arrangement | lon's redial tries after the first two minutes (s after s1 went down; a restart begins the schedule again) | lon connected again, after s1 was back (s) | lon's precommit in a commit again (s) | Times the watchdog acted |
|---|---|---|---|---|
| A: lon dials s1, defaults | 122, 129, 135, 146, 174, 257, 500 | 709 | 956 | 0 |
| B: A with persistent_peers_max_dial_period = 10s on every node | 121, 128, 134, 139, 149, 178, 261, 504 | 716 | 943 | 0 |
| C: s1 also lists lon and the others as persistent peers | none after 120 s | 3 | 96 | 0 |
| D: A with a watchdog on lon: no peers for 60 s, restart aetherd | 123, 130, 134, 141, 148, 155, 163, 170 … (62 in all) | 5 | 881 | 7 |
| E: A with a watchdog on lon: no peers for 60 s, /dial_peers (needs [rpc] unsafe = true) | 121, 128, 133, 145, 175, 257, 503 | 28 | 880 | 9 |
| F: the other validators and s1 run pex (as aether-1's public side does), lon stays private, and s1 lists lon as a persistent peer | 125, 133, 138, 147, 176, 257, 502 | 2 | 319 | 0 |
