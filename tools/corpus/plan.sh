#!/bin/bash
# Check what plan answers for the cases in internal/corpus/plan.txt: the
# exit code, and a text the output must contain. It needs no Docker and
# takes seconds, so run it before every release.
#
# Usage: tools/corpus/plan.sh [-b dblaunch-binary]
set -u
BIN=dblaunch
while getopts b: o; do case $o in b) BIN=$OPTARG ;; *) exit 2 ;; esac; done
CASES=${CASES:-$(dirname "$0")/../../internal/corpus/plan.txt}
CASES=$(realpath "$CASES")
case $BIN in */*) BIN=$(realpath "$BIN") ;; esac
# Cases name files next to them: opts-file=files/pg-opts.conf.
cd "$(dirname "$CASES")" || exit 2
fail=0; n=0
while IFS='|' read -r want text args; do
  want=$(echo $want); text=$(echo "$text" | sed 's/^ *//; s/ *$//'); args=$(echo $args)
  n=$((n + 1))
  # shellcheck disable=SC2086 # the DSL is word split on purpose
  out=$($BIN plan $args 2>&1); got=$?
  if [ "$got" != "$want" ]; then
    echo "FAIL exit $got, want $want: plan $args"; echo "$out" | sed 's/^/    /'; fail=1
  elif [ -n "$text" ] && ! grep -qF -- "$text" <<<"$out"; then
    echo "FAIL output has no \"$text\": plan $args"; echo "$out" | sed 's/^/    /'; fail=1
  fi
done < <(grep -vE '^\s*(#|$)' "$CASES")
[ $fail = 0 ] && echo "All $n plan cases passed."
exit $fail
