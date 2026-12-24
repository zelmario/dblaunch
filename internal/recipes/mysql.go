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
	if c.Keyword == "percona-server" && atLeast(r.Version, "8.0") {
		// The catalogue pins Percona's Shell and Router to the server
		// release, and Percona published none for many 8.0 releases (8.0.13
		// to 8.0.31 on most OSes): take the newest the repository has, as
		// the mysql keyword does, so InnoDB Cluster and Router still work.
		if (c.Has("group-replication") || c.Has("mysql-router")) && len(r.Extras["mysql-shell"]) == 0 {
			pkgs = append(pkgs, "percona-mysql-shell")
		}
		if c.Has("mysql-router") && len(r.Extras["mysql-router"]) == 0 {
			pkgs = append(pkgs, "percona-mysql-router")
		}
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
	// start-db=0 leaves the server configured and stopped: nothing that
	// needs it running (sql load, MyRocks, replication) can run.
	running := c.Get("start-db") != "0"
	if running {
		sqlLoadSteps(g, x, n, c, append([]string{configure}, mysqlLoadDeps(x, n.Name)...))
	}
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
			if running && c.Get("rocksdb") != "" {
				// As anydbver: load the MyRocks engine with Percona's tool.
				script += fmt.Sprintf("mysql -N -e \"SELECT 1 FROM information_schema.ENGINES WHERE ENGINE='ROCKSDB' AND SUPPORT IN ('YES','DEFAULT')\" | grep -q 1 || ps-admin --enable-rocksdb -uroot -p%s\n", shellQuote(pass))
			}
			_, err = x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if c.Has("group-replication") {
		if running {
			grSteps(g, x, n, c)
		}
		return
	}
	src := c.Get("master")
	if src == "" || !running {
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
	if srcComp.Get("start-db") == "0" {
		g.Add(engine.Step{ID: replicate, Node: n.Name, Deps: []string{configure},
			Run: func(context.Context) error {
				return fmt.Errorf("%s has start-db=0: its server does not run, so %s cannot replicate from it", src, n.Name)
			}})
		return
	}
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
			return mysqlVerifyCurrent(ctx, x, n.Name, src)
		},
	})
}

// mysqlLoadDeps returns the replicate steps that a load of data on node
// (sql=, sysbench prepare) must wait for: those of the nogtid replicas
// below it, directly or through other replicas. A nogtid replica starts
// at the binary log position its source reports when the replicate step
// runs, so a write made before that position never reaches it.
func mysqlLoadDeps(x *Ctx, node string) []string {
	var deps []string
	seen := map[string]bool{node: true}
	var walk func(string)
	walk = func(src string) {
		for _, n := range x.Plan.Nodes {
			c := asyncReplicaOf(n, src)
			if c == nil || seen[n.Name] {
				continue
			}
			seen[n.Name] = true
			if c.Has("nogtid") {
				deps = append(deps, StepID(n.Name, c.Keyword, "replicate"))
			}
			walk(n.Name)
		}
	}
	walk(node)
	return deps
}

// isAsyncServer reports whether a keyword runs a server that takes part
// in MySQL-protocol async replication.
func isAsyncServer(kw string) bool { return isMySQLServer(kw) || isMariaDB(kw) }

// asyncReplicaOf returns the server component of n when it is a running
// asynchronous replica of src, with a replicate step.
func asyncReplicaOf(n *plan.Node, src string) *plan.Component {
	c := componentOf(n, isAsyncServer)
	if c == nil || c.Get("master") != src || c.Get("start-db") == "0" ||
		c.Has("galera") || c.Has("group-replication") || isRouterNode(c) {
		return nil
	}
	return c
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
	if wired, err := mysqlReplicaWired(ctx, x, replica, src); err != nil || wired {
		return err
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
	err := waitFor(ctx, 90*time.Second, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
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
	if err != nil {
		return err
	}
	_, err = x.Exec(ctx, replica, "touch "+replicaMarker)
	return err
}

// replicaMarker records on a node that dbLaunch wired its replication
// once. A rerun never wires it again: after a failover or switchover
// (Orchestrator, a manual one) the node may be a primary now.
const replicaMarker = "/root/.dblaunch-replica"

// mysqlReplicaWired tells whether a rerun (playbook) must leave a
// replica's replication alone: dbLaunch wired it before, it replicates
// from some server already, or the planned source now replicates from
// it, which means a switchover made it the primary. Wiring it to the
// planned source then would make circular replication.
func mysqlReplicaWired(ctx context.Context, x *Ctx, replica, src string) (bool, error) {
	if out, err := x.Exec(ctx, replica, "[ -f "+replicaMarker+" ] && echo wired || true"); err != nil {
		return false, err
	} else if strings.TrimSpace(out) == "wired" {
		return true, nil
	}
	st, err := readReplStatus(ctx, x, replica)
	if err != nil {
		return false, err
	}
	if st.Source != "" {
		if st.running() || x.nodeName(st.Source) != src {
			return true, nil
		}
		// Our own earlier attempt that failed: wire it again.
	}
	if sc := componentOf(x.Node(src), isAsyncServer); sc != nil && sc.Get("master") == replica {
		return false, nil // master-master in the plan: both sides replicate
	}
	if ss, err := readReplStatus(ctx, x, src); err == nil && x.nodeName(ss.Source) == replica {
		return true, nil
	}
	return false, nil
}

// replStatus is a server's replication state as SHOW REPLICA STATUS
// gives it. Source is empty when no replication is configured.
type replStatus struct{ Source, IO, SQL, Err string }

func (s replStatus) running() bool { return s.IO == "Yes" && s.SQL == "Yes" }

// readReplStatus reads a server's replication state, whatever its
// version (SHOW REPLICA STATUS is 8.0.22+, MariaDB 10.5.1+).
func readReplStatus(ctx context.Context, x *Ctx, node string) (replStatus, error) {
	out, err := x.Exec(ctx, node, `mysql --vertical -e "SHOW REPLICA STATUS" 2>/dev/null || mysql --vertical -e "SHOW SLAVE STATUS"`)
	if err != nil {
		return replStatus{}, err
	}
	var st replStatus
	st.IO, st.SQL, st.Err = parseReplicaStatus(out)
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && (k == "Source_Host" || k == "Master_Host") && st.Source == "" {
			st.Source = strings.TrimSpace(v)
		}
	}
	return st, nil
}

// nodeName maps a host name a server reports (report_host, a replica's
// source) to a node of the plan; it returns host unchanged when no node
// matches.
func (x *Ctx) nodeName(host string) string {
	if host == "" || x.Node(host) != nil {
		return host
	}
	if short, _, ok := strings.Cut(host, "."); ok && x.Node(short) != nil {
		return short
	}
	for _, n := range x.Plan.Nodes {
		if x.Container(n.Name) == host {
			return n.Name
		}
	}
	return host
}

// mysqlChainTop follows the replication sources up from node and
// returns the server at the top, which takes the writes. In circular
// replication it returns node's own source.
func mysqlChainTop(ctx context.Context, x *Ctx, node string) (string, error) {
	st, err := readReplStatus(ctx, x, node)
	if err != nil || st.Source == "" {
		return node, err
	}
	first := x.nodeName(st.Source)
	cur := first
	seen := map[string]bool{node: true}
	for !seen[cur] {
		seen[cur] = true
		if x.Node(cur) == nil {
			return "", fmt.Errorf("%s replicates from %s, which is not a node of this deploy", node, cur)
		}
		st, err := readReplStatus(ctx, x, cur)
		if err != nil {
			return "", err
		}
		if st.Source == "" {
			return cur, nil
		}
		cur = x.nodeName(st.Source)
	}
	return first, nil
}

// mysqlVerifyCurrent proves a server that was deployed as a replica of
// planned still works in the topology it has now, which a failover or
// switchover may have changed: if it replicates, its threads run and a
// write on the top of its chain reaches it; if it no longer replicates,
// it was promoted and must accept writes.
func mysqlVerifyCurrent(ctx context.Context, x *Ctx, node, planned string) error {
	st, err := readReplStatus(ctx, x, node)
	if err != nil {
		return err
	}
	if st.Source == "" {
		if planned == "" {
			return nil
		}
		out, err := x.Exec(ctx, node, `mysql -N -e "SELECT @@global.read_only"`)
		if err != nil {
			return err
		}
		if strings.TrimSpace(out) != "0" {
			return fmt.Errorf("%s has no replication source and is read-only: neither a replica of %s nor a primary", node, planned)
		}
		return nil // promoted by a failover or switchover
	}
	if !st.running() {
		return fmt.Errorf("replication from %s: io=%s sql=%s %s", x.nodeName(st.Source), st.IO, st.SQL, st.Err)
	}
	top, err := mysqlChainTop(ctx, x, node)
	if err != nil {
		return err
	}
	return mysqlVerifyReplication(ctx, x, top, node)
}

// mysqlCurrentPrimary returns the server of an async topology that takes
// the writes now: the one that replicates from nobody. After a failover
// the old source may replicate from nobody too; the primary is then the
// one the most servers replicate from, and planned on a tie. Servers that
// do not answer are left out of the candidates.
func mysqlCurrentPrimary(ctx context.Context, x *Ctx, planned string, nodes []string) string {
	var cands []string
	fans := map[string]int{}
	for _, n := range nodes {
		st, err := readReplStatus(ctx, x, n)
		if err != nil {
			continue
		}
		if st.Source == "" {
			cands = append(cands, n)
		} else {
			fans[x.nodeName(st.Source)]++
		}
	}
	best := ""
	for _, c := range cands {
		if best == "" || fans[c] > fans[best] || (fans[c] == fans[best] && c == planned) {
			best = c
		}
	}
	if best == "" {
		return planned
	}
	return best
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
		// A source may replicate itself after a switchover made one of its
		// replicas the primary.
		hasReplicas := false
		for _, m := range x.Plan.Nodes {
			hasReplicas = hasReplicas || asyncReplicaOf(m, n.Name) != nil
		}
		if !hasReplicas {
			return checks
		}
		return append(checks, Check{Name: "replication into " + n.Name + " works, if a switchover made it a replica", Run: func(ctx context.Context) error {
			return mysqlVerifyCurrent(ctx, x, n.Name, "")
		}})
	}
	// The current topology, not the planned one: after a failover or
	// switchover the source of this node, or the node itself, may be the
	// primary.
	return append(checks, Check{Name: "replica threads run and a write on the current primary reaches " + n.Name, Run: func(ctx context.Context) error {
		return mysqlVerifyCurrent(ctx, x, n.Name, src)
	}})
}
