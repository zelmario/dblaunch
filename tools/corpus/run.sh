#!/bin/bash
# Run the deploy corpus: deploy, verify and destroy each entry, and print
# a Markdown table of timings and check counts.
#
# Usage: tools/corpus/run.sh [-b dblaunch-binary] [-n namespace] [name-filter]
# Example: tools/corpus/run.sh -n corpus pxc
#
# Every new combination of OS and products builds its own node image, of 1
# to 3 GB, so a whole run fills a disk. Before each entry, when the Docker
# disk has less than MIN_FREE_GB (default 40) free, the dblaunch images no
# container uses are removed.
set -u
BIN=dblaunch; NS=corpus
while getopts b:n: o; do case $o in b) BIN=$OPTARG ;; n) NS=$OPTARG ;; *) exit 2 ;; esac; done
shift $((OPTIND - 1)); FILTER=${1:-}
CORPUS=${CORPUS:-$(dirname "$0")/../../internal/corpus/corpus.txt}
CORPUS=$(realpath "$CORPUS")
case $BIN in */*) BIN=$(realpath "$BIN") ;; esac
# Entries name files next to the corpus: opts-file=files/pg-opts.conf.
cd "$(dirname "$CORPUS")" || exit 2
LOGS=${TMPDIR:-/tmp}/dblaunch-corpus-$NS; mkdir -p "$LOGS"
MIN_FREE_GB=${MIN_FREE_GB:-40}
DROOT=$(docker info -f '{{.DockerRootDir}}' 2>/dev/null || echo /var/lib/docker)
free_gb() { df -P -BG "$DROOT" 2>/dev/null | awk 'NR==2 {sub("G","",$4); print $4}'; }
fail=0
echo "| Name | Deploy | Verify | Result |"
echo "|---|---|---|---|"
while IFS='|' read -r name args; do
  name=$(echo $name); args=$(echo $args)
  [ -n "$FILTER" ] && [[ $name != *$FILTER* ]] && continue
  log=$LOGS/$name.log
  $BIN -n "$NS" destroy >/dev/null 2>&1
  if [ "$(free_gb)" -lt "$MIN_FREE_GB" ] 2>/dev/null; then
    $BIN -n "$NS" destroy --remove-cache >>"$LOGS/remove-cache.log" 2>&1
  fi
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
