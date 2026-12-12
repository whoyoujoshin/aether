# Seat rule simulation

`x/pow/seatsim_test.go` is an epoch-stepped model of the seat rule
([SEAT-RULE.md](SEAT-RULE.md)). It calls the real `computeSeats` at every
boundary, so it can't drift from consensus. On top of that it adds:

- the 3-epoch work window;
- miners that never register a consensus key;
- downtime removals between boundaries, which happen only while the rest of
  the set holds over 2/3, since blocks have to keep coming.

It's a test file, so it never goes into `aetherd`. Its scenarios assert
what the rule activating at 396,000 does, and what the hardening behind
`SeatHardeningHeight` changes ([SEAT-RULE.md](SEAT-RULE.md#hardening-built-behind-seathardeningheight)).
The A4 and A5 fix runs the chain's own code (`computeSeats`'
`eligibleTotal`).

```bash
go test ./x/pow/ -run TestSeatSim -v
```

Work is in abstract units per epoch: only the ratios matter. Every scenario
starts from the set as it stands at activation, with each validator at the
old rule's flat 1,000,000, and four honest CPU validators with equal work.

## Results (2026-10-20, at `561fc6c`)

### A1: the documented ramp

A registered newcomer with 90% of the hash, native. Its share at each
boundary:

| Boundary | 1 | 2 | 3 | 4 | 5 | 6 | 7 |
|---|---|---|---|---|---|---|---|
| Share | 10% | 20% | 30% | **40%** | 50% | 60% | **70%** |

It passes 1/3 at the 4th boundary and 2/3 at the 7th, as SEAT-RULE.md says.
The entry limit moves at most 10% of the total power per boundary.

### A4: denominator capture (confirmed)

An honest pool merge-mines with 96.2% of the hash and never registers a key.
The attacker has 1.03% of the hash, which is 27% of the registered hash.

| Boundary | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 |
|---|---|---|---|---|---|---|---|---|
| As at 396,000 | 0% | 10% | 20% | 30% | **40%** | 50% | 60% | **70%** |
| 1% bar on eligible work only | 10% | 20% | 27.3% | 27.3% | 27.3% | 27.3% | 27.3% | 27.3% |

- **As at 396,000:** the CPU validators fall under 1%, so the attacker is the
  only one that qualifies and its target is the whole set. It can halt the
  chain from the 5th boundary and controls it from the 8th. The first
  boundary is lost while the pool's work fills the window.
- **With the fix:** the attacker holds what its registered work is worth.

### A5: freeze (confirmed)

The same pool, with no attacker. One honest validator drops out for three
minutes.

- **As at 396,000:** all 7 boundaries froze, because nobody qualified. The
  removed validator never came back, and 3 validators were left.
- **With the fix:** no boundary froze, and all 4 validators came back.

### A6: downtime amplification (confirmed)

The attacker has 30% of the work, and four honest validators have 17.5%
each. The attacker knocks one honest validator offline at a time.

- **After each removal**, the attacker's share is 36.4%, then 46.2%, then
  63.2%. The last honest validator holds over 1/3, so taking it offline
  halts the chain rather than removing it.
- **At each boundary after that**, the victims mine on and come back at the
  entry limit's pace: 56.8%, 50.5%, 44.2%, 37.9%, then 31.6%. The attacker
  is back under 1/3 at the **5th** boundary, about 12 hours later.
- **With reserved power** (a removed validator keeps its power at the next
  boundary), the attacker is back at 30% at the first boundary. That fixes
  recovery, but not the jump within the epoch.

**Sweep.** The peak share an attacker reaches against four equal honest
validators, by its share of the work:

| Work share | 20% | 21% | 25% | 30% | 33% | 34% | 40% |
|---|---|---|---|---|---|---|---|
| Peak share | 33% | 52% | 57% | 63% | 66% | **100%** | 100% |

- **Over 20%:** one removal gives the attacker halt power.
- **From 34%:** the attacker holds over twice the last honest validator's
  power. That validator then holds under 1/3 and can be removed too, so the
  attacker holds the whole set.

### A6 under the hardening

The hardening's liveness window (1,440 blocks) makes each removal take
about 68 minutes, so about two rounds fit in an epoch. Its reserved power
returns the victims at the next boundary, and its cap lets removals take
out at most 10% of the power between boundaries. The simulation looks for the
least share of the work that reaches control (over 2/3). In each round,
the attacker takes offline as many honest validators as it can while the
rest hold over 2/3.

| Control from | 4 honest validators | 10 honest validators |
|---|---|---|
| As at 396,000 (3-minute removals) | 34% | 17% |
| Window and reserve only, no cap | 34% | 34% |
| Hardened, with the 10% cap on removals per epoch | 61% | 62% |

- **The window and the reserve:** they bound the attack to one epoch and
  slow it down, but don't raise the bar. Two of four validators (33% in
  all) go offline together and blocks continue.
- **The cap** (`mayRemoveForDowntime`, built): this is what raises the bar.
- **Many small validators:** they make the attack cheaper under today's
  rule, down to 17%.

## aether-1: a large unregistered miner registers (2026-12-11)

`TestSeatSim_Aether1_UnregisteredMinerRegisters` (`x/pow/seatsim_aether1_test.go`)
starts from aether-1's set at block 129,999, read through the hosted MCP:
vencibo 68.3% of the power with 64.3% of the window's native work, the founder
1.4% with 0.66% (under the 1% bar), and two more validators sharing the rest
(split evenly here; the real split isn't public through the tools used). On
2026-12-07 one address that has never registered a consensus key
(`aether165cg8…s0ek2`) did 60.8% of the window's work. Unregistered work counts
for nothing until it registers, and from then it counts at once: the whole
window is already there. The study gives a newcomer u of all native work, keeps
everyone else in today's proportions, and calls the real `computeSeatsHeld` at
each boundary (1% bar on eligible work, 10% entry and step limit, signing-proof
hold). A boundary is 1,440 blocks, about 2.1 hours at 5.2 s blocks.

| u | newcomer's power by boundary (%) | past 1/3 | past 1/2 | past 2/3 | vencibo after 12 |
|---|---|---|---|---|---|
| 20% | 10 20 20 20 … | never | never | never | 51.7% |
| 35% | 10 20 30 35 … | 4 | never | never | 42.0% |
| 50% | 10 20 30 40 50 … | 4 | 5 | never | 32.3% |
| 60% | 10 20 30 40 50 60 … | 4 | 5 | never | 25.8% |
| 70% | 10 20 30 40 50 60 70 … | 4 | 5 | 7 | 19.3% |

What it means for aether-1:

- **Halt power in about 8 hours.** A newcomer with 35% or more of the work holds
  over a third from its fourth boundary: if its node then stops, blocks stop.
  At 60% it reaches 50% at the fifth boundary (about 10.5 hours), which is the
  AETH/USDC pool's withdraw trigger (`docs/OSMOSIS-MAINNET.md` step 9), and it
  never reaches two thirds; at 70% it does at the seventh (about 15 hours).
- **Only if its node signs.** A newcomer whose node doesn't sign is held at its
  10% entry share for as long as it doesn't (the signing proof), however much it
  mines.
- **The spread lock stays.** In every case either vencibo or the newcomer holds
  over a third, so the lock (4 validators, none over a third) doesn't lift.
- **vencibo is the counterweight.** It falls to its share of the seated work,
  but stays over a third unless the newcomer has more than about 48%.
- **The founder leaves slowly instead of at once.** With no newcomer, the moves
  fit inside the 10% limit and the founder, under the 1% bar, is out at the next
  boundary (131,039; vencibo settles at 64.8%). When a newcomer's entry uses up
  the limit, every power moves only part of the way, so the founder decays over
  several boundaries instead.

## Not modeled yet

These come from Grok's plan:

- the merged-mining track's own retarget and slots (A2, A3);
- timing games (A8);
- economics (A9, A10);
- the cost in dollars of each attack;
- natural downtime, such as peer-1's VPN drop-outs and the seed running out
  of memory, fed in from the live testnet after 396,000.

## A power cap: would it have prevented the halt at 134,248? (2026-12-12)

aether-1 stopped at 134,248 when vencibo's validator (40.8% of the power)
went offline: the four left held 59.2%, short of the two-thirds CometBFT
needs. Nothing in the chain can change the next block's validator set
once it has stopped, so the only in-protocol prevention is to keep any
validator from holding a third in the first place: a cap. The seat rule
left one out on purpose (a cap hands an honest miner's excess to
everyone else, an attacker included). `x/pow/seatsim_cap_test.go`
measures that trade against aether-1's work at the halt, in steady state
(power share = work share, which the seat rule converges to).

| | 5EE0AB22 (76.2% of the work) | vencibo (14.9%) | cryptogemfunds (5.0%) | founder (3.3%) | onenov (0.7%) | fewest validators that halt it |
|---|---|---|---|---|---|---|
| no cap (today) | 76.1% | 14.9% | 5.0% | 3.3% | 0.7% | 1 |
| cap 30% | 30.0% | 30.0% | 22.2% | 14.7% | 3.1% | 2 |
| cap 30%, at most 2x work | 52.2% | 29.8% | 10.0% | 6.6% | 1.4% | 1 |
| cap 30%, at most 3x work | 36.5% | 36.5% | 15.0% | 9.9% | 2.1% | 1 |
| cap 25% | 25.0% | 25.0% | 25.0% | 20.6% | 4.4% | 2 |

The least share of the work an attacker needs (split into up to 8
validators) against today's honest mix:

| | to stop the chain (1/3) | to control it (2/3) |
|---|---|---|
| no cap (today) | 33.4% | 66.7% |
| cap 30% | 17.9% | 66.7% |
| cap 25% | 15.3% | 65.7% |

What it shows:

- **A cap does stop one honest node from halting the chain**, but only by
  handing small validators several times their work: at 30%,
  cryptogemfunds would hold 22% of the power on 5% of the work.
- **It halves the cost of stopping the chain on purpose.** An attacker
  splits into validators the cap doesn't bind and collects the big
  miners' excess: 17.9% of the work buys halt power, against 33.4% now.
  The cost of control doesn't change.
- **Bounding the gift doesn't help with today's spread.** Limit each
  validator to 2x or 3x its work share and there isn't enough room below
  the cap for the excess, so the cap gives way and one validator still
  holds over a third.
- A cap starts to cost little only once several validators each do a
  sizeable share of the work (four at 15–30% each, say): then little
  excess moves and nobody is boosted far past its work. With aether-1's
  current spread, one dominant miner and three small ones, every cap
  either fails or makes a deliberate halt cheap.

So no cap now. What prevents halts with today's spread is outside the
rule: more independent validators (docs/VALIDATE.md), operators told the
moment their node stops signing, and, when it happens anyway, the halt
recovery kit (docs/HALT-RECOVERY.md). Worth revisiting once four or more
validators each hold a sizeable share of the work.
