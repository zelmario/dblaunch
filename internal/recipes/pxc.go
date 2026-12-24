package recipes

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Percona XtraDB Cluster. As in anydbver's syntax, a node without
// master= bootstraps its own cluster, master=X,galera joins X's cluster,
// and master=X without galera makes the node's cluster an async replica
// of X. Credentials are the MySQL family's: root with the default
// password, and root runs mysql without a password.
func init() {
	register("percona-xtradb-cluster", Recipe{Image: pxcImage, Steps: pxcSteps, Checks: pxcChecks})
}

func isPXC(kw string) bool { return kw == "percona-xtradb-cluster" }

func pxcImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	pkgs := append([]string(nil), r.Packages...)
	if c.Get("mysql-router") != "" {
		pkgs = append(pkgs, r.Extras["mysql-router"]...)
	}
	if o.Name == "el10" {
		// The SST script calls the openssl command, which the minimal
		// Rocky 10 image lacks: joiners failed with "'openssl' not found".
		pkgs = append(pkgs, "openssl")
	}
	// SST needs xtrabackup, which Percona publishes in the pxb and tools
	// repositories.
	deps := []string{"tools"}
	switch {
	case strings.HasPrefix(r.Series, "8.4"):
		deps = append(deps, "pxb-84-lts")
	case strings.HasPrefix(r.Series, "8.0"):
		deps = append(deps, "pxb-80")
	case strings.HasPrefix(r.Series, "5."):
		deps = append(deps, "percona", "pxb-24")
	}
	// Every node of a cluster starts from the same initialized data
	// directory, so they share the TLS certificates that encrypted
	// cluster traffic (on by default in 8.0+) requires.
	post := []string{
		"if [ ! -d /var/lib/mysql/mysql ]; then mysqld --initialize-insecure --user=mysql --datadir=/var/lib/mysql --wsrep-provider=none; fi && " +
			"rm -f /var/lib/mysql/auto.cnf",
		disableUnits("mysql.service", "mysqld.service"),
	}
	if atLeast(r.Version, "8.0") {
		post = append(post, pxcBakeState)
	}
	if c.Has("clustercheck") && o.Name == "el7" {
		// The el7 init has no socket units: the package's xinetd file serves
		// clustercheck there.
		pkgs = append(pkgs, "xinetd")
	}
	return images.Install{Repo: r.Repo, Repos: perconaDeps(r.Repo, deps...), Packages: pkgs, Post: post}, nil
}

// pxcBakeState runs the initialized data directory once as a new Galera
// cluster and shuts it down cleanly. Every member of a deployed cluster
// starts from this data directory, so they share the cluster UUID and the
// wsrep position, which 8.0 keeps in InnoDB too: joiners receive only the
// bootstrap node's few writesets with IST, instead of a full SST from a
// donor that serves one joiner at a time. A node whose state differs gets
// a full SST as usual.
const pxcBakeState = `g=$(ls /usr/lib64/galera4/libgalera_smm.so /usr/lib/galera4/libgalera_smm.so /usr/lib64/galera-4/libgalera_smm.so /usr/lib/galera-4/libgalera_smm.so 2>/dev/null | head -1 || true); ` +
	`if [ -n "$g" ] && [ ! -f /var/lib/mysql/grastate.dat ]; then cd /tmp && S=/var/lib/mysql/mysql.sock && ` +
	`(mysqld --user=mysql --datadir=/var/lib/mysql --wsrep-provider=$g --wsrep-cluster-address=gcomm:// --wsrep-new-cluster --log-error=/tmp/dblaunch-bake.err --pid-file=/tmp/dblaunch-bake.pid &) && ` +
	`for i in $(seq 1 600); do mysqladmin --no-defaults -S $S -uroot ping >/dev/null 2>&1 && break; sleep 0.1; done && ` +
	`timeout 60 mysqladmin --no-defaults -S $S -uroot shutdown && ` +
	`for i in $(seq 1 600); do [ -f /tmp/dblaunch-bake.pid ] || break; sleep 0.1; done && ` +
	`grep -q '^seqno: *[0-9]' /var/lib/mysql/grastate.dat && rm -f /var/lib/mysql/auto.cnf /tmp/dblaunch-bake.err; fi`

// clustercheckScript serves /usr/bin/clustercheck on port 9200, as
// anydbver's mysqlchk xinetd service does, with the script's default
// user. systemd socket activation replaces xinetd, which EL9 dropped.
// The step fails unless clustercheck answers 200 (a synced node): curl -f.
func clustercheckScript(el7 bool) string {
	s := `mysql <<'DBLAUNCH_SQL'
CREATE USER IF NOT EXISTS 'clustercheckuser'@'localhost' IDENTIFIED BY 'clustercheckpassword!';
GRANT PROCESS ON *.* TO 'clustercheckuser'@'localhost';
DBLAUNCH_SQL
[ -x /usr/bin/clustercheck ] || { echo "no /usr/bin/clustercheck in this PXC package"; exit 1; }
`
	if el7 {
		return s + `if [ ! -f /etc/xinetd.d/mysqlchk ]; then
cat > /etc/xinetd.d/mysqlchk <<'DBLAUNCH_XINETD'
service mysqlchk
{
  disable = no
  flags = REUSE
  socket_type = stream
  port = 9200
  type = UNLISTED
  wait = no
  user = nobody
  server = /usr/bin/clustercheck
  log_on_failure += USERID
  only_from = 0.0.0.0/0
  per_source = UNLIMITED
}
DBLAUNCH_XINETD
fi
sed -i 's/^\(\s*disable\s*=\s*\)yes/\1no/' /etc/xinetd.d/mysqlchk
# The el7 init passes the unit's quoted, empty "$EXTRAOPTIONS" to xinetd
# as an argument, and xinetd then fails to start.
mkdir -p /etc/systemd/system/xinetd.service.d
printf '[Service]\nExecStart=\nExecStart=/usr/sbin/xinetd -stayalive -pidfile /var/run/xinetd.pid\n' > /etc/systemd/system/xinetd.service.d/dblaunch.conf
systemctl daemon-reload >/dev/null 2>&1
systemctl enable xinetd >/dev/null 2>&1; systemctl restart xinetd >/dev/null 2>&1
for i in $(seq 1 100); do curl -m 15 -sf -o /dev/null http://127.0.0.1:9200/ && exit 0; sleep 0.2; done
echo "clustercheck does not answer 200 on 9200:"; curl -m 15 -s -i http://127.0.0.1:9200/ | head -5; exit 1
`
	}
	return s + `cat > /etc/systemd/system/mysqlchk.socket <<'DBLAUNCH_UNIT'
[Unit]
Description=clustercheck on port 9200 (dblaunch)
[Socket]
ListenStream=9200
Accept=yes
[Install]
WantedBy=sockets.target
DBLAUNCH_UNIT
cat > /etc/systemd/system/mysqlchk@.service <<'DBLAUNCH_UNIT'
[Unit]
Description=clustercheck (dblaunch)
[Service]
ExecStart=-/usr/bin/clustercheck
StandardInput=socket
User=nobody
DBLAUNCH_UNIT
systemctl daemon-reload
systemctl enable --now mysqlchk.socket >/dev/null 2>&1
for i in $(seq 1 100); do curl -m 15 -sf -o /dev/null http://127.0.0.1:9200/ && exit 0; sleep 0.2; done
echo "clustercheck does not answer 200 on 9200:"; curl -m 15 -s -i http://127.0.0.1:9200/ | head -5; exit 1
`
}

// pxcCluster returns the root node of a node's Galera cluster and its
// members, in node order. Members reach the root through master= chains
// marked galera.
func pxcCluster(p *plan.Plan, name string) (root string, members []string) {
	return galeraCluster(p, name, isPXC)
}

// galeraCluster returns the root node and members of the Galera cluster
// that node name belongs to, among components for which is reports true.
func galeraCluster(p *plan.Plan, name string, is func(string) bool) (root string, members []string) {
	parent := map[string]string{}
	for _, n := range p.Nodes {
		for _, c := range n.Components {
			if is(c.Keyword) && c.Get("master") != "" && c.Has("galera") {
				parent[n.Name] = c.Get("master")
			}
		}
	}
	find := func(n string) string {
		seen := map[string]bool{}
		for parent[n] != "" && !seen[n] {
			seen[n] = true
			n = parent[n]
		}
		return n
	}
	root = find(name)
	for _, n := range p.Nodes {
		if componentOf(n, is) != nil && find(n.Name) == root {
			members = append(members, n.Name)
		}
	}
	sort.SliceStable(members, func(i, j int) bool { return nodeIndex(p, members[i]) < nodeIndex(p, members[j]) })
	return root, members
}

func nodeIndex(p *plan.Plan, name string) int {
	for _, n := range p.Nodes {
		if n.Name == name {
			return n.Index
		}
	}
	return 1 << 30
}

func pxcComponent(n *plan.Node) *plan.Component { return componentOf(n, isPXC) }

func componentOf(n *plan.Node, is func(string) bool) *plan.Component {
	if n == nil {
		return nil
	}
	for _, c := range n.Components {
		if is(c.Keyword) {
			return c
		}
	}
	return nil
}

func pxcConfig(n *plan.Node, c *plan.Component, members []string) string {
	v := mysqlVersion(c)
	var b strings.Builder
	b.WriteString("[mysqld]\nbind-address=0.0.0.0\ninnodb_buffer_pool_size=512M\n")
	fmt.Fprintf(&b, "server_id=%d\nreport_host=%s\n", n.Index+1, n.Name)
	b.WriteString("log-bin=mysqld-bin\ngtid_mode=ON\nenforce_gtid_consistency=ON\n")
	if atLeast(v, "8.0.26") {
		b.WriteString("log_replica_updates=ON\n")
	} else {
		b.WriteString("log_slave_updates=ON\n")
	}
	b.WriteString("binlog_format=ROW\ndefault_storage_engine=InnoDB\ninnodb_autoinc_lock_mode=2\n")
	b.WriteString("wsrep_provider=DBLAUNCH_GALERA\n")
	fmt.Fprintf(&b, "wsrep_cluster_name=%s\n", c.Get("cluster"))
	fmt.Fprintf(&b, "wsrep_cluster_address=gcomm://%s\n", strings.Join(members, ","))
	fmt.Fprintf(&b, "wsrep_node_name=%s\nwsrep_node_address=%s\n", n.Name, n.Name)
	b.WriteString("wsrep_sst_method=xtrabackup-v2\npxc_strict_mode=ENFORCING\n")
	if !atLeast(v, "8.0") {
		fmt.Fprintf(&b, "wsrep_sst_auth=root:%s\n", c.Get("password"))
	}
	b.WriteString("loose-percona_telemetry_disable=1\n")
	if atLeast(v, "8.4") {
		b.WriteString("loose-mysql_native_password=ON\n")
	}
	return b.String()
}

func pxcSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	pass := c.Get("password")
	root, members := pxcCluster(x.Plan, n.Name)
	configure := StepID(n.Name, c.Keyword, "configure")
	if c.Get("start-db") != "0" {
		// After verify: a joiner refuses SQL until Galera syncs it.
		sqlLoadSteps(g, x, n, c, append([]string{StepID(n.Name, c.Keyword, "verify")}, mysqlLoadDeps(x, n.Name)...))
	}
	deps := []string{BootStep(n.Name)}
	bootstrap := root == n.Name
	if !bootstrap {
		// A joiner needs a synced donor.
		deps = append(deps, StepID(root, c.Keyword, "configure"))
	}
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 15 * time.Minute,
		Run: func(ctx context.Context) error {
			state := ""
			if !atLeast(mysqlVersion(c), "8.0") {
				// 8.0 also keeps the wsrep position in InnoDB, and a joiner
				// with only the state file fails IST: it gets a full SST.
				state = galeraState(x.Shared("galera/"+root, newUUID), bootstrap)
			}
			script, err := withOptsFileCnf(state+pxcConfigureScript(n, c, members, bootstrap, pass), c)
			if err != nil {
				return err
			}
			_, err = x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if c.Get("start-db") == "0" {
		return
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: []string{configure}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error { return pxcVerify(ctx, x, n.Name, root, members) },
	})
	if c.Has("clustercheck") {
		g.Add(engine.Step{
			// After verify: the node is synced. Every node creates the
			// user if it is missing (Galera replicates it to the others):
			// a joiner's step may run before the bootstrap node's, or the
			// bootstrap node may not have clustercheck at all.
			ID: StepID(n.Name, c.Keyword, "clustercheck"), Node: n.Name, Deps: []string{StepID(n.Name, c.Keyword, "verify")}, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := x.Exec(ctx, n.Name, clustercheckScript(n.OS == "el7"))
				return err
			},
		})
	}
	src := c.Get("master")
	if src == "" || c.Has("galera") {
		return
	}
	// master= without galera: async replication into this cluster.
	srcComp := mysqlComponent(x.Node(src))
	if srcComp == nil {
		srcComp = pxcComponent(x.Node(src))
	}
	if srcComp == nil {
		g.Add(engine.Step{ID: StepID(n.Name, c.Keyword, "replicate"), Node: n.Name, Deps: []string{configure},
			Run: func(context.Context) error { return fmt.Errorf("%s runs no MySQL server to replicate from", src) }})
		return
	}
	replicate := StepID(n.Name, c.Keyword, "replicate")
	g.Add(engine.Step{
		ID: replicate, Node: n.Name, Timeout: 2 * time.Minute,
		Deps: []string{configure, StepID(src, srcComp.Keyword, "configure")},
		Run: func(ctx context.Context) error {
			return mysqlReplicate(ctx, x, n.Name, src, c, c.Get("user"), pass)
		},
	})
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify-async"), Node: n.Name, Timeout: time.Minute, Deps: []string{replicate},
		Run: func(ctx context.Context) error { return mysqlVerifyReplication(ctx, x, src, n.Name) },
	})
}

func pxcConfigureScript(n *plan.Node, c *plan.Component, members []string, bootstrap bool, pass string) string {
	var b strings.Builder
	b.WriteString(`galera=$(ls /usr/lib64/galera4/libgalera_smm.so /usr/lib/galera4/libgalera_smm.so /usr/lib64/galera3/libgalera_smm.so /usr/lib/galera3/libgalera_smm.so /usr/lib64/galera/libgalera_smm.so /usr/lib/galera/libgalera_smm.so /usr/lib64/galera-4/libgalera_smm.so /usr/lib/galera-4/libgalera_smm.so 2>/dev/null | head -1 || true)
[ -n "$galera" ] || { echo "no Galera library found"; exit 1; }
if [ -d /etc/mysql/mysql.conf.d ]; then f=/etc/mysql/mysql.conf.d/zz-dblaunch.cnf
elif [ -d /etc/mysql/conf.d ]; then f=/etc/mysql/conf.d/zz-dblaunch.cnf
else
  mkdir -p /etc/my.cnf.d
  grep -qs '^!includedir /etc/my.cnf.d' /etc/my.cnf || echo '!includedir /etc/my.cnf.d' >> /etc/my.cnf
  f=/etc/my.cnf.d/zz-dblaunch.cnf
fi
cat > "$f" <<'DBLAUNCH_CNF'
`)
	b.WriteString(pxcConfig(n, c, members))
	b.WriteString("DBLAUNCH_CNF\n")
	b.WriteString(`sed -i "s#DBLAUNCH_GALERA#$galera#" "$f"
# The package's own wsrep settings must not win over ours.
for g in /etc/my.cnf /etc/my.cnf.d/*.cnf /etc/percona-xtradb-cluster.conf.d/*.cnf /etc/mysql/mysql.conf.d/*.cnf /etc/mysql/conf.d/*.cnf /etc/mysql/percona-xtradb-cluster.conf.d/*.cnf; do
  [ -f "$g" ] && [ "$g" != "$f" ] && sed -i -e 's/^\(wsrep_cluster_address\|wsrep_node_name\|wsrep_node_address\|wsrep_cluster_name\|wsrep_provider\|server-id\|server_id\)\([ =]\)/#\1\2/' "$g"
done
svc=mysql; systemctl cat mysql.service >/dev/null 2>&1 || svc=mysqld
`)
	if c.Get("start-db") == "0" {
		// Configured, not started: as anydbver's start-db=0.
		return b.String()
	}
	// A rerun (playbook) leaves a synced member alone.
	b.WriteString(`if [ "$(mysql -NBe "SHOW GLOBAL STATUS LIKE 'wsrep_local_state_comment'" 2>/dev/null | awk '{print $2}')" != Synced ]; then
`)
	if bootstrap {
		b.WriteString(`systemctl start mysql@bootstrap.service >/dev/null 2>&1 || { journalctl -u mysql@bootstrap --no-pager | tail -20; tail -30 /var/log/mysqld.log /var/log/mysql/error.log 2>/dev/null; exit 1; }
`)
	} else {
		// A joiner whose SST fails aborts ("restart required"). It happened
		// once on a laptop building an image next to the cluster, and the
		// next start joined: up to 3 starts, then the real error log.
		b.WriteString(`ok=0
for try in 1 2 3; do
  systemctl enable --now "$svc" >/dev/null 2>&1 && { ok=1; break; }
  sleep 5
done
if [ $ok = 0 ]; then
  journalctl -u "$svc" --no-pager | tail -20
  el=$(my_print_defaults mysqld 2>/dev/null | sed -n 's/^--log[-_]error=//p' | tail -1 || true)
  for l in "$el" /var/log/mysqld.log /var/log/mysql/error.log; do [ -n "$l" ] && [ -f "$l" ] && { grep -E "ERROR|WSREP-SST" "$l" | tail -25; break; }; done
  exit 1
fi
`)
	}
	b.WriteString("fi\n")
	b.WriteString(`for i in $(seq 1 1200); do mysqladmin --no-defaults -uroot ping >/dev/null 2>&1 && break; mysqladmin ping >/dev/null 2>&1 && break; sleep 0.1; done
`)
	if bootstrap {
		// mysqld answers ping before wsrep is ready, and SQL then fails
		// with ERROR 1047 (seen when the image already holds a state).
		b.WriteString(`for i in $(seq 1 600); do
  s=$( (mysql --no-defaults -uroot -NBe "SHOW GLOBAL STATUS LIKE 'wsrep_ready'" 2>/dev/null || mysql -NBe "SHOW GLOBAL STATUS LIKE 'wsrep_ready'" 2>/dev/null) | awk '{print $2}') || true
  [ "$s" = ON ] && break; sleep 0.1
done
`)
		b.WriteString("if [ ! -f /root/.my.cnf ]; then\nmysql --no-defaults -uroot <<'DBLAUNCH_SQL'\n")
		fmt.Fprintf(&b, "ALTER USER 'root'@'localhost' IDENTIFIED WITH %s BY %s;\n", rootAuthPlugin(mysqlVersion(c)), sqlString(pass))
		fmt.Fprintf(&b, "CREATE USER IF NOT EXISTS 'root'@'%%' IDENTIFIED BY %s;\n", sqlString(pass))
		b.WriteString("GRANT ALL PRIVILEGES ON *.* TO 'root'@'%' WITH GRANT OPTION;\n")
		b.WriteString(mysqlUserSQL(c.Get("user"), pass, false))
		b.WriteString("DBLAUNCH_SQL\nfi\n")
	}
	// Joiners receive root's password from the donor with SST.
	fmt.Fprintf(&b, "printf '[client]\\nuser=root\\npassword=%%s\\n' %s > /root/.my.cnf\nchmod 600 /root/.my.cnf\n", shellQuote(`"`+pass+`"`))
	return b.String()
}

// galeraState writes a Galera state file on a node that never ran Galera.
// Every member starts from the same data directory, built into the image,
// so members that share a cluster UUID at seqno 0 join with IST instead of
// a full SST from a donor that serves one joiner at a time. A node whose
// state differs (one added later with --keep) gets a full SST as usual.
// PXC 5.7 only.
func galeraState(uuid string, bootstrap bool) string {
	safe := 0
	if bootstrap {
		safe = 1
	}
	return fmt.Sprintf(`if [ ! -f /var/lib/mysql/grastate.dat ] && [ -d /var/lib/mysql/mysql ]; then
printf '# GALERA saved state\nversion: 2.1\nuuid:    %s\nseqno:   0\nsafe_to_bootstrap: %d\n' > /var/lib/mysql/grastate.dat
chown mysql: /var/lib/mysql/grastate.dat
fi
`, uuid, safe)
}

// pxcVerify proves the node is a synced member of a cluster of the
// expected size, and that a write on it is visible on the root node.
func pxcVerify(ctx context.Context, x *Ctx, node, root string, members []string) error {
	want := fmt.Sprint(len(members))
	err := waitFor(ctx, 90*time.Second, 300*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		// SHOW GLOBAL STATUS works on MySQL, PXC and MariaDB alike.
		out, err := x.Exec(ctx, node, `mysql -N -e "SHOW GLOBAL STATUS WHERE Variable_name IN ('wsrep_local_state_comment','wsrep_cluster_size')"`)
		if err != nil {
			if strings.Contains(err.Error(), "ERROR 1045") {
				// A joiner that took IST answers before it applies the
				// root password set on the bootstrap node.
				return false, "root's password has not reached " + node + " yet", nil
			}
			return false, "", err
		}
		st := map[string]string{}
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) == 2 {
				st[f[0]] = f[1]
			}
		}
		if st["wsrep_cluster_size"] == want && st["wsrep_local_state_comment"] == "Synced" {
			return true, "", nil
		}
		f := []string{st["wsrep_cluster_size"], st["wsrep_local_state_comment"]}
		return false, fmt.Sprintf("cluster size and state: %v (want %s Synced)", f, want), nil
	})
	if err != nil || node == root {
		return err
	}
	db := "dblaunch_verify_" + node
	if _, err := x.Exec(ctx, node, fmt.Sprintf("mysql -e 'CREATE DATABASE IF NOT EXISTS %s'", db)); err != nil {
		return err
	}
	err = waitFor(ctx, 30*time.Second, 100*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, root, fmt.Sprintf("mysql -N -e \"SHOW DATABASES LIKE '%s'\"", db))
		if err != nil {
			return false, "", err
		}
		return strings.TrimSpace(out) == db, "write not visible on " + root, nil
	})
	if _, derr := x.Exec(ctx, node, fmt.Sprintf("mysql -e 'DROP DATABASE IF EXISTS %s'", db)); err == nil {
		err = derr
	}
	return err
}

func pxcChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	if c.Get("start-db") == "0" {
		return nil
	}
	root, members := pxcCluster(x.Plan, n.Name)
	checks := []Check{
		{Name: "root runs mysql without a password", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, "mysql -N -e 'SELECT 1' >/dev/null")
			return err
		}},
		{Name: fmt.Sprintf("synced member of a %d-node cluster", len(members)), Run: func(ctx context.Context) error {
			return pxcVerify(ctx, x, n.Name, root, members)
		}},
	}
	if c.Has("clustercheck") {
		checks = append(checks, Check{Name: "clustercheck answers 200 on port 9200", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, "curl -m 15 -sf -o /dev/null http://127.0.0.1:9200/")
			return err
		}})
	}
	if src := c.Get("master"); src != "" && !c.Has("galera") {
		checks = append(checks, Check{Name: "a write on " + src + " reaches " + n.Name, Run: func(ctx context.Context) error {
			return mysqlVerifyReplication(ctx, x, src, n.Name)
		}})
	}
	return checks
}
