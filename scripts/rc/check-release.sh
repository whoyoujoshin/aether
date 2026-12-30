#!/usr/bin/env bash
# Checks a published release against its own SHA256SUMS and against a
# build of the commit its tag names, so anyone can confirm that the
# aetherd they download is the one the source makes (docs/OPERATOR.md).
#
#   bash scripts/rc/check-release.sh v1.0.35              # download, check sums, build, compare
#   bash scripts/rc/check-release.sh v1.0.35 --no-build   # download and check sums only
#   ASSETS=all bash scripts/rc/check-release.sh v1.0.35   # every file SHA256SUMS lists, installers too
#
# Steps:
#   1. download SHA256SUMS and the linux and windows archives from the
#      release (plain HTTPS from github.com; no token, no gh);
#   2. check each downloaded file against SHA256SUMS;
#   3. unpack both archives and check every binary in them against the
#      SHA256SUMS inside each archive;
#   4. unless --no-build: build aetherd for linux/amd64 and windows/amd64
#      from the tag's commit in a throwaway git worktree with
#      scripts/rc/build-aetherd.sh, and compare with the released ones.
# Exits 0 when every check passes, 1 when any fails, 2 on bad usage.
# Nothing is written to the checkout: downloads and the worktree live in
# a temporary directory removed at the end (KEEP=yes keeps it).
set -euo pipefail
cd "$(dirname "$0")/../.."

REPO=${REPO:-whoyoujoshin/aether}
ASSETS=${ASSETS:-archives}
tag="" build=yes
for a in "$@"; do
  case "$a" in
    --no-build) build=no ;;
    -h|--help) sed -n '2,20p' "$0"; exit 0 ;;
    -*) echo "check-release: unknown flag $a" >&2; exit 2 ;;
    *) [ -z "$tag" ] || { echo "check-release: one tag only" >&2; exit 2; }; tag=$a ;;
  esac
done
[ -n "$tag" ] || { echo "usage: bash scripts/rc/check-release.sh <tag> [--no-build]" >&2; exit 2; }
[[ "$tag" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "check-release: $tag doesn't look like a tag" >&2; exit 2; }

work=$(mktemp -d "${TMPDIR:-/tmp}/check-release.XXXXXX")
cleanup() {
  if [ "${KEEP:-}" = yes ]; then echo "kept $work"; return; fi
  [ -d "$work/src" ] && git worktree remove --force "$work/src" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

fails=0
pass() { printf 'PASS  %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; fails=$((fails + 1)); }

base="https://github.com/$REPO/releases/download/$tag"
fetch() { curl -sSLf --retry 3 -o "$work/dl/$1" "$base/$1"; }

mkdir -p "$work/dl"
if ! fetch SHA256SUMS; then
  echo "check-release: no SHA256SUMS on release $tag of $REPO (is it published?)" >&2
  exit 1
fi

if [ "$ASSETS" = all ]; then
  mapfile -t files < <(awk 'NF == 2 { print $2 }' "$work/dl/SHA256SUMS")
else
  files=(aether-linux-amd64.tar.gz aether-windows-amd64.tar.gz)
fi
for f in "${files[@]}"; do
  [[ "$f" =~ ^[A-Za-z0-9._-]+$ ]] || { fail "SHA256SUMS names an odd file: $f"; continue; }
  if ! fetch "$f"; then fail "$f: not on the release"; continue; fi
  want=$(awk -v f="$f" '$2 == f { print $1 }' "$work/dl/SHA256SUMS")
  got=$(sha256sum "$work/dl/$f" | cut -d' ' -f1)
  if [ -z "$want" ]; then fail "$f: not listed in SHA256SUMS"
  elif [ "$got" = "$want" ]; then pass "$f matches SHA256SUMS"
  else fail "$f: sha256 $got, SHA256SUMS says $want"; fi
done

declare -A released
for os in linux windows; do
  ar="$work/dl/aether-$os-amd64.tar.gz"
  [ -f "$ar" ] || continue
  dir="$work/$os"; mkdir -p "$dir"
  tar -xzf "$ar" -C "$dir"
  if [ -f "$dir/SHA256SUMS" ]; then
    if (cd "$dir" && sha256sum --quiet -c SHA256SUMS); then
      pass "aether-$os-amd64.tar.gz: every binary matches the archive's SHA256SUMS"
    else
      fail "aether-$os-amd64.tar.gz: a binary doesn't match the archive's SHA256SUMS"
    fi
  else
    fail "aether-$os-amd64.tar.gz has no SHA256SUMS inside"
  fi
  ext=""; [ "$os" = windows ] && ext=.exe
  if [ -f "$dir/aetherd$ext" ]; then
    released[$os]=$(sha256sum "$dir/aetherd$ext" | cut -d' ' -f1)
    echo "      released aetherd $os/amd64: ${released[$os]}"
  else
    fail "aether-$os-amd64.tar.gz has no aetherd$ext"
  fi
done

if [ "$build" = yes ]; then
  git fetch -q origin "refs/tags/$tag:refs/tags/$tag" 2>/dev/null || true
  if ! commit=$(git rev-parse -q --verify "refs/tags/$tag^{commit}"); then
    fail "tag $tag isn't in this clone, and fetching it from origin failed"
  else
    echo "      tag $tag is commit $commit"
    git worktree add -q --detach "$work/src" "$commit"
    for os in linux windows; do
      [ -n "${released[$os]:-}" ] || continue
      out=$(cd "$work/src" && GOOS=$os GOARCH=amd64 bash scripts/rc/build-aetherd.sh 2>&1) || {
        printf '%s\n' "$out" | tail -5
        fail "building aetherd $os/amd64 at $commit"
        continue
      }
      built=$(printf '%s\n' "$out" | awk '$1 == "sha256" { print $2 }')
      if [ "$built" = "${released[$os]}" ]; then
        pass "aetherd $os/amd64 built from $tag is byte for byte the released one ($built)"
      else
        fail "aetherd $os/amd64 built from $tag is $built, the release has ${released[$os]}"
      fi
    done
  fi
fi

if [ "$fails" -eq 0 ]; then
  echo "release $tag: every check passed"
  exit 0
fi
echo "release $tag: $fails check(s) failed"
exit 1
