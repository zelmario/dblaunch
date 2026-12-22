package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/catalog"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// MySQL family: Percona Server and MySQL Community share one recipe.
func init() {
	r := Recipe{Image: mysqlImage, Steps: mysqlSteps, Checks: mysqlChecks}
	register("percona-server", r)
	register("mysql", r)
}

// isMySQLFamily reports whether a keyword runs a MySQL-compatible server.
func isMySQLFamily(kw string) bool { return kw == "percona-server" || kw == "mysql" || kw == "alisql" }

func mysqlImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	pkgs := withKerberosClient(c, o, r.Packages)
	if c.Get("rocksdb") != "" {
		pkgs = append(pkgs, r.Extras["rocksdb"]...)
	}
	if c.Get("group-replication") != "" || c.Get("mysql-router") != "" {
		pkgs = append(pkgs, r.Extras["mysql-shell"]...)
	}
	if c.Get("mysql-router") != "" {
		pkgs = append(pkgs, r.Extras["mysql-router"]...)
	}
	var repos []catalog.Repo
	if c.Keyword == "mysql" && (c.Get("group-replication") != "" || c.Get("mysql-router") != "") {
		// Oracle ships MySQL Shell (for the InnoDB Cluster metadata) and
		// Router in its tools repositories on EL, and in the server's own
		// component on apt, at their own versions: take the newest there.
		if r.Repo.Kind == "rpm" {
			tools, err := mysqlToolsRepo(r.Repo)
			if err != nil {
				return images.Install{}, err
			}
			repos = append(repos, tools)
		}
		if len(r.Extras["mysql-shell"]) == 0 {
			pkgs = append(pkgs, "mysql-shell")
		}
		if c.Get("mysql-router") != "" && len(r.Extras["mysql-router"]) == 0 {
			pkgs = append(pkgs, "mysql-router-community")
		}
	}
	// Initialize the data directory in the image, so a deploy only starts
	// the server. Each node gets its own server UUID at first start.
	post := []string{"if [ ! -d /var/lib/mysql/mysql ]; then " +
		"mysqld --initialize-insecure --user=mysql --datadir=/var/lib/mysql; fi && " +
		"rm -f /var/lib/mysql/auto.cnf",
		// The server starts only once its node configuration is written.
		disableUnits("mysqld.service", "mysql.service")}
	return images.Install{Repo: r.Repo, Repos: append(perconaDeps(r.Repo), repos...), Packages: pkgs, Post: post}, nil
}

// mysqlVersion returns the server version of a component, for SQL
// dialect choices.
func mysqlVersion(c *plan.Component) string {
	if c.Release != nil {
		return c.Release.Version
	}
	return c.Spec
}

func atLeast(v, min string) bool { return catalog.CompareVersions(v, min) >= 0 }

// mysqlToolsRepo returns the repo.mysql.com tools repository that goes
// with a server repository on EL.
func mysqlToolsRepo(r catalog.Repo) (catalog.Repo, error) {
	tools := map[string]string{
		"mysql-8.4-community":        "mysql-tools-8.4-community",
		"mysql-9.7-community":        "mysql-tools-9.7-community",
		"mysql-innovation-community": "mysql-tools-innovation-community",
		"mysql-8.0-community":        "mysql-tools-community",
		"mysql-5.7-community":        "mysql-tools-community",
	}
	for server, t := range tools {
		if strings.Contains(r.BaseURL, "/yum/"+server+"/") {
			r.BaseURL = strings.Replace(r.BaseURL, "/yum/"+server+"/", "/yum/"+t+"/", 1)
			r.Name, r.Module = t, ""
			return r, nil
		}
	}
	return r, fmt.Errorf("mysql: no MySQL tools repository for %s", r.BaseURL)
}

func mysqlConfig(n *plan.Node, c *plan.Component) string {
	v := mysqlVersion(c)
	var b strings.Builder
	b.WriteString("[mysqld]\nbind-address=0.0.0.0\ninnodb_buffer_pool_size=512M\n")
	fmt.Fprintf(&b, "server_id=%d\nreport_host=%s\n", n.Index+1, n.Name)
	b.WriteString("log-bin=mysqld-bin\n")
	if c.Has("nogtid") {
		b.WriteString("gtid_mode=OFF\nenforce_gtid_consistency=OFF\n")
	} else {
		b.WriteString("gtid_mode=ON\nenforce_gtid_consistency=ON\n")
	}
	if atLeast(v, "8.0.26") {
		b.WriteString("log_replica_updates=ON\n")
	} else {
		b.WriteString("log_slave_updates=ON\n")
	}
	// Test environments do not report to Percona.
	b.WriteString("loose-percona_telemetry_disable=1\n")
	if atLeast(v, "8.4") {
		// Old clients and tools still use mysql_native_password.
		b.WriteString("loose-mysql_native_password=ON\n")
	}
	if c.Has("group-replication") {
		b.WriteString(grConfig(n, c, v))
	}
	if c.Keyword == "alisql" {
		b.WriteString(alisqlConfig(c))
	}
	return b.String()
}

func mysqlSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	if isRouterNode(c) {
		routerSteps(g, x, n, c)
		return
	}
	user, pass := c.Get("user"), c.Get("password")
	configure := StepID(n.Name, c.Keyword, "configure")
	sqlLoadSteps(g, x, n, c, []string{configure})
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			script := mysqlConfigureScript(n, c, pass)
			if c.Has("group-replication") {
				script = grFillConfig(script, x, n, c)
			}
			script, err := withOptsFileCnf(script, c)
			if err != nil {
				return err
			}
			if c.Get("rocksdb") != "" {
				// As anydbver: load the MyRocks engine with Percona's tool.
				script += fmt.Sprintf("mysql -N -e \"SELECT 1 FROM information_schema.ENGINES WHERE ENGINE='ROCKSDB' AND SUPPORT IN ('YES','DEFAULT')\" | grep -q 1 || ps-admin --enable-rocksdb -uroot -p%s\n", shellQuote(pass))
			}
			_, err = x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if c.Has("group-replication") {
		if c.Get("start-db") != "0" {
			grSteps(g, x, n, c)
		}
		return
	}
	src := c.Get("master")
	if src == "" {
		return
	}
	srcComp := mysqlComponent(x.Node(src))
	if srcComp == nil {
		// A replica of a PXC cluster member.
		srcComp = pxcComponent(x.Node(src))
	}
	if srcComp == nil {
		// plan validation guarantees a node; it may have no MySQL server.
		g.Add(engine.Step{ID: StepID(n.Name, c.Keyword, "replicate"), Node: n.Name, Deps: []string{configure},
			Run: func(context.Context) error { return fmt.Errorf("%s runs no MySQL server to replicate from", src) }})
		return
	}
	replicate := StepID(n.Name, c.Keyword, "replicate")
	repDeps := []string{configure, StepID(src, srcComp.Keyword, "configure")}
	g.Add(engine.Step{
		ID: replicate, Node: n.Name, Timeout: 2 * time.Minute, Deps: repDeps,
		Run: func(ctx context.Context) error {
			return mysqlReplicate(ctx, x, n.Name, src, c, user, pass)
		},
	})
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Timeout: 4 * time.Minute,
		Deps: []string{replicate},
		Run: func(ctx context.Context) error {
			return mysqlVerifyReplication(ctx, x, src, n.Name)
		},
	})
}

func mysqlComponent(n *plan.Node) *plan.Component {
	if n == nil {
		return nil
	}
	for _, c := range n.Components {
		if isMySQLFamily(c.Keyword) {
			return c
		}
	}
	return nil
}

func mysqlConfigureScript(n *plan.Node, c *plan.Component, pass string) string {
	start := c.Get("start-db") != "0"
	var b strings.Builder
	b.WriteString(`svc=mysqld; systemctl cat mysqld.service >/dev/null 2>&1 || svc=mysql
if [ -d /etc/mysql/mysql.conf.d ]; then f=/etc/mysql/mysql.conf.d/zz-dblaunch.cnf
elif [ -d /etc/mysql/conf.d ]; then f=/etc/mysql/conf.d/zz-dblaunch.cnf
else
  mkdir -p /etc/my.cnf.d
  grep -qs '^!includedir /etc/my.cnf.d' /etc/my.cnf || echo '!includedir /etc/my.cnf.d' >> /etc/my.cnf
  f=/etc/my.cnf.d/zz-dblaunch.cnf
fi
cat > "$f" <<'DBLAUNCH_CNF'
`)
	b.WriteString(mysqlConfig(n, c))
	b.WriteString("DBLAUNCH_CNF\n")
	if !start {
		return b.String()
	}
	b.WriteString(`systemctl enable --now "$svc" >/dev/null 2>&1 || { systemctl status "$svc" --no-pager -l | tail -20; exit 1; }
for i in $(seq 1 600); do mysqladmin --no-defaults -uroot ping >/dev/null 2>&1 && break; sleep 0.1; done
if [ ! -f /root/.my.cnf ]; then
mysql --no-defaults -uroot <<'DBLAUNCH_SQL'
SET sql_log_bin=0;
`)
	fmt.Fprintf(&b, "ALTER USER 'root'@'localhost' IDENTIFIED WITH %s BY %s;\n", rootAuthPlugin(mysqlVersion(c)), sqlString(pass))
	fmt.Fprintf(&b, "CREATE USER IF NOT EXISTS 'root'@'%%' IDENTIFIED BY %s;\n", sqlString(pass))
	b.WriteString("GRANT ALL PRIVILEGES ON *.* TO 'root'@'%' WITH GRANT OPTION;\n")
	b.WriteString(mysqlUserSQL(c.Get("user"), pass, false))
	b.WriteString("DBLAUNCH_SQL\n")
	fmt.Fprintf(&b, "printf '[client]\\nuser=root\\npassword=%%s\\n' %s > /root/.my.cnf\n", shellQuote(`"`+pass+`"`))
	b.WriteString("chmod 600 /root/.my.cnf\nfi\n")
	return b.String()
}

// rootAuthPlugin names root's password plugin. Debian and Ubuntu packages
// create root@localhost with auth_socket, which ignores the password, so
// clients running as another OS user (pmm-agent) cannot log in as root.
func rootAuthPlugin(v string) string {
	if atLeast(v, "8.0") {
		return "caching_sha2_password"
	}
	return "mysql_native_password"
}

// mysqlUserSQL creates user= when it is not root, with root's privileges:
// replication, proxies and tools connect as that user.
func mysqlUserSQL(user, pass string, mariadb bool) string {
	if user == "" || user == "root" {
		return ""
	}
	var b strings.Builder
	for _, h := range []string{"%", "localhost"} {
		if mariadb {
			fmt.Fprintf(&b, "GRANT ALL PRIVILEGES ON *.* TO %s@'%s' IDENTIFIED BY %s WITH GRANT OPTION;\n", sqlString(user), h, sqlString(pass))
			continue
		}
		fmt.Fprintf(&b, "CREATE USER IF NOT EXISTS %s@'%s' IDENTIFIED BY %s;\n", sqlString(user), h, sqlString(pass))
		fmt.Fprintf(&b, "GRANT ALL PRIVILEGES ON *.* TO %s@'%s' WITH GRANT OPTION;\n", sqlString(user), h)
	}
	return b.String()
}

func mysqlReplicate(ctx context.Context, x *Ctx, replica, src string, c *plan.Component, user, pass string) error {
	v := mysqlVersion(c)
	if replicating(ctx, x, replica, replicaStatus(v)) {
		return nil // a rerun (playbook) of a replica that already works
	}
	var sql string
	switch {
	case c.Has("nogtid"):
		out, err := x.Exec(ctx, src, `mysql -N -e "SHOW BINARY LOG STATUS" 2>/dev/null || mysql -N -e "SHOW MASTER STATUS"`)
		if err != nil {
			return err
		}
		f := strings.Fields(out)
		if len(f) < 2 {
			return fmt.Errorf("%s: no binary log position: %q", src, out)
		}
		sql = changeSource(v, src, user, pass, fmt.Sprintf("%s=%s, %s=%s",
			kwSource(v, "LOG_FILE"), sqlString(f[0]), kwSource(v, "LOG_POS"), f[1]))
	default:
		sql = changeSource(v, src, user, pass, kwSource(v, "AUTO_POSITION")+"=1")
	}
	start := "START REPLICA;"
	if !atLeast(v, "8.0.22") {
		start = "START SLAVE;"
	}
	if _, err := x.Exec(ctx, replica, "mysql <<'DBLAUNCH_SQL'\n"+sql+"\n"+start+"\nDBLAUNCH_SQL\n"); err != nil {
		return err
	}
	return waitFor(ctx, 90*time.Second, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, replicaStatus(v))
		if err != nil {
			return false, "", err
		}
		io, sqlRun, lastErr := parseReplicaStatus(out)
		if io == "Yes" && sqlRun == "Yes" {
			return true, "", nil
		}
		return false, fmt.Sprintf("io=%s sql=%s %s", io, sqlRun, lastErr), nil
	})
}

func kwSource(v, s string) string {
	if atLeast(v, "8.0.23") {
		return "SOURCE_" + s
	}
	return "MASTER_" + s
}

func changeSource(v, src, user, pass, position string) string {
	head := "CHANGE REPLICATION SOURCE TO"
	if !atLeast(v, "8.0.23") {
		head = "CHANGE MASTER TO"
	}
	s := fmt.Sprintf("%s %s=%s, %s=%s, %s=%s, %s", head,
		kwSource(v, "HOST"), sqlString(src), kwSource(v, "USER"), sqlString(user),
		kwSource(v, "PASSWORD"), sqlString(pass), position)
	if atLeast(v, "8.0") {
		// caching_sha2_password over a connection without TLS needs the key.
		if atLeast(v, "8.0.23") {
			s += ", GET_SOURCE_PUBLIC_KEY=1"
		} else {
			s += ", GET_MASTER_PUBLIC_KEY=1"
		}
	}
	return s + ";"
}

// replicating tells whether a replica's IO and SQL threads both run.
func replicating(ctx context.Context, x *Ctx, replica, status string) bool {
	out, err := x.Exec(ctx, replica, status+" 2>/dev/null || true")
	if err != nil {
		return false
	}
	io, sqlRun, _ := parseReplicaStatus(out)
	return io == "Yes" && sqlRun == "Yes"
}

func replicaStatus(v string) string {
	if atLeast(v, "8.0.22") {
		return `mysql --vertical -e "SHOW REPLICA STATUS"`
	}
	return `mysql --vertical -e "SHOW SLAVE STATUS"`
}

func parseReplicaStatus(out string) (io, sql, lastErr string) {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "Replica_IO_Running", "Slave_IO_Running":
			io = v
		case "Replica_SQL_Running", "Slave_SQL_Running":
			sql = v
		case "Last_IO_Error", "Last_SQL_Error":
			if v != "" {
				lastErr += k + ": " + v + " "
			}
		}
	}
	return io, sql, strings.TrimSpace(lastErr)
}

// mysqlVerifyReplication proves replication works: a database created on
// the source appears on the replica. It is dropped afterwards.
func mysqlVerifyReplication(ctx context.Context, x *Ctx, src, replica string) error {
	db := "dblaunch_verify_" + replica
	if _, err := x.Exec(ctx, src, fmt.Sprintf("mysql -e 'CREATE DATABASE IF NOT EXISTS %s'", db)); err != nil {
		return err
	}
	// sysbench prepare on the source can put replicas a minute behind on
	// a busy host (ps-tools on a laptop missed a 30 s limit).
	err := waitFor(ctx, 3*time.Minute, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, fmt.Sprintf("mysql -N -e \"SHOW DATABASES LIKE '%s'\"", db))
		if err != nil {
			return false, "", err
		}
		return strings.TrimSpace(out) == db, "database not replicated yet", nil
	})
	if _, derr := x.Exec(ctx, src, fmt.Sprintf("mysql -e 'DROP DATABASE IF EXISTS %s'", db)); err == nil {
		err = derr
	}
	return err
}

func mysqlChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	if isRouterNode(c) {
		return routerChecks(x, n, c)
	}
	if c.Get("start-db") == "0" {
		return nil
	}
	checks := []Check{{
		Name: "root runs mysql without a password",
		Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, "mysql -N -e 'SELECT 1' >/dev/null")
			return err
		},
	}}
	if c.Get("kerberos-server") != "" {
		checks = append(checks, kerberosMySQLCheck(x, n))
	}
	if c.Get("rocksdb") != "" {
		checks = append(checks, Check{Name: "the ROCKSDB engine is available", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, "mysql -N -e \"SELECT 1 FROM information_schema.ENGINES WHERE ENGINE='ROCKSDB' AND SUPPORT IN ('YES','DEFAULT')\" | grep -q 1")
			return err
		}})
	}
	if c.Has("group-replication") {
		return append(checks, grChecks(x, n, c)...)
	}
	src := c.Get("master")
	if src == "" {
		return checks
	}
	v := mysqlVersion(c)
	return append(checks,
		Check{Name: "replica threads running from " + src, Run: func(ctx context.Context) error {
			out, err := x.Exec(ctx, n.Name, replicaStatus(v))
			if err != nil {
				return err
			}
			io, sql, lastErr := parseReplicaStatus(out)
			if io != "Yes" || sql != "Yes" {
				return fmt.Errorf("io=%s sql=%s %s", io, sql, lastErr)
			}
			return nil
		}},
		Check{Name: "a write on " + src + " reaches " + n.Name, Run: func(ctx context.Context) error {
			return mysqlVerifyReplication(ctx, x, src, n.Name)
		}},
	)
}
