s1 was down for 520 s. Times are seconds; lon's redial tries are counted from when s1 went down (the first 20, about 6.5 s apart, are left out).

| Arrangement | lon's redial tries after the first two minutes (s after s1 went down) | lon connected again, after s1 was back (s) | lon's precommit in a commit again (s) | Times the watchdog acted |
|---|---|---|---|---|
| A: lon dials s1, defaults | 122, 130, 134, 143, 171, 253, 499 | 708 | none | 0 |
| B: A with persistent_peers_max_dial_period = 10s on every node | 125, 129, 140, 170, 252, 496 | 706 | none | 0 |
| C: s1 also lists lon and the others as persistent peers | none after 120 s | 3 | 115 | 0 |
| D: A with a watchdog on lon: no peers for 60 s, restart aetherd | 122, 128, 135, 143, 149, 155, 160, 166, 173, 179, 187, 194, 200, 204, 212, 219, 226, 234, 242, 247, 253, 259, 264, 269, 277, 283, 290, 297, 305, 311, 316, 321, 329, 337, 347, 352, 358, 364, 370, 376, 381, 389, 395, 402, 407, 413, 416, 424, 429, 437, 442, 450, 457, 462, 468, 474, 480, 488, 493, 499, 507, 513, 519 | 7 | 920 | 7 |
| E: A with a watchdog on lon: no peers for 60 s, /dial_peers (needs [rpc] unsafe = true) | 124, 131, 137, 147, 177, 258, 503 | 26 | 904 | 9 |
