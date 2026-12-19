#!/bin/bash
# Run the deploy corpus: deploy, verify and destroy each entry, and print
# a Markdown table of timings and check counts.
#
# Usage: tools/corpus/run.sh [-b dblaunch-binary] [-n namespace] [name-filter]
# Example: tools/corpus/run.sh -n corpus pxc
set -u
BIN=dblaunch; NS=corpus
while getopts b:n: o; do case $o in b) BIN=$OPTARG ;; n) NS=$OPTARG ;; *) exit 2 ;; esac; done
shift $((OPTIND - 1)); FILTER=${1:-}
CORPUS=${CORPUS:-$(dirname "$0")/../../internal/corpus/corpus.txt}
LOGS=${TMPDIR:-/tmp}/dblaunch-corpus-$NS; mkdir -p "$LOGS"
fail=0
echo "| Name | Deploy | Verify | Result |"
echo "|---|---|---|---|"
while IFS='|' read -r name args; do
  name=$(echo $name); args=$(echo $args)
  [ -n "$FILTER" ] && [[ $name != *$FILTER* ]] && continue
  log=$LOGS/$name.log
  $BIN -n "$NS" destroy >/dev/null 2>&1
  t0=$(date +%s.%N)
  # shellcheck disable=SC2086 # the DSL is word split on purpose
  if $BIN -n "$NS" deploy $args >"$log" 2>&1; then
    t1=$(date +%s.%N)
    if $BIN -n "$NS" verify >>"$log" 2>&1; then res=$(grep -oE 'All [0-9]+ checks passed' "$log" | tail -1)
    else res="verify failed: $(grep -oE '[0-9]+ of [0-9]+ checks failed' "$log" | tail -1)"; fail=1; fi
    t2=$(date +%s.%N)
    printf '| %s | %.1f s | %.1f s | %s |\n' "$name" "$(echo "$t1 - $t0" | bc)" "$(echo "$t2 - $t1" | bc)" "$res"
  else
    printf '| %s | failed | | see %s |\n' "$name" "$log"; fail=1
  fi
  $BIN -n "$NS" destroy >/dev/null 2>&1
done < <(grep -vE '^\s*(#|$)' "$CORPUS")
exit $fail
