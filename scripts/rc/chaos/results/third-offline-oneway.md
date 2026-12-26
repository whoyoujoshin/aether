
**1. Under the cap (d), miner still mining.** d stopped at height 1158 holding 7.7%; powers then: b 30.8%  big 38.3%  c 23.2%  d 7.7%.

```
boundary 06:22:20 height 1201: b 30.6%  big 43.2%  c 18.6%  d 7.7%
boundary 06:23:20 height 1264: b 29.6%  big 35.9%  c 28.6%  d 6.0%
boundary 06:24:10 height 1322: b 29.4%  big 41.1%  c 23.6%  d 6.0%
boundary 06:25:04 height 1381: b 25.2%  big 49.6%  c 25.1%  d 0.2%
boundary 06:25:39 height 1444: b 26.6%  big 58.2%  c 15.2%  d 0.1%
boundary 06:26:14 height 1503: b 25.0%  big 62.4%  c 12.6%
boundary 06:26:49 height 1563: b 29.3%  big 56.1%  c 8.9%  d 5.7%
boundary 06:28:27 height 1683: b 37.3%  big 43.5%  c 13.5%  d 5.7%
boundary 06:30:10 height 1804: b 25.2%  big 44.0%  c 25.1%  d 5.7%
boundary 06:31:52 height 1924: b 35.9%  big 32.2%  c 31.9%  d 0.1%
boundary 06:33:00 height 2041: b 39.9%  big 34.9%  c 25.1%
```

blocks 1160-2060: 901 blocks, mean 0.77 s, p95 0.72 s, longest gap 5.1 s (before 1359); 35 decided after round 0 (max round 1)
  b      commit 100.0%  nil   0.0%  absent   0.0%  (of 901 blocks seated; proposed 294)
  big    commit  99.8%  nil   0.2%  absent   0.0%  (of 901 blocks seated; proposed 420)
  c      commit  99.1%  nil   0.7%  absent   0.2%  (of 901 blocks seated; proposed 187)
  d      commit   0.0%  nil   0.0%  absent 100.0%  (of 730 blocks seated; proposed 0)

Removals logged: miner=aether1jfymuc45jkkpe97c6zg3yzx0hqzr0snhac2tclf7mcnzr4pq994suzvtpw
d started again: its precommit was in the commit of block 2791, 556 s later; powers b 28.6%  big 39.4%  c 28.4%  d 3.6%.

**2. Over the cap, under a third (c), miner still mining.** c stopped at height 2920 holding 24.2%; powers then: b 31.1%  big 31.1%  c 24.2%  d 13.6%.

```
boundary 06:44:22 height 2941: b 31.1%  big 31.1%  c 24.1%  d 13.8%
boundary 06:46:03 height 3001: b 22.8%  big 40.4%  c 24.1%  d 12.7%
boundary 06:47:45 height 3061: b 24.1%  big 38.9%  c 24.1%  d 12.9%
boundary 06:49:30 height 3121: b 26.7%  big 36.7%  c 23.9%  d 12.7%
boundary 06:51:10 height 3183: b 28.8%  big 35.6%  c 23.3%  d 12.4%
boundary 06:52:49 height 3241: b 30.9%  big 35.0%  c 23.3%  d 10.8%
boundary 06:54:31 height 3304: b 30.3%  big 39.3%  c 21.3%  d 9.1%
boundary 06:57:28 height 3423: b 29.6%  big 44.5%  c 14.8%  d 11.1%
boundary 06:59:59 height 3544: b 31.1%  big 39.5%  c 14.8%  d 14.6%
boundary 07:02:23 height 3662: b 33.4%  big 36.0%  c 13.9%  d 16.6%
```

blocks 2922-3760: 839 blocks, mean 1.47 s, p95 5.01 s, longest gap 5.2 s (before 3163); 164 decided after round 0 (max round 1)
  b      commit 100.0%  nil   0.0%  absent   0.0%  (of 839 blocks seated; proposed 308)
  big    commit 100.0%  nil   0.0%  absent   0.0%  (of 839 blocks seated; proposed 406)
  c      commit   0.0%  nil   0.0%  absent 100.0%  (of 839 blocks seated; proposed 0)
  d      commit  99.5%  nil   0.5%  absent   0.0%  (of 839 blocks seated; proposed 125)

Removals logged: miner=aether1jfymuc45jkkpe97c6zg3yzx0hqzr0snhac2tclf7mcnzr4pq994suzvtpw

**3. c's miner stops as well** at height 3761.
```
boundary 07:04:48 height 3782: b 28.0%  big 44.1%  c 13.9%  d 14.0%
boundary 07:06:02 height 3842: b 30.7%  big 41.1%  c 13.9%  d 14.3%
boundary 07:07:12 height 3901: b 34.8%  big 44.1%  c 7.1%  d 14.0%
boundary 07:07:49 height 3961: b 40.0%  big 46.6%  d 13.3%
boundary 07:08:26 height 4022: b 39.1%  big 47.9%  d 13.0%
boundary 07:09:04 height 4083: b 36.9%  big 42.1%  d 20.9%
```
c and its miner started again; powers b 42.8%  big 44.5%  c 4.5%  d 8.1%.

**4. Over a third (big, 44.5%).** Stopped at height 5570 for 120 s: 1 block(s) made while it was down. Started again: the next block came 3.0 s later.

blocks 5572-5592: 21 blocks, mean 6.79 s, p95 0.78 s, longest gap 123.6 s (before 5573); 0 decided after round 0 (max round 0)
  b      commit 100.0%  nil   0.0%  absent   0.0%  (of 21 blocks seated; proposed 9)
  big    commit 100.0%  nil   0.0%  absent   0.0%  (of 21 blocks seated; proposed 9)
  c      commit  61.9%  nil  38.1%  absent   0.0%  (of 21 blocks seated; proposed 1)
  d      commit 100.0%  nil   0.0%  absent   0.0%  (of 21 blocks seated; proposed 2)

App hashes: big 75FCCD003072  b 75FCCD003072  c 75FCCD003072  d 75FCCD003072  
