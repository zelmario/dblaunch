package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// repmgr on PostgreSQL streaming replication, as in anydbver: the node
// without master= registers as primary, the others as standbys, and
// repmgrd runs on every node with automatic failover. repmgr is published
// by PGDG, so it needs pg (not ppg). The repmgr user is a superuser with
// the default password.
func init() {
	register("repmgr", Recipe{Image: repmgrImage, Steps: repmgrSteps, Checks: repmgrChecks})
}

func repmgrImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	pg := componentOf(n, isPostgres)
	if pg == nil || pg.Keyword != "postgresql" || pg.Release == nil {
		return images.Install{}, fmt.Errorf("repmgr needs pg (PostgreSQL from PGDG) on the same node")
	}
	maj := pgMajor(pg)
	pkg := "repmgr_" + maj
	if o.Family == images.FamilyDebian {
		pkg = "postgresql-" + maj + "-repmgr"
	}
	return images.Install{Repo: pg.Release.Repo, Packages: []string{pkg, "sudo"},
		Post: []string{disableUnits("repmgr-"+maj, "repmgrd")}}, nil
}

func repmgrConfScript(n *plan.Node, pg *plan.Component) string {
	return pgEnv(pgMajor(pg)) + fmt.Sprintf(`RC=/etc/repmgr/$MAJ/repmgr.conf; [ -d /etc/repmgr/$MAJ ] || RC=/etc/repmgr.conf
RB=$BIN/repmgr; [ -x "$RB" ] || RB=$(command -v repmgr)
cat > "$RC" <<DBLAUNCH_RC
node_id=%[1]d
node_name='%[2]s'
conninfo='host=%[2]s user=repmgr dbname=repmgr connect_timeout=2'
data_directory='$DATA'
pg_bindir='$BIN'
use_replication_slots=yes
failover=automatic
promote_command='$RB standby promote -f $RC --log-to-file'
follow_command='$RB standby follow -f $RC --log-to-file --upstream-node-id=%%n'
service_start_command='sudo systemctl start $SVC'
service_stop_command='sudo systemctl stop $SVC'
service_restart_command='sudo systemctl restart $SVC'
service_reload_command='sudo systemctl reload $SVC'
log_file='/var/log/repmgr/repmgr.log'
DBLAUNCH_RC
mkdir -p /var/log/repmgr; chown postgres: /var/log/repmgr "$RC"
printf 'postgres ALL=(root) NOPASSWD: /usr/bin/systemctl start %%s, /usr/bin/systemctl stop %%s, /usr/bin/systemctl restart %%s, /usr/bin/systemctl reload %%s\n' "$SVC" "$SVC" "$SVC" "$SVC" > /etc/sudoers.d/dblaunch-repmgr
chmod 440 /etc/sudoers.d/dblaunch-repmgr
grep -qs ':repmgr:' "$PGH/.pgpass" || printf '*:*:*:repmgr:%%s\n*:*:replication:repmgr:%%s\n' "$RPW" "$RPW" >> "$PGH/.pgpass"
chown postgres: "$PGH/.pgpass"; chmod 600 "$PGH/.pgpass"
`, 10+n.Index, n.Name)
}

func repmgrStartDaemon() string {
	return `if systemctl cat repmgr-$MAJ.service >/dev/null 2>&1; then systemctl enable --now repmgr-$MAJ >/dev/null 2>&1 || { journalctl -u repmgr-$MAJ --no-pager | tail -15; exit 1; }
else
  [ -f /etc/default/repmgrd ] && sed -i -e 's/^#\?REPMGRD_ENABLED=.*/REPMGRD_ENABLED=yes/' -e "s#^\#\?REPMGRD_CONF=.*#REPMGRD_CONF=$RC#" /etc/default/repmgrd
  systemctl enable --now repmgrd >/dev/null 2>&1 || { journalctl -u repmgrd --no-pager | tail -15; exit 1; }
fi
`
}

func repmgrSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	pg := componentOf(n, isPostgres)
	register := StepID(n.Name, c.Keyword, "register")
	if pg == nil {
		g.Add(engine.Step{ID: register, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return fmt.Errorf("repmgr needs pg on %s", n.Name) }})
		return
	}
	pass := pgPassword(pg)
	src := pg.Get("master")
	deps := []string{StepID(n.Name, pg.Keyword, "configure")}
	if src != "" {
		deps = append(deps, StepID(n.Name, pg.Keyword, "replicate"), StepID(src, c.Keyword, "register"))
	} else {
		// Register the primary once its replicas have copied it: a base
		// backup running meanwhile was cut off in tests.
		for _, m := range x.Plan.Nodes {
			if mp := componentOf(m, isPostgres); mp != nil && mp.Get("master") == n.Name && mp.Get("wal") != "logical" {
				deps = append(deps, StepID(m.Name, mp.Keyword, "replicate"))
			}
		}
	}
	g.Add(engine.Step{
		ID: register, Node: n.Name, Deps: deps, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, repmgrRegisterScript(x, n, pg, src, pass))
			return err
		},
	})
	if src != "" {
		return
	}
	// The primary lists every registered node once they all registered.
	var all []string
	size := 0
	for _, m := range x.Plan.Nodes {
		if hasKeyword(m, c.Keyword) && pgRoot(x, m.Name) == n.Name {
			all = append(all, StepID(m.Name, c.Keyword, "register"))
			size++
		}
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: all, Timeout: time.Minute,
		Run: func(ctx context.Context) error { return repmgrVerify(ctx, x, n.Name, pg, size) },
	})
}

// repmgrRegisterScript registers the node as primary, or as a standby
// of src, and starts repmgrd.
func repmgrRegisterScript(x *Ctx, n *plan.Node, pg *plan.Component, src, pass string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "RPW=%s\n", shellQuote(pass))
	b.WriteString(repmgrConfScript(n, pg))
	if src == "" {
		fmt.Fprintf(&b, `pg $BIN/psql -X -q -h /var/run/postgresql <<'DBLAUNCH_SQL'
DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'repmgr') THEN CREATE ROLE repmgr SUPERUSER LOGIN REPLICATION PASSWORD %s; END IF; END $$;
DBLAUNCH_SQL
pg $BIN/psql -X -q -h /var/run/postgresql -tAc "SELECT 1 FROM pg_database WHERE datname = 'repmgr'" | grep -q 1 || pg $BIN/createdb -h /var/run/postgresql -O repmgr repmgr
pg $RB -f "$RC" primary register --force >/tmp/dblaunch-repmgr.log 2>&1 || { cat /tmp/dblaunch-repmgr.log; exit 1; }
`, sqlString(pass))
	} else {
		// The replica streams as "walreceiver" unless primary_conninfo
		// names it, and repmgr then reports it as not attached.
		fmt.Fprintf(&b, `cur=$(pg $BIN/psql -X -h /var/run/postgresql -tAc "SHOW primary_conninfo")
case "$cur" in
*application_name=*) ;;
*) printf "ALTER SYSTEM SET primary_conninfo = :'ci';\n" | pg $BIN/psql -X -q -h /var/run/postgresql -v ON_ERROR_STOP=1 -v ci="$cur application_name=%[1]s"
   if [ "${MAJ%%%%.*}" -ge 13 ] 2>/dev/null; then pg $BIN/psql -X -q -h /var/run/postgresql -c "SELECT pg_reload_conf()" >/dev/null; else systemctl restart "$SVC"; fi
   ok=0
   for i in $(seq 1 100); do
     [ "$(pg $BIN/psql -X -h /var/run/postgresql -tAc "SELECT count(*) FROM pg_stat_wal_receiver WHERE status = 'streaming'" 2>/dev/null)" = 1 ] && { ok=1; break; }
     sleep 0.3
   done
   [ $ok = 1 ] || { echo "%[1]s does not stream after setting application_name"; exit 1; } ;;
esac
`, n.Name)
		// The upstream is the source: for a cascading replica, a
		// standby, which repmgr does not assume.
		fmt.Fprintf(&b, "UP=%d\n", 10+nodeIndex(x.Plan, src))
		b.WriteString(`ok=0
for i in $(seq 1 100); do pg $RB -f "$RC" standby register --force --upstream-node-id=$UP >/tmp/dblaunch-repmgr.log 2>&1 && { ok=1; break; }; sleep 0.3; done
[ $ok = 1 ] || { cat /tmp/dblaunch-repmgr.log; exit 1; }
`)
	}
	b.WriteString(repmgrStartDaemon())
	return b.String()
}

// pgRoot follows master= to the node without one.
func pgRoot(x *Ctx, name string) string {
	seen := map[string]bool{}
	for !seen[name] {
		seen[name] = true
		pg := componentOf(x.Node(name), isPostgres)
		if pg == nil || pg.Get("master") == "" {
			return name
		}
		name = pg.Get("master")
	}
	return name
}

func repmgrVerify(ctx context.Context, x *Ctx, node string, pg *plan.Component, size int) error {
	return waitFor(ctx, 45*time.Second, 500*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, node, pgEnv(pgMajor(pg))+`RC=/etc/repmgr/$MAJ/repmgr.conf; [ -f "$RC" ] || RC=/etc/repmgr.conf
RB=$BIN/repmgr; [ -x "$RB" ] || RB=$(command -v repmgr)
rc=0; pg $RB -f "$RC" cluster show --csv 2>&1 || rc=$?; echo "exit=$rc"
pg $RB -f "$RC" cluster show 2>&1 | grep -E 'WARNING|  - ' || true`)
		if err != nil {
			return false, "", err
		}
		// cluster show exits 25 when it finds an issue, such as a standby
		// that is not attached to its upstream.
		if !strings.Contains(out, "exit=0") {
			return false, "repmgr cluster show reports issues: " + strings.TrimSpace(out), nil
		}
		// --csv: node_id,upstream-ish status columns; count running nodes.
		running := 0
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			f := strings.Split(line, ",")
			if len(f) >= 2 && f[1] == "0" {
				running++
			}
		}
		if running >= size {
			return true, "", nil
		}
		return false, fmt.Sprintf("repmgr cluster show: %d of %d running: %s", running, size, strings.TrimSpace(out)), nil
	})
}

func repmgrChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	pg := componentOf(n, isPostgres)
	if pg == nil || pg.Get("master") != "" {
		return nil
	}
	size := 0
	for _, m := range x.Plan.Nodes {
		if hasKeyword(m, c.Keyword) && pgRoot(x, m.Name) == n.Name {
			size++
		}
	}
	return []Check{{Name: fmt.Sprintf("repmgr cluster show lists %d running nodes", size), Run: func(ctx context.Context) error {
		return repmgrVerify(ctx, x, n.Name, pg, size)
	}}}
}
