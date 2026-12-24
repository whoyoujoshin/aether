#!/bin/bash
# Refuse to install or start jobcheckd on Tokyo, London, or sync4.
# The isolated runner belongs on its own dedicated server.
# Sourced or run: bash scripts/jobcheck/refuse-shared-host.sh
set -euo pipefail

host=$(hostname -s 2>/dev/null || hostname)
host_lc=$(printf '%s' "$host" | tr '[:upper:]' '[:lower:]')

refuse() {
  echo "jobcheckd must run on its own dedicated server, NEVER on Tokyo, London, or sync4 (this host is $host)." >&2
  echo "$1" >&2
  exit 1
}

case "$host_lc" in
  aether-tokyo|tokyo|london|aether-1-validator|sync4|aether-sync4)
    refuse "Rename is not a workaround: pick a different machine."
    ;;
esac

# Tokyo's public address (London's is kept out of the repo).
if command -v hostname >/dev/null 2>&1; then
  if hostname -I 2>/dev/null | grep -qw '104.105.139.18'; then
    refuse "This host has Tokyo's public address 104.105.139.18."
  fi
fi
if command -v ip >/dev/null 2>&1; then
  if ip -4 addr 2>/dev/null | grep -q '104.105.139.18'; then
    refuse "This host has Tokyo's public address 104.105.139.18."
  fi
fi
