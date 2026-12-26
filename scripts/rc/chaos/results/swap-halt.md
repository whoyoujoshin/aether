### 1. Rolling swap, aether-1's order

Powers: lon 35.0%  v2 25.0%  v3 18.4%  v4 21.7%.

| Node | Its share | Down for (s) | Blocks made while it was down | Longest gap between blocks around its swap (s) | Signing (or at the tip) again after start (s) |
|---|---|---|---|---|---|
| pub | - | 5.6 | 3 | 1.7 | 5.5 |
| s1 | - | 5.6 | 3 | 1.7 | 4.8 |
| s2 | - | 5.8 | 3 | 1.8 | 5.1 |
| v2 | 21.8% | 5.7 | 3 | 5.9 | 8.4 |
| v3 | 19.1% | 5.7 | 3 | 6.1 | 7.9 |
| v4 | 15.4% | 5.8 | 3 | 4.3 | 8.3 |
| lon | 42.3% | 5.7 | 0 | 8.6 | 3.9 |

Every node on v2: bf130c05 bf130c05 bf130c05 bf130c05 bf130c05 bf130c05 bf130c05 . App hashes: lon ECA8BD674235  s1 ECA8BD674235  s2 ECA8BD674235  v2 ECA8BD674235  v3 ECA8BD674235  v4 ECA8BD674235  pub ECA8BD674235  

### 2. double_sign_check_height = 10

| Validator | Its share | double_sign_check_height | Times it exited and was restarted | Blocks made in the first 90 s | Signing again after (s) |
|---|---|---|---|---|---|
| v2 | 22.7% | 0 | 0 | 5 (until it signed) | 7 |
| v2 | 22.7% | 10 | 3 | 15 (until it signed) | 33 |
| lon | 38.9% | 0 | 0 | 3 (until it signed) | 6 |
| lon | 38.9% | 10 | 12 | 0 | not in 90 s |

lon's log: `found signature from the same key height=260 idx=0 module=consensus sig=`. Set back to 0 and started: next block 5.0 s later.


### 3. halt-height

halt-height 351 on every node (set by a rolling restart). At H: lon process up (last block 351); s1 process up (last block 351); s2 process up (last block 351); v2 process up (last block 351); v3 process up (last block 351); v4 process up (last block 351); pub process up (last block 351); 

Log at the halt: `halt per configuration height 351 time 0`; CONSENSUS FAILURE lines: 7.

| Started (in this order) | Power back | Tip 20 s later |
|---|---|---|
| pub | 0% | 351 |
| s1 | 0% | 351 |
| s2 | 0% | 351 |
| v2 | 22.7% | 351 |
| v3 | 42.1% | 351 |
| v4 | 61.2% | 351 |
| lon | 100.0% | 361 |

blocks 348-375: 28 blocks, mean 6.84 s, p95 1.72 s, longest gap 143.5 s (before 353); 1 decided after round 0 (max round 1)
  lon    commit 100.0%  nil   0.0%  absent   0.0%  (of 28 blocks seated; proposed 10)
  v2     commit 100.0%  nil   0.0%  absent   0.0%  (of 28 blocks seated; proposed 8)
  v3     commit 100.0%  nil   0.0%  absent   0.0%  (of 28 blocks seated; proposed 4)
  v4     commit  96.4%  nil   0.0%  absent   3.6%  (of 28 blocks seated; proposed 6)

App hashes: lon F87A053909E0  s1 F87A053909E0  s2 F87A053909E0  v2 F87A053909E0  v3 F87A053909E0  v4 F87A053909E0  pub F87A053909E0  
