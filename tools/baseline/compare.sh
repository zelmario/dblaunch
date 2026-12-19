#!/bin/bash
# Compare deploy times of anydbver and dbLaunch on the same machine.
#
# Each topology is deployed twice with each tool in its own namespace, so
# the second run is warm (images and caches filled). The script prints a
# Markdown table with both runs. It destroys only the namespaces it uses.
#
# Usage: tools/baseline/compare.sh [-a anydbver] [-d dblaunch] [-n prefix]
set -u
ANY=anydbver; DBL=dblaunch; P=baseline
while getopts a:d:n: o; do case $o in a) ANY=$OPTARG ;; d) DBL=$OPTARG ;; n) P=$OPTARG ;; *) exit 2 ;; esac; done

TOPOLOGIES=(
  "ps:8.4 node1 ps:8.4,master=node0 node2 ps:8.4,master=node0"
  "pxc:8.0 node1 pxc:8.0,master=node0,galera node2 pxc:8.0,master=node0,galera"
  "pg:17 node1 pg:17,master=node0"
  "psmdb:8.0,replica-set=rs0 node1 psmdb:8.0,replica-set=rs0,master=node0 node2 psmdb:8.0,replica-set=rs0,master=node0"
  "ppg:17 patroni node1 ppg:17,master=node0 patroni:master=node0 node2 ppg:17,master=node0 patroni:master=node0"
)

# run <tool> <namespace> <args>: prints the seconds a deploy took, or "failed".
run() {
  local tool=$1 ns=$2 log; shift 2
  log=/tmp/$ns-$(date +%s).log
  $tool -n "$ns" destroy >/dev/null 2>&1
  local t0; t0=$(date +%s.%N)
  # shellcheck disable=SC2068 # the DSL is word split on purpose
  if $tool -n "$ns" deploy $@ >"$log" 2>&1; then
    printf '%.1f s' "$(echo "$(date +%s.%N) - $t0" | bc)"
  else
    printf 'failed (%s)' "$log"
  fi
}

echo "| Topology | anydbver cold | anydbver warm | dbLaunch cold | dbLaunch warm |"
echo "|---|---|---|---|---|"
i=0
for t in "${TOPOLOGIES[@]}"; do
  i=$((i + 1))
  a1=$(run "$ANY" "$P-any$i" "$t"); a2=$(run "$ANY" "$P-any$i" "$t"); $ANY -n "$P-any$i" destroy >/dev/null 2>&1
  d1=$(run "$DBL" "$P-dbl$i" "$t"); d2=$(run "$DBL" "$P-dbl$i" "$t"); $DBL -n "$P-dbl$i" destroy >/dev/null 2>&1
  echo "| \`$t\` | $a1 | $a2 | $d1 | $d2 |"
done
