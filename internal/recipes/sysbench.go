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

// sysbench and Percona XtraBackup.
//
// sysbench installs the tool. With oltprw it prepares the oltp_read_write
// tables in database sbtest on the MySQL server given by mysql= (this
// node when omitted), as root with the database password, and writes
// /usr/local/bin/run_sysbench.sh, as anydbver does. anydbver sizes the
// table set by the host's CPU count; dblaunch uses 4 tables of 100,000
// rows and 4 threads everywhere, so a deploy is the same on any host.
func init() {
	register("sysbench", Recipe{Image: sysbenchImage, Steps: sysbenchSteps, Checks: sysbenchChecks})
	register("percona-xtrabackup", Recipe{Image: xtrabackupImage, Checks: xtrabackupChecks})
}

const sysbenchTables, sysbenchRows = 4, 100000

func sysbenchImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	pkgs := append([]string(nil), r.Packages...)
	if !hasMySQLServer(n) {
		pkgs = append(pkgs, mysqlClientPackage(o))
	}
	return images.Install{Repo: r.Repo, Packages: pkgs}, nil
}

func sysbenchTarget(n *plan.Node, c *plan.Component) string {
	if t := c.Get("mysql"); t != "" {
		return t
	}
	return n.Name
}

func sysbenchArgs(n *plan.Node, c *plan.Component) string {
	port := c.Get("port")
	if port == "" {
		port = "3306"
	}
	return fmt.Sprintf("--db-driver=mysql --mysql-host=%s --mysql-port=%s --mysql-user=%s --mysql-password=%s --mysql-db=sbtest --tables=%d --table-size=%d --threads=%d --report-interval=2",
		sysbenchTarget(n, c), port, shellQuote(c.Get("user")), shellQuote(c.Get("password")), sysbenchTables, sysbenchRows, sysbenchTables)
}

func sysbenchSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	if !c.Has("oltprw") {
		return
	}
	target := sysbenchTarget(n, c)
	deps := []string{BootStep(n.Name)}
	if tc := componentOf(x.Node(target), func(kw string) bool { return isMySQLServer(kw) || isMariaDB(kw) }); tc != nil {
		deps = append(deps, StepID(target, tc.Keyword, "configure"))
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "prepare"), Node: n.Name, Deps: deps, Timeout: 10 * time.Minute,
		Run: func(ctx context.Context) error {
			port := c.Get("port")
			if port == "" {
				port = "3306"
			}
			args := sysbenchArgs(n, c)
			script := fmt.Sprintf(`export MYSQL_PWD=%[1]s
ok=0
for i in $(seq 1 600); do mysql -h %[2]s -P %[3]s -u%[4]s -e 'SELECT 1' >/dev/null 2>&1 && { ok=1; break; }; sleep 0.2; done
[ $ok = 1 ] || { echo "MySQL on %[2]s:%[3]s does not answer"; exit 1; }
mysql -h %[2]s -P %[3]s -u%[4]s -e 'CREATE DATABASE IF NOT EXISTS sbtest'
lua=/usr/share/sysbench/oltp_read_write.lua
sysbench %[5]s $lua prepare >/tmp/dblaunch-sysbench-prepare.log 2>&1 || { tail -15 /tmp/dblaunch-sysbench-prepare.log; exit 1; }
cat > /usr/local/bin/run_sysbench.sh <<DBLAUNCH_SB
#!/bin/sh
exec sysbench %[5]s --time=60 $lua run "\$@"
DBLAUNCH_SB
chmod +x /usr/local/bin/run_sysbench.sh
`, shellQuote(c.Get("password")), target, port, shellQuote(c.Get("user")), args)
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

func sysbenchChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	checks := []Check{{Name: "sysbench runs", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "sysbench --version >/dev/null")
		return err
	}}}
	if c.Has("oltprw") {
		checks = append(checks, Check{Name: "a 2 s oltp_read_write run on sbtest", Run: func(ctx context.Context) error {
			out, err := x.Exec(ctx, n.Name, "/usr/local/bin/run_sysbench.sh --time=2 --report-interval=0 2>&1 | grep -E 'transactions:' || true")
			if err != nil {
				return err
			}
			if !strings.Contains(out, "transactions:") {
				return fmt.Errorf("no transactions in the run")
			}
			return nil
		}})
	}
	return checks
}

// ---- Percona XtraBackup ----

// xtrabackupPackage returns the unpinned XtraBackup package and Percona
// repository that match a MySQL server series, for pxb without a version
// next to a server: the backup tool must match the server it copies.
func xtrabackupPackage(series string) (repo, pkg string) {
	switch {
	case strings.HasPrefix(series, "5.7"):
		return "pxb-24", "percona-xtrabackup-24"
	case strings.HasPrefix(series, "8.0"):
		return "pxb-80", "percona-xtrabackup-80"
	case strings.HasPrefix(series, "8.4"):
		return "pxb-84-lts", "percona-xtrabackup-84"
	case strings.HasPrefix(series, "9.7"):
		return "pxb-97-lts", "percona-xtrabackup-97"
	}
	return "", ""
}

func xtrabackupImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	if srv := componentOf(n, isMySQLServer); srv != nil && srv.Release != nil && (c.Spec == "" || c.Spec == "latest") {
		// PXC 8.0+ keeps its SST copy of XtraBackup in /usr/bin/pxc_extra,
		// off the PATH, so pxb installs the series package as with PS.
		if repoName, pkg := xtrabackupPackage(srv.Release.Series); pkg != "" && majorMinor(r.Series) != majorMinor(srv.Release.Series) {
			repos := perconaDeps(r.Repo, repoName)
			if len(repos) < 2 {
				return images.Install{}, fmt.Errorf("pxb: no repository for %s", repoName)
			}
			// perconaDeps adds telemetry first; the pxb repository follows.
			return images.Install{Repo: repos[1], Repos: repos[:1], Packages: []string{pkg}}, nil
		}
	}
	return images.Install{Repo: r.Repo, Repos: perconaDeps(r.Repo), Packages: r.Packages}, nil
}

func xtrabackupChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	checks := []Check{{Name: "xtrabackup runs", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "xtrabackup --version >/dev/null 2>&1")
		return err
	}}}
	srv := componentOf(n, isMySQLServer)
	if srv == nil || srv.Get("start-db") == "0" {
		return checks
	}
	return append(checks, Check{Name: "a full backup of the local server prepares", Run: func(ctx context.Context) error {
		script := fmt.Sprintf(`d=$(mktemp -d /tmp/dblaunch-pxb.XXXXXX)
trap 'rm -rf "$d"' EXIT
xtrabackup --backup --user=root --password=%s --target-dir="$d" >/tmp/dblaunch-pxb.log 2>&1 || { tail -15 /tmp/dblaunch-pxb.log; exit 1; }
xtrabackup --prepare --target-dir="$d" >>/tmp/dblaunch-pxb.log 2>&1 || { tail -15 /tmp/dblaunch-pxb.log; exit 1; }
grep -q 'backup_type = full-prepared' "$d/xtrabackup_checkpoints"
`, shellQuote(srv.Get("password")))
		_, err := x.Exec(ctx, n.Name, script)
		return err
	}})
}

// majorMinor returns the first two parts of a version: "8.4" of "8.4.3".
func majorMinor(v string) string {
	p := strings.SplitN(v, ".", 3)
	if len(p) < 2 {
		return v
	}
	return p[0] + "." + p[1]
}
