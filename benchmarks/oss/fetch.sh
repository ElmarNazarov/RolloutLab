#!/usr/bin/env bash
# Fetch the pinned upstream revisions of a RolloutBench OSS scenario and verify them (RL-NFR-06).
#
# Usage: benchmarks/oss/fetch.sh <scenario> <empty-or-previous-dest-dir>
#
# 1. fetches the old and new commits named in <scenario>/UPSTREAM into <dest> (git only: nothing
#    from the fetched trees is built or executed);
# 2. re-hashes each commit object and compares it with the pinned id;
# 3. checks every file listed in <scenario>/VENDORED is byte-identical to the upstream file;
# 4. checks every statement of the derived SQL files (those with "-- rolloutlab-source:" lines)
#    occurs in the named upstream files (whitespace-normalised, supabase Namespace rendered as public).
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
sc="${1:?usage: fetch.sh <scenario> <dest>}"
dest="${2:?usage: fetch.sh <scenario> <dest>}"
case "$sc" in */* | .* | "") echo "invalid scenario name: $sc" >&2; exit 2 ;; esac
dir="$here/$sc"
[ -f "$dir/UPSTREAM" ] || { echo "no such scenario: $sc" >&2; exit 2; }

val() { sed -n "s/^$1=//p" "$dir/UPSTREAM" | head -n1; }
repo="$(val repo)"
old="$(val old_commit)"
new="$(val new_commit)"
case "$repo" in https://github.com/*) ;; *) echo "unexpected repository URL: $repo" >&2; exit 2 ;; esac
for c in "$old" "$new"; do
  [[ "$c" =~ ^[0-9a-f]{40}$ ]] || { echo "pinned commit is not a full SHA-1: $c" >&2; exit 2; }
done

mkdir -p "$dest"
if [ ! -d "$dest/.git" ]; then
  git -C "$dest" init -q
  git -C "$dest" remote add origin "$repo"
fi
[ "$(git -C "$dest" remote get-url origin)" = "$repo" ] || { echo "$dest tracks another repository" >&2; exit 2; }
git -C "$dest" fetch -q --depth=1 origin "$old" "$new"

for c in "$old" "$new"; do
  got="$(git -C "$dest" cat-file commit "$c" | git hash-object -t commit --stdin)"
  [ "$got" = "$c" ] || { echo "commit object digest mismatch: $c != $got" >&2; exit 1; }
  echo "commit $c verified"
done

rev() { case "$1" in old) echo "$old" ;; new) echo "$new" ;; *) echo "bad revision $1" >&2; exit 2 ;; esac; }
sha() { sha256sum | cut -d' ' -f1; }

fail=0
while read -r side path vend sum; do
  case "$side" in "" | \#*) continue ;; esac
  up="$(git -C "$dest" show "$(rev "$side"):$path" | sha)"
  here_sum="$(sha < "$dir/$vend")"
  if [ "$up" != "$sum" ] || [ "$here_sum" != "$sum" ]; then
    echo "MISMATCH $vend (upstream $up, vendored $here_sum, recorded $sum)" >&2
    fail=1
  else
    echo "vendored $vend = $side:$path"
  fi
done < "$dir/VENDORED"

norm() { tr -s ' \t\r\n' '    ' | sed 's/^ //; s/ $//'; }
while IFS= read -r f; do
  src="$(sed -n 's/^-- rolloutlab-source: //p' "$f" | while read -r side path; do
    git -C "$dest" show "$(rev "$side"):$path"; echo
  done | sed 's/{{ index .Options "Namespace" }}/public/g' | norm)"
  n=0
  while IFS= read -r -d $'\x1e' chunk; do
    s="$(printf '%s' "$chunk" | norm)"
    [ -n "$s" ] || continue
    n=$((n + 1))
    if ! grep -qF -- "$s" <<< "$src"; then
      echo "NOT UPSTREAM in ${f#"$dir/"}: ${s:0:120}" >&2
      fail=1
    fi
  done < <(grep -v '^-- rolloutlab' "$f" | sed 's/;[[:space:]]*$/;\x1e/'; printf '\x1e')
  echo "derived ${f#"$dir/"}: $n statement(s) found upstream"
done < <(grep -rl '^-- rolloutlab-source: ' "$dir/migrations" "$dir/db" | sort)

[ "$fail" = 0 ] || { echo "verification FAILED" >&2; exit 1; }
echo "$sc: upstream verified"
