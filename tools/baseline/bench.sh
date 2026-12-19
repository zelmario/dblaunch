#!/bin/bash
# Time anydbver and dbLaunch on the topologies in bench.txt.
#
# Each topology is deployed twice with each tool, in namespaces named
# <prefix>-any and <prefix>-dbl. After its second deploy, dbLaunch also runs
# verify. Every result is appended to results.tsv as soon as it is known,
# and every run keeps its own log. The script destroys only the namespaces
# it uses.
#
# Usage: tools/baseline/bench.sh [-a anydbver] [-d dblaunch] [-n prefix]
#        [-o outdir] [-f bench.txt] [name-filter]
set -u
ANY=anydbver; DBL=dblaunch; P=bench; OUT=bench-out; F=$(dirname "$0")/bench.txt
while getopts a:d:n:o:f: o; do
  case $o in a) ANY=$OPTARG ;; d) DBL=$OPTARG ;; n) P=$OPTARG ;; o) OUT=$OPTARG ;; f) F=$OPTARG ;; *) exit 2 ;; esac
done
shift $((OPTIND - 1))
FILTER=${1:-}
mkdir -p "$OUT/logs"
R=$OUT/results.tsv
[ -s "$R" ] || printf 'time\tname\ttool\trun\tresult\tseconds\tlog\n' >"$R"

now() { date +%s.%N; }
since() { printf '%.1f' "$(echo "$(now) - $1" | bc)"; }
record() { printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$(date -u +%FT%TZ)" "$@" >>"$R"; }

# deploy <tool> <label> <name> <run> <args>: one clean deploy, recorded.
deploy() {
  local tool=$1 label=$2 name=$3 run=$4 ns="$P-$2"; shift 4
  local log="$OUT/logs/$name-$label-$run.log" t0 res
  $tool -n "$ns" destroy >/dev/null 2>&1
  t0=$(now)
  # shellcheck disable=SC2068 # the DSL is word split on purpose
  if $tool -n "$ns" deploy $@ >"$log" 2>&1; then res=ok; else res="failed rc=$?"; fi
  record "$name" "$label" "$run" "$res" "$(since "$t0")" "$log"
}

while IFS='|' read -r name args <&3; do
  name=$(echo "$name" | tr -d ' ')
  case $name in *"$FILTER"*) ;; *) continue ;; esac
  for run in 1 2; do deploy "$ANY" any "$name" "$run" $args; done
  $ANY -n "$P-any" destroy >/dev/null 2>&1
  for run in 1 2; do deploy "$DBL" dbl "$name" "$run" $args; done
  log="$OUT/logs/$name-dbl-verify.log"; t0=$(now)
  if $DBL -n "$P-dbl" verify >"$log" 2>&1; then res="ok: $(tail -1 "$log")"; else res="failed: $(tail -1 "$log")"; fi
  record "$name" dbl verify "$res" "$(since "$t0")" "$log"
  $DBL -n "$P-dbl" destroy >/dev/null 2>&1
done 3< <(grep -v '^#' "$F" | grep '|') </dev/null
