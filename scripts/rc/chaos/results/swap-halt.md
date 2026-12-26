### 1. Rolling swap, aether-1's order

Powers: lon 35.0%  v2 21.6%  v3 20.0%  v4 23.3%.

| Node | Its share | Down for (s) | Blocks made while it was down | Longest gap between blocks around its swap (s) | Signing (or at the tip) again after start (s) |
|---|---|---|---|---|---|
| pub | - | 5.7 | 3 | 1.7 | 4.8 |
| s1 | - | 5.7 | 3 | 1.8 | 3.6 |
| s2 | - | 5.7 | 4 | 1.5 | 4.8 |
| v2 | 25.0% | 5.7 | 1 | 6.0 | 4.7 |
| v3 | 22.4% | 5.7 | 3 | 6.2 | 7.9 |
| v4 | 22.4% | 5.7 | 0 | 5.9 | 4.9 |
| lon | 31.3% | 5.7 | 1 | 5.8 | 6.8 |

Every node on v2: bf130c05 bf130c05 bf130c05 bf130c05 bf130c05 bf130c05 bf130c05 . App hashes: lon EE71780ADC72  s1 EE71780ADC72  s2 EE71780ADC72  v2 EE71780ADC72  v3 EE71780ADC72  v4 EE71780ADC72  pub EE71780ADC72  

### 2. double_sign_check_height = 10

| Validator | Its share | double_sign_check_height | Times it exited and was restarted | Blocks made in the first 90 s | Signing again after (s) |
|---|---|---|---|---|---|
| v2 | 21.6% | 0 | 0 | 4 (until it signed) | 5 |
| v2 | 21.6% | 10 | 3 | 15 (until it signed) | 34 |
| lon | 33.8% | 0 | 0 | 3 (until it signed) | 6 |
| lon | 33.8% | 10 | 12 | 0 | not in 90 s |

lon's log: `found signature from the same key height=577 idx=0 module=consensus sig=`. Set back to 0 and started: next block 2.0 s later.


### 3. halt-height

halt-height 668 on every node (set by a rolling restart). At H: lon process up (last block 668); s1 process up (last block 668); s2 process up (last block 668); v2 process up (last block 668); v3 process up (last block 668); v4 process up (last block 668); pub process up (last block 668); 

Log at the halt: `halt per configuration height 668 time 0`; CONSENSUS FAILURE lines: 7.

Powers at the halt: lon 33.8%  v2 21.0%  v3 23.9%  v4 21.3%.

| Started (in this order) | Power back | Tip 20 s later |
|---|---|---|
| pub | 0% | 668 |
| s1 | 0% | 668 |
| s2 | 0% | 668 |
| v2 | 21.0% | 668 |
| v3 | 44.9% | 668 |
| v4 | 66.2% | 668 |
| lon | 100.0% | 680 |

blocks 665-694: 30 blocks, mean 6.27 s, p95 1.73 s, longest gap 139.9 s (before 670); 0 decided after round 0 (max round 0)
  lon    commit 100.0%  nil   0.0%  absent   0.0%  (of 30 blocks seated; proposed 10)
  v2     commit 100.0%  nil   0.0%  absent   0.0%  (of 30 blocks seated; proposed 7)
  v3     commit 100.0%  nil   0.0%  absent   0.0%  (of 30 blocks seated; proposed 7)
  v4     commit 100.0%  nil   0.0%  absent   0.0%  (of 30 blocks seated; proposed 6)

App hashes: lon 9A7997F4FB5C  s1 9A7997F4FB5C  s2 9A7997F4FB5C  v2 9A7997F4FB5C  v3 9A7997F4FB5C  v4 9A7997F4FB5C  pub 9A7997F4FB5C  
