package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
)

// ProxySQL (percona-proxysql:master=nodeN) in front of an async
// replication topology, wired as anydbver wires it: admin on 6032 as
// admin/secret (radmin/secret for clustering), traffic on 6033 as the
// database user, the source in writer hostgroup 1 and its replicas (set
// read_only) in reader hostgroup 2, SELECTs to the readers except SELECT
// ... FOR UPDATE, and the monitor user repl with the database password.
// Unlike anydbver, dblaunch waits for the source and the replicas, so the
// result does not depend on timing.
func init() {
	register("percona-proxysql", Recipe{Image: proxysqlImage, Steps: proxysqlSteps, Checks: proxysqlChecks})
	register("percona-orchestrator", Recipe{Image: orchestratorImage, Steps: orchestratorSteps, Checks: orchestratorChecks})
}

func isMySQLServer(kw string) bool { return isMySQLFamily(kw) || isPXC(kw) }

// mysqlClientPackage is the OS package of a mysql command line client,
// for nodes that run a MySQL tool but no server.
func mysqlClientPackage(o images.OS) string {
	switch {
	case o.Name == "el7":
		return "mariadb"
	case o.Name == "el10":
		// EL 10 names the client after its series.
		return "mysql8.4"
	case o.Family == images.FamilyEL:
		return "mysql"
	case o.Family == images.FamilyDebian:
		return "default-mysql-client"
	}
	return "mysql-client"
}

func hasMySQLServer(n *plan.Node) bool {
	return componentOf(n, isMySQLServer) != nil || componentOf(n, isMariaDB) != nil
}

func proxysqlImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	pkgs := append([]string(nil), r.Packages...)
	if !hasMySQLServer(n) {
		pkgs = append(pkgs, mysqlClientPackage(o))
	}
	return images.Install{Repo: r.Repo, Packages: pkgs,
		Post: []string{"systemctl disable proxysql 2>/dev/null || true"}}, nil
}

// mysqlTopology returns the server keyword of a source node, its direct
// replicas, and the steps after which all of them replicate.
func mysqlTopology(x *Ctx, src string) (srcKw string, replicas, deps []string) {
	sc := componentOf(x.Node(src), isMySQLServer)
	if sc == nil {
		return "", nil, nil
	}
	deps = append(deps, StepID(src, sc.Keyword, "configure"))
	for _, n := range x.Plan.Nodes {
		rc := componentOf(n, isMySQLServer)
		if rc == nil || asyncReplicaOf(n, src) != rc {
			continue
		}
		replicas = append(replicas, n.Name)
		deps = append(deps, StepID(n.Name, rc.Keyword, "replicate"))
	}
	return sc.Keyword, replicas, deps
}

const proxysqlAdmin = "mysql -h127.0.0.1 -P6032 -uadmin -p" + keywords.DefaultPassword + " -N"

// proxysqlCreds sets the admin logins: admin for local use, radmin for
// ProxySQL clustering, both with the default password.
const proxysqlCreds = "UPDATE global_variables SET variable_value='admin:" + keywords.DefaultPassword + ";radmin:" + keywords.DefaultPassword + "' WHERE variable_name='admin-admin_credentials';\n" +
	"UPDATE global_variables SET variable_value='radmin' WHERE variable_name='admin-cluster_username';\n" +
	"UPDATE global_variables SET variable_value='" + keywords.DefaultPassword + "' WHERE variable_name='admin-cluster_password';\n"

func proxysqlSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	src := c.Get("master")
	user, pass := c.Get("user"), c.Get("password")
	// enable fails on Debian 12: the unit's Alias=proxysql is refused by
	// systemd 252, and the package's preset already enabled it.
	start := `systemctl enable proxysql >/dev/null 2>&1 || true
systemctl start proxysql || { journalctl -u proxysql --no-pager | tail -15; exit 1; }
# A new ProxySQL answers as admin/admin until its credentials are set.
for i in $(seq 1 300); do
  ` + proxysqlAdmin + ` -e 'SELECT 1' >/dev/null 2>&1 && break
  if mysql -h127.0.0.1 -P6032 -uadmin -padmin -N -e 'SELECT 1' >/dev/null 2>&1; then
    mysql -h127.0.0.1 -P6032 -uadmin -padmin -N <<'DBLAUNCH_CREDS'
` + proxysqlCreds + `LOAD ADMIN VARIABLES TO RUNTIME; SAVE ADMIN VARIABLES TO DISK;
DBLAUNCH_CREDS
  fi
  sleep 0.1
done
` + proxysqlAdmin + ` -e 'SELECT 1' >/dev/null
`
	if src == "" {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error { _, err := x.Exec(ctx, n.Name, start); return err }})
		return
	}
	srcKw, replicas, deps := mysqlTopology(x, src)
	if srcKw == "" || componentOf(x.Node(src), isMySQLServer).Get("start-db") == "0" {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error {
				return noServerErr(x, src, "ProxySQL")
			}})
		return
	}
	servers := append([]string{src}, replicas...)
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: append(deps, BootStep(n.Name)), Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			// The monitor user replicates from the source to its replicas.
			// mysql_native_password when the server still has it.
			mon := fmt.Sprintf(`mysql <<'DBLAUNCH_SQL' 2>/dev/null || mysql <<'DBLAUNCH_SQL2'
CREATE USER IF NOT EXISTS 'repl'@'%%' IDENTIFIED WITH mysql_native_password BY %[1]s;
GRANT REPLICATION CLIENT ON *.* TO 'repl'@'%%';
DBLAUNCH_SQL
CREATE USER IF NOT EXISTS 'repl'@'%%' IDENTIFIED BY %[1]s;
GRANT REPLICATION CLIENT ON *.* TO 'repl'@'%%';
DBLAUNCH_SQL2
`, sqlString(pass))
			// The topology as it is now: on a rerun (playbook) after a
			// failover or switchover, the primary may not be src.
			primary := mysqlCurrentPrimary(ctx, x, src, servers)
			readers := without(servers, primary)
			if _, err := x.Exec(ctx, primary, mon); err != nil {
				return err
			}
			for _, r := range readers {
				if _, err := x.Exec(ctx, r, readOnlyScript); err != nil {
					if _, down := x.Exec(ctx, r, "mysql -N -e 'SELECT 1'"); down != nil {
						continue // an old primary that is down: ProxySQL shuns it
					}
					return err
				}
			}
			var sql strings.Builder
			sql.WriteString("UPDATE global_variables SET variable_value='repl' WHERE variable_name='mysql-monitor_username';\n")
			fmt.Fprintf(&sql, "UPDATE global_variables SET variable_value=%s WHERE variable_name='mysql-monitor_password';\n", sqlString(pass))
			sql.WriteString("UPDATE global_variables SET variable_value='200' WHERE variable_name IN ('mysql-monitor_read_only_interval','mysql-monitor_replication_lag_interval');\n")
			sql.WriteString("UPDATE global_variables SET variable_value='100' WHERE variable_name='admin-cluster_check_status_frequency';\n")
			sql.WriteString("DELETE FROM mysql_users; DELETE FROM mysql_servers; DELETE FROM mysql_replication_hostgroups; DELETE FROM mysql_query_rules;\n")
			fmt.Fprintf(&sql, "INSERT INTO mysql_users (username, password, default_hostgroup) VALUES (%s, %s, 1);\n", sqlString(user), sqlString(pass))
			sql.WriteString("INSERT INTO mysql_replication_hostgroups (writer_hostgroup, reader_hostgroup, comment) VALUES (1, 2, 'dblaunch');\n")
			fmt.Fprintf(&sql, "INSERT INTO mysql_servers (hostgroup_id, hostname, port) VALUES (1, %s, 3306);\n", sqlString(primary))
			for _, r := range readers {
				fmt.Fprintf(&sql, "INSERT INTO mysql_servers (hostgroup_id, hostname, port) VALUES (2, %s, 3306);\n", sqlString(r))
			}
			sql.WriteString("INSERT INTO mysql_query_rules (rule_id, active, match_digest, destination_hostgroup, apply) VALUES (1, 1, '^SELECT .* FOR UPDATE', 1, 1), (2, 1, '^SELECT .*', 2, 1);\n")
			for _, what := range []string{"MYSQL USERS", "MYSQL SERVERS", "MYSQL QUERY RULES", "MYSQL VARIABLES", "ADMIN VARIABLES"} {
				fmt.Fprintf(&sql, "LOAD %s TO RUNTIME; SAVE %s TO DISK;\n", what, what)
			}
			script := start + proxysqlAdmin + " <<'DBLAUNCH_SQL'\n" + sql.String() + "DBLAUNCH_SQL\n"
			if _, err := x.Exec(ctx, n.Name, script); err != nil {
				return err
			}
			return proxysqlVerify(ctx, x, n.Name, c, primary, readers)
		},
	})
}

// noServerErr explains why src cannot serve a proxy or a tool.
func noServerErr(x *Ctx, src, tool string) error {
	if sc := componentOf(x.Node(src), isMySQLServer); sc != nil {
		return fmt.Errorf("%s has start-db=0: its MySQL server does not run for %s", src, tool)
	}
	return fmt.Errorf("%s runs no MySQL server for %s", src, tool)
}

// readOnlyScript makes a replica read-only for good: ProxySQL's
// mysql_replication_hostgroups moves a server with read_only off to the
// writer hostgroup, which SET GLOBAL alone does after a restart. SET
// PERSIST on MySQL 8.0+; MySQL 5.7 and MariaDB have no SET PERSIST and get
// read_only=1 in an option file next to dbLaunch's.
const readOnlyScript = `mysql -e 'SET PERSIST read_only=1' 2>/dev/null && exit 0
mysql -e 'SET GLOBAL read_only=1' || exit 1
d=
for f in /etc/mysql/mysql.conf.d/zz-dblaunch.cnf /etc/mysql/mariadb.conf.d/zz-dblaunch.cnf /etc/mysql/conf.d/zz-dblaunch.cnf /etc/my.cnf.d/zz-dblaunch.cnf; do
  [ -f "$f" ] && { d=$(dirname "$f"); break; }
done
if [ -z "$d" ]; then
  for c in /etc/mysql/conf.d /etc/my.cnf.d /etc/mysql/mariadb.conf.d; do [ -d "$c" ] && { d=$c; break; }; done
fi
[ -n "$d" ] || { echo "no option file directory for read_only=1"; exit 1; }
printf '[mysqld]
read_only=1
' > "$d/zz-dblaunch-read-only.cnf"
`

// without returns list without s.
func without(list []string, s string) []string {
	var out []string
	for _, l := range list {
		if l != s {
			out = append(out, l)
		}
	}
	return out
}

// proxysqlVerify proves writes reach the primary and reads a replica
// through port 6033.
func proxysqlVerify(ctx context.Context, x *Ctx, node string, c *plan.Component, src string, replicas []string) error {
	q := fmt.Sprintf("MYSQL_PWD=%s mysql -h127.0.0.1 -P6033 -u%s -N", shellQuote(c.Get("password")), shellQuote(c.Get("user")))
	return waitFor(ctx, time.Minute, 500*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, node, q+` -e "SELECT @@report_host FOR UPDATE" 2>&1`)
		if err != nil || strings.TrimSpace(out) != src {
			return false, "writer: " + strings.TrimSpace(out), nil
		}
		if len(replicas) == 0 {
			return true, "", nil
		}
		out, err = x.Exec(ctx, node, q+` -e "SELECT @@report_host" 2>&1`)
		got := strings.TrimSpace(out)
		for _, r := range replicas {
			if err == nil && got == r {
				return true, "", nil
			}
		}
		return false, "reader: " + got, nil
	})
}

func proxysqlChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	src := c.Get("master")
	if src == "" {
		return []Check{{Name: "ProxySQL admin answers on 6032", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, proxysqlAdmin+" -e 'SELECT 1' >/dev/null")
			return err
		}}}
	}
	_, replicas, _ := mysqlTopology(x, src)
	servers := append([]string{src}, replicas...)
	return []Check{{Name: "queries through 6033 reach the writer and the readers", Run: func(ctx context.Context) error {
		primary := mysqlCurrentPrimary(ctx, x, src, servers)
		return proxysqlVerify(ctx, x, n.Name, c, primary, without(servers, primary))
	}}}
}

// ---- Orchestrator ----

func orchestratorImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	return images.Install{Repo: r.Repo, Packages: append([]string{"jq"}, r.Packages...),
		Post: []string{"systemctl disable orchestrator 2>/dev/null || true"}}, nil
}

// Orchestrator (percona-orchestrator:master=nodeN) with the SQLite
// backend and the topology user of the database, as anydbver configures
// it. Every node of the source's topology is discovered explicitly
// (anydbver discovers the source only and waits without a timeout).
func orchestratorSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	src := c.Get("master")
	deps := []string{BootStep(n.Name)}
	var replicas []string
	if src != "" {
		var srcKw string
		srcKw, replicas, deps = mysqlTopology(x, src)
		if srcKw == "" || componentOf(x.Node(src), isMySQLServer).Get("start-db") == "0" {
			g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
				Run: func(context.Context) error {
					return noServerErr(x, src, "Orchestrator")
				}})
			return
		}
		deps = append(deps, BootStep(n.Name))
	}
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`d=/usr/local/orchestrator
sample=$d/orchestrator-sample-sqlite.conf.json
[ -f "$sample" ] || { echo "no $sample in the package"; exit 1; }
jq --arg u %s --arg p %s '.MySQLTopologyUser=$u | .MySQLTopologyPassword=$p | .HostnameResolveMethod="none" | .MySQLHostnameResolveMethod="@@report_host" | .InstancePollSeconds=1' "$sample" > $d/orchestrator.conf.json
if ! systemctl cat orchestrator >/dev/null 2>&1; then
# The Debian and Ubuntu packages ship no unit.
cat > /etc/systemd/system/orchestrator.service <<'DBLAUNCH_UNIT'
[Unit]
Description=Orchestrator (dblaunch)
After=network-online.target
[Service]
WorkingDirectory=/usr/local/orchestrator
ExecStart=/usr/local/orchestrator/orchestrator --config=/usr/local/orchestrator/orchestrator.conf.json http
Restart=on-failure
[Install]
WantedBy=multi-user.target
DBLAUNCH_UNIT
systemctl daemon-reload
fi
systemctl enable --now orchestrator >/dev/null 2>&1 || { journalctl -u orchestrator --no-pager | tail -15; exit 1; }
for i in $(seq 1 300); do curl -m 15 -sf http://127.0.0.1:3000/api/clusters >/dev/null && break; sleep 0.1; done
`, shellQuote(c.Get("user")), shellQuote(c.Get("password")))
			if _, err := x.Exec(ctx, n.Name, script); err != nil {
				return err
			}
			if src == "" {
				return nil
			}
			return orchestratorDiscover(ctx, x, n.Name, append([]string{src}, replicas...))
		},
	})
}

// orchestratorDiscover discovers every instance and waits until the API
// lists them all.
func orchestratorDiscover(ctx context.Context, x *Ctx, node string, instances []string) error {
	return waitFor(ctx, 2*time.Minute, time.Second, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, node, "curl -m 15 -sf http://127.0.0.1:3000/api/all-instances | jq -r '.[].Key.Hostname' 2>/dev/null || true")
		if err != nil {
			return false, "", err
		}
		seen := map[string]bool{}
		for _, h := range strings.Fields(out) {
			seen[h] = true
		}
		var missing []string
		for _, i := range instances {
			if !seen[i] {
				missing = append(missing, i)
				_, _ = x.Exec(ctx, node, "curl -m 15 -sf http://127.0.0.1:3000/api/discover/"+i+"/3306 >/dev/null || true")
			}
		}
		if len(missing) == 0 {
			return true, "", nil
		}
		return false, fmt.Sprintf("not discovered yet: %v", missing), nil
	})
}

func orchestratorChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	src := c.Get("master")
	if src == "" {
		return []Check{{Name: "Orchestrator API answers on 3000", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, "curl -m 15 -sf http://127.0.0.1:3000/api/clusters >/dev/null")
			return err
		}}}
	}
	_, replicas, _ := mysqlTopology(x, src)
	all := append([]string{src}, replicas...)
	return []Check{{Name: fmt.Sprintf("Orchestrator lists %d instances", len(all)), Run: func(ctx context.Context) error {
		return orchestratorDiscover(ctx, x, n.Name, all)
	}}}
}
