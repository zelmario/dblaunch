#!/bin/bash
# Turn bench.sh's results.tsv into a Markdown table: one row per topology,
# with both deploys of each tool, the speedup of dbLaunch's second deploy
# over anydbver's, and dbLaunch's verify result.
#
# Usage: tools/baseline/report.sh bench-out/results.tsv
set -eu
awk -F'\t' '
NR == 1 { next }
!($2 in seen) { seen[$2] = 1; order[++n] = $2 }
{
  v = ($5 == "ok") ? sprintf("%.1f s", $6) : "failed"
  if ($4 == "verify") {
    split($5, p, ": "); r = p[2]; sub(/\.$/, "", r)
    v = (p[1] == "ok" ? r : "FAILED: " r) sprintf(" (%.1f s)", $6)
  }
  cell[$2, $3, $4] = v; secs[$2, $3, $4] = ($5 == "ok") ? $6 : 0
}
END {
  print "| Topology | anydbver 1st | anydbver 2nd | dbLaunch 1st | dbLaunch 2nd | Speedup (2nd) | dbLaunch verify |"
  print "|---|---|---|---|---|---|---|"
  for (i = 1; i <= n; i++) {
    t = order[i]; a = secs[t, "any", 2]; d = secs[t, "dbl", 2]
    x = (a > 0 && d > 0) ? sprintf("%.0fx", a / d) : "n/a"
    printf "| %s | %s | %s | %s | %s | %s | %s |\n", t,
      cell[t, "any", 1], cell[t, "any", 2], cell[t, "dbl", 1], cell[t, "dbl", 2], x, cell[t, "dbl", "verify"]
  }
}' "$1"
