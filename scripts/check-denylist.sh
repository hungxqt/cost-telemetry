#!/bin/sh
# Fail when a file or path in the repository contains a denylisted term.
#
# Denylist format: one term per line, case-insensitive, fixed strings.
#   term      matches anywhere, including inside identifiers (for example in ABC_URL)
#   w:term    matches only as a whole word; use it for short terms that would
#             otherwise match inside hashes in lock files
# Blank lines and lines starting with # are ignored.
#
# Location: $DENYLIST_FILE, default .denylist (git-ignored). CI writes the
# CT_DENYLIST secret to a temporary file and sets DENYLIST_FILE.
# Scans tracked and untracked files (ignored files are skipped).
# Exit codes: 0 clean, 1 violations found, 2 configuration error.
set -eu

cd "$(git rev-parse --show-toplevel)"
FILE=${DENYLIST_FILE:-.denylist}
if [ ! -s "$FILE" ]; then
  echo "denylist missing or empty: $FILE" >&2
  exit 2
fi

SUBSTR=$(mktemp)
WORDS=$(mktemp)
trap 'rm -f "$SUBSTR" "$WORDS"' EXIT
grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' "$FILE" | sed 's/[[:space:]]*$//' > "$SUBSTR.all" || true
grep -v '^w:' "$SUBSTR.all" > "$SUBSTR" || true
grep '^w:' "$SUBSTR.all" | sed 's/^w://' > "$WORDS" || true
rm -f "$SUBSTR.all"
if [ ! -s "$SUBSTR" ] && [ ! -s "$WORDS" ]; then
  echo "denylist has no terms: $FILE" >&2
  exit 2
fi

found=0

scan() { # $1: patterns file, $2: extra git grep flag ("" or -w)
  [ -s "$1" ] || return 0
  set +e
  # shellcheck disable=SC2086 # $2 is intentionally unquoted (empty or one flag)
  git grep -n -i -I -F $2 --untracked -f "$1" -- . ':(exclude).denylist'
  rc=$?
  set -e
  if [ "$rc" -eq 0 ]; then
    found=1
  elif [ "$rc" -ne 1 ]; then
    echo "git grep failed (exit $rc)" >&2
    exit 2
  fi
}
scan "$SUBSTR" ""
scan "$WORDS" "-w"

paths=$(git ls-files --cached --others --exclude-standard)
bad=""
if [ -s "$SUBSTR" ]; then
  bad=$(printf '%s\n' "$paths" | grep -i -F -f "$SUBSTR" || true)
fi
if [ -s "$WORDS" ]; then
  bad=$(printf '%s\n%s\n' "$bad" "$(printf '%s\n' "$paths" | grep -i -w -F -f "$WORDS" || true)" | sed '/^$/d')
fi
if [ -n "$bad" ]; then
  echo "Paths containing denylisted terms:"
  printf '%s\n' "$bad"
  found=1
fi

if [ "$found" -eq 1 ]; then
  echo "denylist: violations found (see above)" >&2
  exit 1
fi
echo "denylist: clean"
