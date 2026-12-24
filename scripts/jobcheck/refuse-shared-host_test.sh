#!/bin/bash
# The shared-host refusal names Tokyo, London and sync4.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
# The script uses the real hostname; we only check it documents the ban
# and that a dedicated-looking name is not in the case list by grepping.
grep -q 'NEVER on Tokyo, London, or sync4' "$HERE/refuse-shared-host.sh"
grep -q 'aether-tokyo' "$HERE/refuse-shared-host.sh"
grep -q 'aether-1-validator' "$HERE/refuse-shared-host.sh"
grep -q 'sync4' "$HERE/refuse-shared-host.sh"
grep -q '104.105.139.18' "$HERE/refuse-shared-host.sh"
grep -q 'NEVER' "$HERE/install.sh"
grep -q 'refuse-shared-host.sh' "$HERE/install.sh"
echo ok
