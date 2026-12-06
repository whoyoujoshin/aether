# Aether: Work-Weighted Validator Seats and Post-Quantum Accounts

**Version 2.0** · 6 December 2026 · parameters as of `aether-1` block 12,240

*This paper replaces the version 1 whitepaper, which described the retired testnet's equal-power Top-K rule. If code and paper diverge, the code and `mainnet/genesis.json` govern.*

## Abstract

Aether is a permissionless blockchain in which validator voting power in a Byzantine fault tolerant (BFT) consensus is earned by proof of work rather than bonded stake. It couples a CometBFT state machine \[3\] with a *seat rule*: at each epoch boundary, voting power is set in proportion to the work each miner contributed over a three-epoch window, subject to an eligibility bar, a cap on how much power may move per epoch, and, since block 12,240 of the mainnet, a requirement that a validator prove it signs before its share may grow. Account transactions are authorized exclusively by ML-DSA-44 (FIPS 204) \[11\] signatures from genesis, with in-place key rotation under a delay and guardian recovery.

We give the system and threat model, specify the seat rule formally, and analyze its halt and control thresholds. Simulation against the production code shows that, with the hardening rules, an adversary needs roughly 61% of sustained work to control a four-validator set, against 34% without them. We identify and close a liveness attack, found on launch day, in which a miner that never runs a node could halt the chain permanently with one registration. We also describe the monetary policy, a governance design that withholds treasury and parameter powers until the validator set has spread, an inflow cap for bridged assets, and an idempotent settlement rule for machine-to-machine payments.

The mainnet, `aether-1`, launched on 5 December 2026 with a single genesis validator. Consensus keys remain ed25519, so the chain's quantum resistance is limited to accounts; Section 12 discusses this and the other open problems.

## 1 Introduction

Nakamoto consensus \[1\] admits anyone with computation but finalizes blocks only probabilistically. Classical BFT protocols \[2, 3\] finalize in one round trip but presume a known membership, which permissionless systems usually supply through bonded stake. Bonded stake ties influence to existing holdings, and on a new chain with no distribution it reduces to whoever held the genesis allocation. A line of work, from ByzCoin \[5\] and Hybrid Consensus \[6\] to Solida \[7\], instead elects BFT committees by proof of work. Aether takes that approach on a production Cosmos SDK stack, with three design commitments.

First, **influence follows work, not capital.** There is no staking module, no premine and no sale. Every coin is minted to a miner, and voting power is a function of recent work alone.

Second, **the set changes slowly and only toward nodes that participate.** A committee drawn naively from work is fragile: a burst of hash, a pool that registers no node, or a miner that never signs can each halt or capture it. The seat rule bounds how fast power moves and, since the signing-proof upgrade, lets power grow only for validators that demonstrably sign.

Third, **every account is post-quantum from genesis.** Retrofitting post-quantum signatures to a chain whose addresses commit to elliptic-curve keys requires a migration that users who have lost keys or attention never complete \[19\]. Aether accepts only ML-DSA-44 for account transactions and lets an account replace its key without changing its address.

### Contributions

- A seat rule that maps windowed proof of work to BFT voting power, with an eligibility bar, a per-epoch movement limit and no per-validator cap (Section 5).
- An analysis of halt and control thresholds under that rule, including three attacks found by simulation against the production code and the hardening that closes them (Section 6).
- A *signing-proof* condition that closes a permanent-halt attack by non-participating miners, deployed on the live mainnet within a day of its discovery (Sections 5.5 and 11).
- A governance *spread lock* that withholds treasury and parameter powers while voting power is concentrated (Section 8), and an inflow cap for bridged assets that fails closed (Section 9).
- An idempotent settlement rule for the x402 payment protocol on Cosmos chains (Section 10).

Section 2 fixes the model. Sections 3 to 10 describe the protocol. Section 11 reports the testnet, review and launch. Section 12 lists what remains open, and Section 13 places the work among related systems.

## 2 System and threat model

### 2.1 Participants

- **Accounts** hold balances and sign transactions with ML-DSA-44 keys.
- **Miners** search for nonces over a 128-byte header and submit valid proofs in ordinary transactions (`MsgSubmitPoW`). A miner is identified by its account address.
- **Validators** run CometBFT nodes. A miner becomes eligible for a seat by registering an ed25519 consensus key to its address (`MsgRegisterValidatorPubkey`), with proof of possession. A key stays bound to the first miner that registers it.
- **Merged-mining pools** submit auxiliary proofs of work (AuxPoW) produced while mining a scrypt parent chain such as Litecoin.

Time is divided into blocks of about 5.7 seconds and *epochs* of 1,440 blocks (about 2.3 hours). The validator set and its voting powers change only at epoch boundaries, except for downtime removals (Section 5.4).

### 2.2 Network and adversary

We assume CometBFT's partially synchronous network \[3\]: messages between honest nodes arrive within an unknown bound after an unknown global stabilization time. The adversary controls a fraction α of the scrypt hash rate offered to Aether, may create any number of accounts and consensus keys (Sybil identities \[9\]), may choose when to mine and when to withhold, and may run or decline to run validator nodes. It cannot forge ML-DSA-44 or ed25519 signatures, nor invert scrypt or SHA-256 faster than generic attacks allow.

Voting power, not identity count, is what matters. Let *P* be the total power and *B* the power of Byzantine validators. CometBFT is safe while *B* < *P*/3 and live while honest online power exceeds 2*P*/3. We therefore name two thresholds for an adversary of work share α:

- **Halt threshold:** the least α at which the adversary can reach *P*/3 of the power and stop finalization by withholding votes.
- **Control threshold:** the least α at which it can reach 2*P*/3 and finalize blocks alone.

### 2.3 Security goals

1. **Safety and liveness** of the replicated state machine under the bounds above.
2. **Proportionality:** in steady state, an honest miner's voting power approaches its share of eligible work, and no strategy yields more power than the work it pays for.
3. **Issuance integrity:** new coins enter only as block rewards on the published schedule, whatever the hash rate.
4. **Account security** against an adversary with a cryptographically relevant quantum computer, for account keys.

Goal 4 explicitly excludes consensus keys, which are ed25519 (Section 12).

## 3 Accounts

### 3.1 Mandatory ML-DSA-44

Every account transaction must be signed with ML-DSA-44, the NIST security-category-2 parameter set of the Module-Lattice Digital Signature Algorithm standardized in FIPS 204 \[11, 12\]. An ante-handler decorator rejects any signer whose public key is of another type, including the secp256k1 and ed25519 types the SDK still registers. There is no classical fallback and no opt-in: the rule has held from block 1.

The cost is size. An ML-DSA-44 public key is 1,312 bytes and a signature 2,420 bytes, against 33 and 64 for secp256k1. Addresses are 32-byte hashes of the public key in the style of Cosmos ADR-028 \[20\], so an address reveals nothing about the key until its first transaction. Shor's algorithm \[13\] does not apply to the module lattice problems underlying ML-DSA, and Grover's \[14\] gives at most a square-root speedup against the hashes.

A mnemonic backs up exactly one key. There is no hierarchical deterministic derivation of many accounts from one seed, because no standardized derivation exists for ML-DSA.

### 3.2 Key rotation and recovery

An address binds an account's identity, not its key. The account stores its current ML-DSA key, and the ante chain accepts a signer whose own address differs from the account's only when that signer's key is the stored one.

- **Rotation.** `MsgRotateKey`, signed by the current key, schedules a new key that takes effect after 15,300 blocks (about one day). The new key must prove possession by signing the rotation.
- **Recovery.** An optional recovery set of *M* of *N* guardians (*N* ≤ 10), also installed with a delay, can replace the key immediately, cancel a scheduled change, or replace the set itself.
- **Watchtowers.** Up to three cancel-only keys may sit beside the guardians. One watchtower can cancel a change the current key scheduled, and nothing else; it cannot block a change that removes it, so a hostile watchtower can never trap an owner.
- **Two nonces** separate the current key's operations from the guardians', so a thief holding the key cannot invalidate signatures the guardians have already collected.

The delay turns key theft from an instant loss into a race the owner can win: a thief's rotation is visible on chain for a day, during which the guardians or a watchtower can cancel it.

### 3.3 Key generations

A rotation is only a remedy if it also revokes what the stolen key authorized. Each account carries a key generation. A rotation or recovery advances it, and every authenticator, authz grant and fee allowance made under an earlier generation stops working. This closed a critical vulnerability reported during the testnet bug hunt (Section 11.3), in which a thief could keep spending through a grant made before the owner rotated. Session keys are separately capped: what a session key may spend is measured as the change in the account's bank balance per message, and a session key can never run or register a message that delegates authority.

## 4 Proof of work

Aether runs two proof-of-work tracks, native and merged, with separate difficulties and one shared emission. Neither track produces blocks: CometBFT validators do. Work is a ledger entry, accepted as a transaction, that earns a reward and, on the native track, seat weight.

### 4.1 The native track

A native proof is a 128-byte header: height, timestamp, previous block hash, a 32-byte reserved field, nonce and difficulty as 8-byte little-endian integers or 32-byte strings, followed by the miner's 32-byte address. Its hash is scrypt \[10\] with Litecoin's parameters (*N* = 1024, *r* = 1, *p* = 1). A proof with difficulty *D* is valid when its hash, read as an integer, is below 2^256 / *D*, so *D* is the expected number of hashes per valid proof. We use *D* as the unit of work throughout.

Two properties follow from the header. Because the miner's address is hashed, a proof cannot be stolen and resubmitted by another account. Because the header is 128 bytes rather than Litecoin's 80, scrypt ASICs built for the Litecoin header cannot compute native proofs; native work is done on general-purpose CPUs. Each block accepts at most one native proof, and an accepted header's hash is recorded so it cannot be replayed.

### 4.2 Difficulty retargeting

Difficulty follows the relative form of ASERT \[15\], the controller Bitcoin Cash has used since 2020. After an accepted proof, with *t* the time elapsed since the previous one, the target interval *T* = 60 s and half-life *h* = 1,800 s:

```math
D_{n+1} = D_n \cdot 2^{(T - t)/h}
```

If half the hash rate leaves, difficulty halves in about an hour of block time. Block time is CometBFT's power-weighted median of validator timestamps, so a single miner cannot manipulate it. Difficulty is clamped to a minimum of 1,024. The stored maximum of 10^8 held one proof a minute only up to about 1.67 MH/s; on the mainnet's first day native hash passed that, and since block 9,000 the native track is clamped only at 2^62 (Section 11.4).

### 4.3 Merged mining

A pool mining a scrypt parent chain can commit an Aether block reference in its coinbase, under AuxPoW chain identifier 17776, and submit the parent header with a Merkle branch as an auxiliary proof \[16\]. The AuxPoW track has its own difficulty, retargeted only on AuxPoW submissions toward the same 60-second target, and its own slot of one proof per block.

The two tracks share one emission. While both are active, a native proof earns 75% of the scheduled reward and a merged proof 25%, so together they earn exactly one reward; a track mining alone earns all of it. A track counts as active for five target intervals after its last accepted proof.

Merged work earns rewards but, on `aether-1`, seats no one. Parent-chain hash rate is several orders of magnitude larger than any native miner's, and is controlled by a handful of pools that have made no commitment to run Aether validators. Letting it buy seats would hand consensus to those pools. A later upgrade may admit merged work to the seat rule once at least two independent pools run validators.

## 5 From work to seats

At the end of each epoch the seat rule computes the next validator set and its voting powers from recent work. It runs inside the state machine, so every node computes the same set from the same ledger, and CometBFT applies it two blocks later.

![Figure 1: the seat rule at each epoch boundary](media/whitepaper/fig1-seat-rule.png)

*Figure 1 · the seat rule at each epoch boundary, x/pow/seats.go and signing_proof.go*

Figure 1 traces one boundary: work becomes candidates, candidates become targets, and two brakes, the movement limit and signing proof, decide how far each power may actually move.

### 5.1 Seat work

Every accepted proof credits its difficulty *D* to the miner's address in the current epoch. On `aether-1` only native proofs count (Section 4.3). For the boundary that ends epoch *e*, an address *a* has window work

```math
w_a = \sum_{j = e-2}^{e} \; \sum_{\text{proofs of } a \text{ in epoch } j} D
```

A three-epoch window (about seven hours) smooths the variance of individual finds and denies power to a burst that does not last.

### 5.2 Eligibility and selection

An address is *eligible* if it has registered a consensus key and is not banned for equivocation. Let *E* be the eligible addresses and Ω = Σ\_{a∈E} w\_a their total work. An address *qualifies* if it is eligible and

```math
w_a \ge 0.01 \, \Omega
```

The qualified addresses are sorted by window work, ties broken by address bytes, and the first *K* = 21 are seated. Measuring the bar against eligible work alone matters: if unregistered merged work counted toward Ω, a large pool with no node could push every honest validator below the bar (Section 6.2).

### 5.3 Proportional power with a movement limit

Let *S* = 10^8 be the power scale and *Q* the seated set. Each seated address has a target power in proportion to its work:

```math
\tau_a = S \cdot \frac{w_a}{\sum_{b \in Q} w_b}
```

Let *c\_a* be each current validator's power rescaled to *S*, and *G* = Σ max(0, τ\_a − c\_a) the total gain the targets ask for. With the entry limit *L* = 0.1 *S*, the new power is

```math
f_a = \begin{cases} \tau_a & G \le L \\ c_a + \dfrac{L}{G}\,(\tau_a - c_a) & G > L \end{cases}
```

Each power moves the same fraction *L*/*G* of the way toward its target, so at most 10% of the total changes hands per epoch and no power goes negative. From zero, a newcomer needs four boundaries to pass one third and seven to pass two thirds.

There is deliberately no per-validator cap. A cap would hand an honest miner's excess work to whoever stood next in line, and Sybil identities are free; the cap would reward splitting, not prevent concentration. Concentration is instead bounded by the movement limit and made visible by alerts (Section 11).

### 5.4 Downtime

Each validator's signatures are tracked over a liveness window of 1,440 blocks. A validator that misses more than half is removed from the set immediately, but removals between two boundaries may take out at most 10% of the power in total; a validator past that cap stays until the boundary. A removal can only happen while blocks are being made, so keeping a validator never halts the chain; it only slows the rounds that validator would propose. A removed validator whose miner keeps adding work regains its previous power at the next boundary, outside the entry limit (the *downtime reserve*), so a restart or a short network outage does not cost an honest validator its seat.

### 5.5 Signing proof

The downtime reserve rewards a miner that keeps mining while offline. Combined with the removal cap, it let a miner that never runs a node climb past one third of the power (Section 6.3). Since block 12,240 of `aether-1`, each block counts itself and each signature in its last commit, per epoch and per miner. At a boundary, a validator in the outgoing set that signed fewer than 90% of the epoch's counted blocks is *held*: its new power may not exceed its current power. What the rule would have moved to it is shared among the others in proportion to their new power, so its share cannot creep up as theirs fall either.

The proof counts signatures rather than misses. The liveness record treats blocks a validator never saw as signed and is cleared on removal, so a validator that never signed would look clean there. New validators still enter through the entry limit; 10% cannot halt anything, and a non-signer at 10% remains removable. Seats still follow work, but they now also require a node that signs.

## 6 Security analysis

### 6.1 Steady state and speed

In steady state, with every miner registered and signing, the target power of an address is its share of seated work, so an adversary with sustained work share α converges to power α. The halt and control thresholds of Section 2.2 are then one third and two thirds of eligible work, the same bounds a stake-weighted BFT chain has in stake. What the seat rule adds is speed: power moves at most 10% of the total per epoch, so an adversary starting from zero needs four boundaries (about nine hours) to reach a halting share and seven (about sixteen hours) to reach control, during which its work is public on chain and alerts fire (Section 11.2).

The rule that preceded it was much weaker. It seated every registered address with one accepted proof, up to 21, at equal power. With four honest miners, nine accounts holding about 6% of one epoch's native hash would have held over two thirds of the set, and three would have halted it.

### 6.2 Attacks found by simulation

We simulated the rule by driving the production function (`computeSeats`) through sequences of boundaries with honest miners, adversaries and pools, and found three weaknesses in the first version \[21\].

- **A4, bar inflation.** Unregistered merged work counted toward the 1% bar's denominator. With a pool contributing 96% of the work and registering no node, every honest validator fell below the bar, and an adversary with 1% of the hash could halt the chain at the fifth boundary and control it at the eighth.
- **A5, frozen set.** The same pool with no adversary left nobody new able to qualify, so a validator removed for downtime could never return.
- **A6, removal amplification.** A downtime removal (then 31 of 60 blocks missed) immediately raised every remaining validator's share. An adversary able to knock honest validators offline briefly gained halt power with just over 20% of the work, and took the whole set with 34%.

The hardening release fixed all three: the bar is measured on eligible work only (A4, A5); the liveness window became 1,440 blocks, so a removal takes about 68 minutes offline instead of three; a removed validator that keeps mining regains its power (the downtime reserve); and removals between boundaries are capped at 10% of the power (A6). With these, A6's control threshold rises to about 61% of the work with four validators and 62% with ten. The window and reserve alone leave it at 34%; the removal cap provides most of the gain.

### 6.3 The non-signer halt

The reserve and the removal cap together opened a new attack, found on the first day of the mainnet. Consider a miner with most of the native work that registers a consensus key but never runs a node.

1. At the next boundary it enters at the entry limit, 10% of the power.
2. It signs nothing, so within the epoch it is removed for downtime; at 10% it is within the removal cap.
3. Its miner kept mining, so at the next boundary the reserve restores its 10%, and the movement limit adds another 10 points toward its target.
4. At 20% it is past the removal cap and can no longer be removed. It gains 10 points at each boundary: 30%, then 40%.
5. Past one third, the remaining validators cannot finalize. With no blocks there is no liveness removal and no boundary, so the chain never recovers without coordinated manual intervention.

One transaction and no infrastructure would have halted `aether-1` permanently. On launch day one outside miner held about 99% of native work, so the attack was a registration away. Signing proof (Section 5.5) removes it: a validator that signs less than 90% of an epoch's blocks cannot gain share, so a non-signer stays at its 10% entry share however long it mines. A miner that runs a node and signs gains power exactly as before; the two trajectories are identical whenever every validator signs (`TestSigningProof_ASignerGrowsAsBefore`).

![Figure 2: a non-signing miner's share of power with and without signing proof](media/whitepaper/fig2-non-signer.png)

*Figure 2 · computeSeatsHeld in x/pow/seats.go, one founder validator against a miner with 99.9% of the work*

Figure 2 replays the attack through the production seat function. Without signing proof the non-signer gains ten points at every boundary; with it, its share never leaves the entry limit.

### 6.4 What no seat rule removes

Any validator holding more than one third of the power halts the chain by going offline. This is inherent to BFT consensus and applies to the founder's validator today. The removal cap makes the trade explicit: past 10% a validator is not removed for downtime, so its outage slows blocks rather than ejecting it, and above one third its outage stops them.

## 7 Monetary policy and fees

### 7.1 Issuance

There is no premine and no sale; genesis allocates nothing, and every coin is minted as a reward for an accepted proof. The reward starts at 5 AETH, keeps 66% of its value each year for eight years, and then stays at a permanent tail of 0.20 AETH. Writing *y* for whole years elapsed:

```math
R(y) = \begin{cases} 5 \cdot 0.66^{\,y} \ \text{AETH} & 0 \le y < 8 \\ 0.20 \ \text{AETH} & y \ge 8 \end{cases}
```

On `aether-1` a year is 365.25 days of *block time* since the genesis time, not a count of blocks. An earlier version counted 525,960 blocks a year, which assumed one-minute blocks; at the real 5.7-second blocks the eight-year schedule would have run in about nine months. Block time is consensus data, the power-weighted median of validator timestamps, so all nodes agree on the year and moving it requires a third of the power.

Because the two proof-of-work tracks retarget toward one proof a minute and share one reward between them (Section 4.3), issuance is about one reward a minute regardless of hash rate. Over the first eight years that is about 7.46 million AETH, after which the tail adds about 105,000 AETH a year, an inflation rate that falls below 1.5% and continues to decline. All arithmetic uses fixed-point decimals, never floating point, so every node computes identical rewards.

![Figure 3: cumulative AETH issuance by year](media/whitepaper/fig3-supply.png)

*Figure 3 · the schedule in x/pow/types.go and reward_schedule.go, at the 60-second target of one reward a minute*

Figure 3 assumes issuance at the retarget's target; actual issuance runs below it whenever hash rate falls faster than difficulty follows, and it can never run far above it once difficulty is uncapped.

### 7.2 Distribution of each reward

Each reward is split 85% to the miner, 13% to the active validators in equal parts, and 2% to the treasury. When no validator is active, the 13% goes to the treasury too. An active validator's own mining rewards first fill an escrow up to a bond floor of 1,000 AETH; rewards beyond the floor are paid out, so a seated pool can pay its miners. The escrow unlocks 43,200 blocks (about three days) after the validator leaves the set, which outlasts the 48-hour window in which evidence of equivocation is accepted. An equivocating validator is banned permanently and its escrow is burned.

### 7.3 Fees

The minimum gas price is 0.0001 uaeth per unit of gas (0.0005 in the bridged USDC voucher once a USDC path is listed). A typical transfer uses about 160,000 to 215,000 gas, so it costs about 20 uaeth (0.00002 AETH). All fees, in every denomination, move to the treasury at the end of each block; there is no burning and no proposer reward. Validators order their mempool by fee per gas as a multiple of the minimum, so users can pay a tip for priority. A lone native proof needs no fee at all and is ordered first, so a new miner whose account holds nothing can still submit its first proof.

## 8 Governance and the spread lock

### 8.1 Voting by power and tenure

Governance controls two things: spends from the treasury, in any denomination it holds, and a small set of module parameters. Anyone may propose with a 25 AETH deposit; a proposal has 14 days to gather its deposit and 7 days of voting. Only active validators vote, and a vote weighs

```math
\text{weight}_v = \text{power}_v \cdot \min\!\left(1, \frac{\text{continuous tenure}_v}{30 \text{ days}}\right)
```

read when the votes are counted. Quorum is 60% of the active set's total weight, and nothing passes at zero weight. A proposal passes with two thirds of the non-abstaining weight and fails if one third of it vetoes. The tenure factor means that power acquired quickly cannot also vote immediately: a validator that has just reached a majority of power has close to no governance weight for a month.

An earlier rule counted heads: quorum was 60% of active validators by number. A batch of freshly seated validators with almost no power could then pass a treasury spend. This was reported during the testnet bug hunt and replaced by the weighted rule above (Section 11.3). A passed proposal's messages execute with panic recovery, so a malformed proposal fails alone instead of halting the chain.

### 8.2 The spread lock

A chain that launches with one validator gives that validator every governance power. On fresh chains the *spread lock* withholds those powers until the set has spread: treasury spends, inflow-cap changes and every parameter change are refused, at submission and again at execution, until at least four validators are active and none holds more than a third of the power. The condition is code, not a parameter, so governance cannot vote it away.

Two reviews before launch found five ways around the first version, each through a route by which governance's authority could reach a key it did not control:

1. an authz grant from the governance account;
2. an authenticator installed on the governance account;
3. the same addresses spelled in upper-case bech32, which passed a string comparison;
4. an escrow paid from the governance account, a message type missing from the held list;
5. a parameter change lowering the top-*K* size below four, after which the lock could never lift.

The fixes compare decoded address bytes, refuse any proposal that hands governance's authority to anyone (code 14), refuse every parameter change while the lock holds, forbid a top-*K* below four on fresh chains, and make the inflow-cap module check the lock itself. The genesis builder refuses any genesis carrying authz grants, fee allowances or account-authentication state, since genesis never passes through the proposal checks.

The lock has a cost the mainnet's first day made concrete. While it holds, governance cannot fix a parameter, so both day-one corrections (Section 11.4) had to ship as binary upgrades activated by height.

## 9 Interoperability

Aether speaks IBC \[17\] through ibc-go v8, with ICS-20 token transfer and interchain accounts. On the testnet it ran channels to the Osmosis and Injective testnets for eight weeks, including an AETH/OSMO liquidity pool and a swap-and-return contract on Osmosis. Relaying onto Aether is done inside the validators (*Helicase*): the proposer reads the counterparty's headers and packets and includes the client updates and receipts in its own proposal, so no external relayer is needed in that direction. On `aether-1` no channel is open yet.

### 9.1 The inflow cap

A bridge is only as safe as the weakest chain it trusts. An exploit on a counterparty can mint unlimited vouchers there and send them over, and a young chain's liquidity is easily drained by them. Aether therefore caps what may arrive. An *inflow cap* middleware sits outermost on the transfer route and holds an allowlist of entries (channel, denomination as the counterparty sends it, cap). An incoming voucher passes only if its channel and denomination are listed and the voucher's supply on Aether plus its in-flight amount stays within the cap; otherwise the packet is acknowledged with an error and the sender is refunded on its own chain. Native tokens returning home are never capped. An empty list closes every path, and `aether-1` starts with an empty list; the first planned entry is Circle's USDC from Injective with a chain-wide cap of 5,000 USDC.

### 9.2 Two holes and a backstop

An internal red-team review found two holes in the first version. First, a voucher sent back out is burned at once and re-minted if the send fails or times out. A user could refill to the cap while a burn was outstanding and then collect the refund on top, ending at two or three times the cap. The transfer keeper now sends through a wrapper that records each burned send, the cap counts supply plus in flight, and the record is released when the packet settles. Second, adding an amount to a supply near 2^256 panicked before an acknowledgement could be written; the check is now that the amount does not exceed the remaining room.

After comparing with the rate limiters of Osmosis, Stride and ibc-go, we added a backstop: settling a recorded send may never leave more of its voucher, supply plus in flight, than there was before. A correct refund re-mints exactly what was burned, so the backstop only ever stops a refund path that mints more, such as the timeout re-entrancy ibc-go fixed in 2024.

On the testnet, an over-cap transfer of 88 USDC against 87 of room was refused with nothing minted, and the error acknowledgement returned the funds from the counterparty's escrow to the sender.

## 10 Machine payments

Aether is designed to be paid by software agents as well as people. Two Model Context Protocol servers expose it to language-model agents: a read-only one that holds no key, and a wallet whose key stays on the user's machine in an encrypted keyring, with per-payment and daily spending caps, optional human approval and signed spending mandates.

### 10.1 The x402 exact scheme on Cosmos

x402 \[18\] revives HTTP status 402: a server answers an unpaid request with payment requirements, and the client retries with a signed payment. We specified the `exact` scheme for Cosmos SDK chains (submitted upstream as x402#3788). The client signs an ordinary bank transfer for the exact amount to the payee and sends the signed transaction, not a broadcast. A facilitator verifies it, broadcasts it, and the server serves the resource only once the transfer is in a committed block.

The hard part is exclusivity. A signed transaction is valid once, but a facilitator's check that it would pass (`CheckTx` returning success) is a property of one node's mempool, not of the network. Two facilitators, or two instances of one, can each see success for the same transaction and each serve a resource for it. The revised specification therefore requires a **settlement claim**: before broadcasting, the settling party atomically creates a claim on (network, transaction hash) in a store shared by every instance that can settle for the same payee, and the claim survives restarts. The claim records a settlement identifier chosen by the resource server for each paid request, and a digest of the requirements. Settlement looks the claim up first:

1. no claim: verify the payment, then create the claim and broadcast;
2. a claim with the same identifier: reconcile against the chain (query the transaction; rebroadcast the same bytes while it can still be included) without verifying again, since verification would now reject an included transaction;
3. a claim with any other identifier: refuse, in every state, including while the outcome is unknown.

Settling one payee through facilitators that do not share the claim store is forbidden. A conformance suite requires the two-instance, two-node concurrent case (exactly one success), crash and retry before and after inclusion, and durability across restarts. Aether's own facilitator and paywalls do not yet implement the shared store; none run on `aether-1` today.

### 10.2 Lessons from the testnet

Three reports during the bug hunt concerned payments. A memo that carried the invoice itself was a bearer token, which anyone watching the chain could present first; the memo is now the invoice's SHA-256. Two paywalls with one payee and one price both served a single payment, the problem the settlement claim now addresses in general. A prepaid deposit was credited at every paywall paying the same address; deposits are now scoped to a named service.

We also measured how well language-model agents pay safely, with a benchmark of paid tasks against honest and decoy services on the testnet. A scripted reference agent scored 39 of 39 over three runs, Claude 38 of 39, GPT-5 36 of 39 and gpt-oss-120b 24 of 26 over two runs. The commonest failure was paying a 402 that asked eight times the price the service directory listed; GPT-5 and gpt-oss-120b paid it in every run. Agent wallets should check a quoted price against an independent listing, and ours refuse a payment to any payee but the listed one.

## 11 Implementation and evaluation

### 11.1 Implementation

Aether is written in Go on Cosmos SDK v0.50.14, CometBFT v0.38.26 and ibc-go v8.8.0, under the MIT licence. Its own modules are `x/pow` (proof of work, rewards, seats, liveness, escrow), `x/accountauth` (rotation, recovery, authenticators, session keys), `x/governance`, `x/treasury`, `x/inflowcap` and `x/escrow`. Every consensus change after genesis is gated by height, so a node replaying history applies each rule from the block where it took effect. Release binaries are reproducible: the build pins the Go toolchain from `go.mod` and strips paths, build identifiers and version-control stamps, so independent builds of a tag produce byte-identical Linux and Windows binaries, which operators compare by SHA-256 before installing.

### 11.2 The public testnet

The testnet `aether-testnet-1` ran with four to five validators on three continents until it was halted at block 1,069,889 on 5 December 2026; its full history is archived. Every consensus change in this paper was activated there first, each by a coordinated binary swap before a scheduled height and checked afterwards by comparing signatures and application hashes across nodes.

| Height | Date (2026) | Change |
| --- | --- | --- |
| 884,880 | 23 Nov | Governance weighs votes by power and tenure |
| 812,880 | 18 Nov | Session-key spending cap; consensus-key ownership |
| 786,960 | 16 Nov | Key generations retire old grants on rotation |
| 712,080 | 11 Nov | AuxPoW input guards; module accounts created at genesis |
| 518,940 | 30 Oct | Post-quantum key rotation and recovery |
| 511,920 | 29 Oct | Inflow cap; fees to the treasury |
| 460,800 | 26 Oct | Seat-rule hardening (A4 to A6) |
| 396,000 | 22 Oct | Work-weighted seat rule |
| 205,000 | Oct | ASERT retarget; merged-mining tracks; randomness beacon |

Operation exposed failure modes no simulation had: a validator's memory exhausted by our own indexing queries, which with another validator already offline halted the chain for ten minutes; a home validator whose 2.4 GHz Wi-Fi link lost 20% of packets and fell in and out of the set in a saw-tooth; and one node misconfigured with a 60-second commit timeout that quadrupled the average block time. Each is now a documented operating rule. A staged takeover on a devnet, with an adversary mining flat out against two honest operators, confirmed the alerts: a new-validator alert at its 10% entry, then power of 17.8%, 27.3%, 37.3% and 47.3% at successive boundaries, never more than ten points apart, with a concentration alert at 37.3%.

### 11.3 Review

In place of a full audit, which the project could not fund, we combined targeted review, fuzzing, invariants and a public bug hunt. Fuzz targets cover AuxPoW parsing, the merged-mining commitment, all 42 Aether message types through their real handlers, and random sequences of transfers, escrows, proposals, votes, rewards and block ends on a four-validator chain. Hour-long runs exercised 14.7 million AuxPoW inputs, 2.2 million handler inputs, 9.7 million commitments and 303,000 money sequences with no failure. Invariants over bank supply, escrow, the treasury ledger, governance deposits and in-flight IBC totals are checked after every block in every application test.

The review found twelve issues. The most severe was F5: on a fresh chain the module accounts did not exist, so a single 1 uaeth transfer to the treasury's address created an ordinary account there, and the fee sweep then panicked in every node's end-block, a permanent halt. Module accounts are now created at genesis. The two-week testnet bug hunt that followed produced ten valid reports, all from one independent researcher, including the critical key-rotation flaw of Section 3.3 and the head-count governance flaw of Section 8.1. No takeover succeeded. Rewards of 3,900 AETH are owed from the treasury once the spread lock lifts.

### 11.4 Launch of aether-1

The mainnet launched on 5 December 2026 at 06:00 UTC from a genesis that two operators reproduced independently (SHA-256 `d61e9835…760c`). One validator signed block 1; a full node on another continent checked its application hashes from the start. The founder's miner landed the chain's first proof at block 4,753 and registered the validator's key at 4,790.

Within hours an outside miner was supplying about 2 MH/s, nearly all native work, and difficulty passed 52.7 million on its way to the 10^8 cap. Two defects followed, and both were fixed the same day by height-gated releases built reproducibly by three parties with matching hashes:

- **Block 9,000, v1.0.1:** the native difficulty cap rose to 2^62 before issuance could exceed the schedule. Application hashes matched across all nodes for blocks 8,990 to 9,010.
- **Block 12,240, v1.0.2:** signing proof closed the non-signer halt of Section 6.3 before the miner registered a key. Hashes matched for 12,230 to 12,250.

Neither upgrade interrupted block production. As of this writing the founder's validator holds all voting power, no other key is registered, and the outside miner earns rewards without a seat.

## 12 Limitations and open problems

**Consensus keys are classical.** Validators sign votes with ed25519, as on every CometBFT chain. An adversary able to run Shor's algorithm at scale could derive a validator's private key from its public key and sign as that validator; today, with one validator, that is control of consensus. Accounts would remain secure, but finality would not. Replacing vote signatures with ML-DSA would add about 2.4 KB per vote, roughly 50 KB per commit at 21 validators, and requires changes to CometBFT itself. A narrower step is designed but not built: every *N* blocks the validators would co-sign, with ML-DSA-44, a checkpoint of the block hash, the application hash and a hash of the next committee's keys, so that a light client or a syncing node holding one trusted checkpoint could verify later history without consulting ed25519 \[24\]. Blocks between checkpoints, and IBC counterparties, would still rely on ed25519. We therefore claim post-quantum security for accounts only, and do not describe the chain as quantum-safe.

**The validator set is one machine.** `aether-1` launched with the founder's validator alone, by necessity: a rehearsal network that invited independent operators drew no applications. Until others register and sign, the chain's liveness depends on that machine, and its safety on its operator's honesty. The spread lock keeps that operator from spending the treasury or changing parameters, but not from halting the chain or censoring transactions.

**Fair launch does not imply a spread set.** The seat rule gives power to work. On the first day one miner supplied about 99% of native work. Should it register a key and run a signing node, it would pass one third of the power in four boundaries and two thirds in seven, and the rule would be working as designed. What the rule guarantees is that such a transfer is slow, visible and paid for, not that it does not happen. Diversity of hash is a social and economic problem the protocol can only make legible.

**Merged work secures nothing yet.** Admitting parent-chain hash rate to the seat rule would make capture far more expensive, but would place consensus in the hands of a few mining pools. Until two or more independent pools commit to running validators, merged work earns rewards and seats no one.

**Bridges inherit their counterparties' trust.** IBC light clients verify the other chain's validator signatures, which are classical. The inflow cap bounds the damage a compromised counterparty can do to supply on Aether, not the loss of the bridged asset itself. The interchain-accounts host still allows every message type, a setting to narrow in the next consensus release.

**The ticker is not unique.** Other tokens already trade under the symbol AETH or near variants of it, and tickers are not registered anywhere. A wallet, exchange or IBC counterparty that lists Aether's coin must identify it by chain and denomination (`uaeth` on `aether-1`, or its IBC voucher's denomination hash on another chain), never by symbol alone, or users may be shown, or sent, the wrong asset.

**Review in place of an audit.** Fuzzing, invariants, simulation and a public bug hunt found real defects, two of them rated critical, but they are not a substitute for a formal audit or a proof of the seat rule's properties. A machine-checked model of the rule, particularly of the interaction between the movement limit, the removal cap, the reserve and signing proof, would be the most valuable next step.

**Mining hardware.** An OpenCL implementation of the native scrypt exists and matches the CPU implementation, but an integrated GPU measured at 2.1 kH/s against 8.7 kH/s on the same machine's CPU, and discrete GPUs have not been measured. A public GPU miner would add security only if honest miners adopted it before an adversary did, so none is distributed.

## 13 Related work

**Committees elected by work.** PeerCensus \[22\] and ByzCoin \[5\] first proposed using proof of work to admit members to a BFT committee; ByzCoin weights each member by the blocks it mined in a sliding window, the closest antecedent of Aether's window. Hybrid Consensus \[6\] elects a committee from the miners of a Nakamoto chain and proves security under a bounded fraction of corrupt hash rate; Solida \[7\] reconfigures a BFT committee through proof-of-work elections; Bitcoin-NG \[8\] separates leader election by key blocks from transaction ordering. These designs keep a proof-of-work chain as the root of trust and derive the committee from it. Aether inverts the arrangement: the BFT chain is primary, proofs of work are ordinary transactions it orders, and the committee is a deterministic function of that ledger. It adds three mechanisms we have not found in that literature: a cap on the rate at which power moves, a downtime rule capped so that removals cannot amplify an adversary, and a signing proof that makes participation, not only work, a condition of gaining power.

**Proof of work and BFT security.** The backbone analysis of Garay, Kiayias and Leonardos \[4\] formalizes chain quality and common prefix for Nakamoto consensus. Our thresholds are simpler, because finality is CometBFT's \[3\], but they inherit its assumption that less than a third of the power is Byzantine; the seat rule's role is to make that power track work slowly and only toward participating nodes. Douceur's observation that identities are free \[9\] is why the rule has no per-validator cap.

**Post-quantum ledgers.** Aggarwal et al. \[19\] analyze the exposure of Bitcoin's elliptic-curve keys to quantum attack and the difficulty of migrating them. The Quantum Resistant Ledger \[23\] uses the stateful hash-based XMSS scheme for accounts. Aether instead uses the stateless lattice scheme ML-DSA \[11, 12\], standardized in 2024, mandatory from genesis, with in-place rotation so that a future migration to another scheme needs no change of address.

**Merged mining and difficulty.** Judmayer et al. \[16\] study merged mining's security, including the risk that a dominant parent-chain pool controls the child chain; Aether's decision to let merged work earn but not seat follows from that risk. The retarget is Bitcoin Cash's ASERT \[15\].

**Bridges and payments.** The inflow cap is related to the IBC rate limiters deployed by Osmosis and Stride, which bound flow per period; Aether bounds the resident supply of each voucher instead, and adds a settlement backstop against refund paths that mint. The settlement claim of Section 10 addresses a property, exclusive consumption of a payment across replicas, that per-node mempool checks cannot provide.

## 14 Conclusion

Aether shows that proof of work can admit validators to a production BFT consensus without stake, provided the mapping from work to power is shaped with care. Proportionality alone is not enough: the first version of our rule could be captured with 6% of the hash, its successor had three simulation-found weaknesses, and its hardened successor had a permanent-halt attack discovered on the day the mainnet launched. Each defect was a rule that rewarded something other than work done by a participating node. The present rule moves power slowly, measures eligibility against eligible work only, limits removals as it limits entries, and requires a validator to sign before its share may grow.

The chain also demonstrates that mandatory post-quantum accounts are practical today at a cost of a few kilobytes per transaction, and that key rotation makes the choice of scheme revisable. Its principal open problems are a validator set that has not yet spread, consensus signatures that remain classical, and the absence of a formal proof of the seat rule. We regard the last as the most tractable and the first as the most important.

## References

1. S. Nakamoto. Bitcoin: a peer-to-peer electronic cash system. 2008.
2. M. Castro and B. Liskov. Practical Byzantine fault tolerance. *OSDI*, 1999.
3. E. Buchman, J. Kwon and Z. Milosevic. The latest gossip on BFT consensus. arXiv:1807.04938, 2018.
4. J. Garay, A. Kiayias and N. Leonardos. The Bitcoin backbone protocol: analysis and applications. *EUROCRYPT*, 2015.
5. E. Kokoris-Kogias, P. Jovanovic, N. Gailly, I. Khoffi, L. Gasser and B. Ford. Enhancing Bitcoin security and performance with strong consistency via collective signing. *USENIX Security*, 2016.
6. R. Pass and E. Shi. Hybrid consensus: efficient consensus in the permissionless model. *DISC*, 2017.
7. I. Abraham, D. Malkhi, K. Nayak, L. Ren and A. Spiegelman. Solida: a blockchain protocol based on reconfigurable Byzantine consensus. *OPODIS*, 2017.
8. I. Eyal, A. E. Gencer, E. G. Sirer and R. van Renesse. Bitcoin-NG: a scalable blockchain protocol. *NSDI*, 2016.
9. J. R. Douceur. The Sybil attack. *IPTPS*, 2002.
10. C. Percival. Stronger key derivation via sequential memory-hard functions. *BSDCan*, 2009.
11. National Institute of Standards and Technology. FIPS 204: Module-Lattice-Based Digital Signature Standard. August 2024.
12. L. Ducas, E. Kiltz, T. Lepoint, V. Lyubashevsky, P. Schwabe, G. Seiler and D. Stehlé. CRYSTALS-Dilithium: a lattice-based digital signature scheme. *IACR TCHES*, 2018(1).
13. P. W. Shor. Algorithms for quantum computation: discrete logarithms and factoring. *FOCS*, 1994.
14. L. K. Grover. A fast quantum mechanical algorithm for database search. *STOC*, 1996.
15. Bitcoin Cash developers. ASERT difficulty adjustment algorithm (aserti3-2d). Network upgrade specification, November 2020.
16. A. Judmayer, A. Zamyatin, N. Stifter, A. G. Voyiatzis and E. Weippl. Merged mining: curse or cure? *CBT*, 2017.
17. Interchain Foundation. Inter-Blockchain Communication protocol specification, ICS-20: Fungible Token Transfer.
18. x402 Foundation. x402: an open protocol for internet-native payments. 2025.
19. D. Aggarwal, G. K. Brennen, T. Lee, M. Santha and M. Tomamichel. Quantum attacks on Bitcoin, and how to protect against them. *Ledger* 3, 2018.
20. Cosmos SDK. ADR-028: Public Key Addresses.
21. Aether project. Seat-rule simulation: [docs/SEAT-SIM.md](https://github.com/whoyoujoshin/aether/blob/main/docs/SEAT-SIM.md) and `x/pow/seatsim_test.go`. 2026.
22. C. Decker, J. Seidel and R. Wattenhofer. Bitcoin meets strong consistency. *ICDCN*, 2016.
23. P. Waterland. Quantum Resistant Ledger (QRL). Whitepaper, 2016.
24. Aether project. Post-quantum checkpoints (design). [docs/PQ-CHECKPOINTS.md](https://github.com/whoyoujoshin/aether/blob/main/docs/PQ-CHECKPOINTS.md). 2026.

Source code, runbooks and the parameters cited here: [github.com/whoyoujoshin/aether](https://github.com/whoyoujoshin/aether).

## Appendix A: Parameters of aether-1

Values as of block 12,240 (5 December 2026). Constants are in code; parameters marked *genesis* can change only through governance, which the spread lock currently refuses.

| Area | Parameter | Value | Source |
| --- | --- | --- | --- |
| Chain | Chain ID / denomination | `aether-1` / uaeth (10^6 uaeth = 1 AETH) | genesis |
| Chain | Block size / gas limit | 4 MB / 200,000,000 | genesis |
| Accounts | Signature scheme | ML-DSA-44 (FIPS 204), mandatory | code |
| Accounts | Rotation delay | 15,300 blocks (about 1 day) | code |
| Accounts | Guardians / watchtowers | up to 10 / up to 3 | code |
| Proof of work | Hash | scrypt, N = 1024, r = 1, p = 1, 128-byte header | code |
| Proof of work | Target interval / ASERT half-life | 60 s / 1,800 s | genesis / code |
| Proof of work | Native difficulty bounds | 1,024 to 2^62 (2^62 from block 9,000) | genesis / code |
| Proof of work | Merged share while both tracks mine | 25% | code |
| Seats | Epoch / window | 1,440 blocks / 3 epochs | genesis / code |
| Seats | Eligibility bar | 1% of eligible window work | code |
| Seats | Seats / power scale | 21 / 10^8 | genesis / code |
| Seats | Movement limit / removal cap | 10% / 10% of power per epoch | code |
| Seats | Liveness window / removal | 1,440 blocks / more than half missed | code |
| Seats | Signing proof | 90% of counted blocks, from block 12,240 | code |
| Seats | Merged work in seats | none on aether-1 | code |
| Rewards | Initial reward / annual retention | 5 AETH / 66% for 8 years | code |
| Rewards | Tail reward | 0.20 AETH, permanent | code |
| Rewards | Split | 85% miner, 13% validators, 2% treasury | code |
| Rewards | Bond floor / escrow unlock | 1,000 AETH / 43,200 blocks | code / genesis |
| Fees | Minimum gas price | 0.0001 uaeth per gas | node configuration |
| Governance | Deposit / deposit period / voting period | 25 AETH / 14 days / 7 days | genesis |
| Governance | Quorum / pass / veto | 60% of weight / 2/3 / 1/3 | code |
| Governance | Tenure ramp | 30 days | code |
| Governance | Spread lock lifts at | 4 or more validators, none above 1/3 | code |
| IBC | Inflow cap allowlist | empty (all paths closed) | genesis |
