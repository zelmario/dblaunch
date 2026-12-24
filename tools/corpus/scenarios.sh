#!/bin/bash
# Run what users do after a deploy, which deploy and verify alone do not
# cover: a Patroni switchover, then playbook and verify, timed.
#
# Needs jq.
# Usage: tools/corpus/scenarios.sh [-b dblaunch-binary] [-n namespace] [name-filter]
set -u
BIN=dblaunch; NS=scenarios
while getopts b:n: o; do case $o in b) BIN=$OPTARG ;; n) NS=$OPTARG ;; *) exit 2 ;; esac; done
shift $((OPTIND - 1)); FILTER=${1:-}
LOGS=${TMPDIR:-/tmp}/dblaunch-scenarios-$NS; mkdir -p "$LOGS"
fail=0
echo "| Scenario | Result | Seconds |"
echo "|---|---|---|"

# step NAME MAX_SECONDS CMD...: run one step, fail it when it errors or
# takes longer than MAX_SECONDS.
step() {
  local what=$1 max=$2; shift 2
  local t0=$SECONDS
  echo "== $what: $*" >>"$log"
  if ! "$@" >>"$log" 2>&1; then echo "$what failed"; return 1; fi
  if [ $((SECONDS - t0)) -gt "$max" ]; then echo "$what took $((SECONDS - t0)) s, more than $max s"; return 1; fi
}

leader() {
  $BIN -n "$NS" exec "$1" -- bash -lc 'patronictl list -f json' 2>/dev/null |
    jq -r '.[] | select(.Role == "Leader") | .Member' 2>/dev/null
}

# switchover NODE: make NODE the Patroni leader, and wait until it leads
# and the old leader streams from it again.
switchover() {
  $BIN -n "$NS" exec node0 -- bash -lc "patronictl switchover --candidate $1 --force" || return 1
  for _ in $(seq 1 90); do
    [ "$(leader "$1")" = "$1" ] && [ "$(settled "$1")" = 0 ] && return 0
    sleep 2
  done
  echo "the cluster has not settled with $1 as the leader"; return 1
}

# settled NODE: the number of members that neither lead nor stream.
settled() {
  $BIN -n "$NS" exec "$1" -- bash -lc 'patronictl list -f json' 2>/dev/null |
    jq '[.[] | select(.Role != "Leader" and .State != "streaming")] | length' 2>/dev/null
}

run() {
  local name=$1; shift
  [ -n "$FILTER" ] && [[ $name != *$FILTER* ]] && return
  log=$LOGS/$name.log; : >"$log"
  local t0=$SECONDS res
  $BIN -n "$NS" destroy >/dev/null 2>&1
  if res=$("$@"); then res=passed; else fail=1; res="${res:-failed}, see $log"; fi
  printf '| %s | %s | %d |\n' "$name" "$res" $((SECONDS - t0))
  $BIN -n "$NS" destroy >/dev/null 2>&1
}

# A tester waited 8 minutes for playbook after a failover (0.3.8).
patroni_failover_playbook() {
  step deploy 900 $BIN -n "$NS" deploy ppg:17 patroni pgbackrest node1 ppg:17,master=node0 patroni:master=node0 pgbackrest node2 ppg:17,master=node0 patroni:master=node0 pgbackrest || return 1
  step switchover 180 switchover node1 || return 1
  step verify 300 $BIN -n "$NS" verify || return 1
  step playbook 180 $BIN -n "$NS" playbook || return 1
  step "verify again" 300 $BIN -n "$NS" verify
}

pg_cascade_playbook() {
  step deploy 900 $BIN -n "$NS" deploy pg:17 node1 pg:17,master=node0 node2 pg:17,master=node1 || return 1
  step playbook 180 $BIN -n "$NS" playbook || return 1
  step verify 120 $BIN -n "$NS" verify
}

run patroni-failover-playbook patroni_failover_playbook
run pg-cascade-playbook pg_cascade_playbook
exit $fail
