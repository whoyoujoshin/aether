# Security policy

## Reporting a vulnerability

Report privately through GitHub: **Security → Report a vulnerability** on
this repository. A report made there, and the fix, stay private until the
fix is released. Please don't open a public issue, pull request or post
about it first.

No GitHub account? Email **support@aethchain.org** with "security" in the
subject and a one-line summary, without the details. We'll reply with a
private way to send the rest.

Say what you found, how to reproduce it (a devnet script or the commands
you ran is ideal), what it lets an attacker do, and which commit or release
you tested. Reproduce on your own devnet (an `aether-rc-…` chain ID gets
aether-1's rules from block 1; see [docs/OPERATOR.md](docs/OPERATOR.md)),
never against funds that aren't yours, and never by halting or flooding
aether-1.

We acknowledge a report within three days and agree a disclosure date with
you: after the fix ships, or 90 days from the report, whichever is first.

## Credit and rewards

Every valid report is credited by name, if you want it to be. The testnet
bug hunt ([docs/BUG-HUNT.md](docs/BUG-HUNT.md)) closed on 2026-11-20. A
reward for a report on aether-1 would be paid from the treasury by a
governance proposal that the validators vote on, so none can be promised
in advance; [docs/REVIEW.md](docs/REVIEW.md) §4 has the tiers used so far,
along with what the review covers and its findings.

## Supported versions

The latest `v1.x` release and `main`. Older releases get no fixes:
upgrade. A fix that changes consensus ships with a runbook naming the
height every node must run it by.
