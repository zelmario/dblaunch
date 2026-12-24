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

// MariaDB. master=X makes the node an async replica of X, using MariaDB
// GTIDs unless nogtid is given. With galera, a node without master=
// bootstraps a Galera cluster and master=X,galera joins X's cluster.
// root has the default password, and root runs mysql without one.
func init() {
	register("mariadb", Recipe{Image: mariadbImage, Steps: mariadbSteps, Checks: mariadbChecks})
}

func isMariaDB(kw string) bool { return kw == "mariadb" }

// mariadbInGalera tells whether a node is a Galera member: it has the
// galera option, or it is the root other members point at with galera.
func mariadbInGalera(p *plan.Plan, n *plan.Node, c *plan.Component) bool {
	if c.Has("galera") {
		return true
	}
	if p == nil {
		return false
	}
	_, members := galeraCluster(p, n.Name, isMariaDB)
	return len(members) > 1
}

func mariadbImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	for _, o := range []string{"group-replication", "mysql-router"} {
		if c.Has(o) {
			return images.Install{}, fmt.Errorf("mariadb has no %s: use galera for a MariaDB cluster", o)
		}
	}
	pkgs := append([]string(nil), r.Packages...)
	galera := mariadbInGalera(currentPlan, n, c)
	if galera {
		// rsync SST and the port checks of its script.
		pkgs = append(pkgs, "rsync", "lsof")
	}
	post := []string{
		"if [ ! -d /var/lib/mysql/mysql ]; then " +
			"if command -v mariadb-install-db >/dev/null; then i=mariadb-install-db; else i=mysql_install_db; fi; " +
			"$i --user=mysql --datadir=/var/lib/mysql --skip-test-db >/dev/null 2>&1 || $i --user=mysql --datadir=/var/lib/mysql >/dev/null; fi",
		disableUnits("mariadb.service", "mysql.service", "mysqld.service"),
	}
	if galera && atLeast(r.Version, "10.4") {
		post = append(post, mariadbBakeState)
	}
	return images.Install{Repo: r.Repo, Packages: pkgs, Post: post}, nil
}

// mariadbBakeState runs the data directory once as a new Galera cluster
// and shuts it down cleanly, so every member starts with the same cluster
// UUID and position and joiners use IST instead of an rsync SST. See
// pxcBakeState.
const mariadbBakeState = `g=$(ls /usr/lib64/galera-4/libgalera_smm.so /usr/lib/galera-4/libgalera_smm.so /usr/lib64/galera/libgalera_smm.so /usr/lib/galera/libgalera_smm.so /usr/lib/libgalera_smm.so 2>/dev/null | head -1 || true); ` +
	`d=$(command -v mariadbd || command -v mysqld || ls /usr/sbin/mariadbd /usr/sbin/mysqld 2>/dev/null | head -1); A=$(command -v mariadb-admin || command -v mysqladmin); ` +
	`if [ -n "$g" ] && [ ! -f /var/lib/mysql/grastate.dat ]; then cd /tmp && S=/tmp/dblaunch-bake.sock && ` +
	`($d --no-defaults --user=mysql --datadir=/var/lib/mysql --socket=$S --skip-networking=0 --binlog-format=ROW --innodb-autoinc-lock-mode=2 --wsrep-on=ON --wsrep-provider=$g --wsrep-cluster-address=gcomm:// --wsrep-new-cluster --log-error=/tmp/dblaunch-bake.err --pid-file=/tmp/dblaunch-bake.pid &) && ` +
	`for i in $(seq 1 600); do $A --no-defaults -S $S -uroot ping >/dev/null 2>&1 && break; sleep 0.1; done && ` +
	`timeout 60 $A --no-defaults -S $S -uroot shutdown && ` +
	`for i in $(seq 1 600); do [ -f /tmp/dblaunch-bake.pid ] || break; sleep 0.1; done && ` +
	`grep -q '^seqno: *[0-9]' /var/lib/mysql/grastate.dat && rm -f /tmp/dblaunch-bake.err; fi`

func mariadbConfig(n *plan.Node, c *plan.Component, members []string, galera bool) string {
	var b strings.Builder
	b.WriteString("[mysqld]\nbind-address=0.0.0.0\ninnodb_buffer_pool_size=512M\n")
	fmt.Fprintf(&b, "server_id=%d\nreport_host=%s\n", n.Index+1, n.Name)
	b.WriteString("log-bin=mysqld-bin\nlog_slave_updates=ON\nbinlog_format=ROW\n")
	if !galera {
		return b.String()
	}
	b.WriteString("default_storage_engine=InnoDB\ninnodb_autoinc_lock_mode=2\n")
	b.WriteString("wsrep_on=ON\nwsrep_provider=DBLAUNCH_GALERA\n")
	fmt.Fprintf(&b, "wsrep_cluster_name=%s\n", c.Get("cluster"))
	fmt.Fprintf(&b, "wsrep_cluster_address=gcomm://%s\n", strings.Join(members, ","))
	fmt.Fprintf(&b, "wsrep_node_name=%s\nwsrep_node_address=%s\n", n.Name, n.Name)
	b.WriteString("wsrep_sst_method=rsync\n")
	return b.String()
}

func mariadbSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	user, pass := c.Get("user"), c.Get("password")
	configure := StepID(n.Name, c.Keyword, "configure")
	// start-db=0 leaves the server stopped: no load, replication or
	// cluster check.
	running := c.Get("start-db") != "0"
	if running {
		sqlLoadSteps(g, x, n, c, append([]string{configure}, mysqlLoadDeps(x, n.Name)...))
	}
	galera := mariadbInGalera(x.Plan, n, c)
	var root string
	var members []string
	deps := []string{BootStep(n.Name)}
	if galera {
		root, members = galeraCluster(x.Plan, n.Name, isMariaDB)
		if root != n.Name {
			deps = append(deps, StepID(root, c.Keyword, "configure"))
		}
	}
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 10 * time.Minute,
		Run: func(ctx context.Context) error {
			script, err := withOptsFileCnf(mariadbConfigureScript(n, c, members, root == n.Name || !galera, pass, galera), c)
			if err != nil {
				return err
			}
			_, err = x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if galera {
		if !running {
			return
		}
		g.Add(engine.Step{
			ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: []string{configure}, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error { return pxcVerify(ctx, x, n.Name, root, members) },
		})
		return
	}
	src := c.Get("master")
	if src == "" || !running {
		return
	}
	srcComp := componentOf(x.Node(src), isMariaDB)
	if srcComp == nil {
		g.Add(engine.Step{ID: StepID(n.Name, c.Keyword, "replicate"), Node: n.Name, Deps: []string{configure},
			Run: func(context.Context) error { return fmt.Errorf("%s runs no MariaDB server to replicate from", src) }})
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
	g.Add(engine.Step{
		ID: replicate, Node: n.Name, Timeout: 2 * time.Minute,
		Deps: []string{configure, StepID(src, srcComp.Keyword, "configure")},
		Run:  func(ctx context.Context) error { return mariadbReplicate(ctx, x, n.Name, src, c, user, pass) },
	})
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Timeout: time.Minute, Deps: []string{replicate},
		Run: func(ctx context.Context) error { return mysqlVerifyCurrent(ctx, x, n.Name, src) },
	})
}

func mariadbConfigureScript(n *plan.Node, c *plan.Component, members []string, bootstrap bool, pass string, galera bool) string {
	var b strings.Builder
	b.WriteString(`if [ -d /etc/mysql/mariadb.conf.d ]; then f=/etc/mysql/mariadb.conf.d/zz-dblaunch.cnf
elif [ -d /etc/mysql/conf.d ]; then f=/etc/mysql/conf.d/zz-dblaunch.cnf
else mkdir -p /etc/my.cnf.d; f=/etc/my.cnf.d/zz-dblaunch.cnf
fi
cat > "$f" <<'DBLAUNCH_CNF'
`)
	b.WriteString(mariadbConfig(n, c, members, galera))
	b.WriteString("DBLAUNCH_CNF\n")
	if galera {
		b.WriteString(`galera=$(ls /usr/lib64/galera-4/libgalera_smm.so /usr/lib/galera-4/libgalera_smm.so /usr/lib64/galera/libgalera_smm.so /usr/lib/galera/libgalera_smm.so /usr/lib/libgalera_smm.so 2>/dev/null | head -1 || true)
[ -n "$galera" ] || { echo "no Galera library found"; exit 1; }
sed -i "s#DBLAUNCH_GALERA#$galera#" "$f"
`)
	}
	if c.Get("start-db") == "0" {
		return b.String()
	}
	b.WriteString(mariadbClientNames)
	b.WriteString(`svc=mariadb; systemctl cat mariadb.service >/dev/null 2>&1 || svc=mysql
fail() { systemctl status "$svc" --no-pager -l 2>/dev/null | tail -15; journalctl -u "$svc" --no-pager 2>/dev/null | tail -15; exit 1; }
`)
	var start string
	switch {
	case galera && bootstrap:
		start = "galera_new_cluster || fail\nsystemctl enable \"$svc\" >/dev/null 2>&1 || true\n"
	case galera:
		// Two joiners at once sometimes time out opening the group
		// channel while the donor serves the other one: try again.
		start = "for t in 1 2 3; do systemctl enable --now \"$svc\" >/dev/null 2>&1 && break; [ $t = 3 ] && fail; sleep 2; done\n"
	default:
		start = "systemctl enable --now \"$svc\" >/dev/null 2>&1 || fail\n"
	}
	if galera {
		// A rerun (playbook) leaves a synced member alone: bootstrapping
		// it again would split it from the cluster.
		start = `if ! { systemctl is-active --quiet "$svc" && [ "$(mysql -NBe "SHOW GLOBAL STATUS LIKE 'wsrep_local_state_comment'" 2>/dev/null | awk '{print $2}')" = Synced ]; }; then
` + start + "fi\n"
	}
	b.WriteString(start)
	b.WriteString(`for i in $(seq 1 600); do mysqladmin ping >/dev/null 2>&1 && break; sleep 0.1; done
`)
	if bootstrap {
		b.WriteString("if [ ! -f /root/.my.cnf ]; then\nmysql -uroot <<'DBLAUNCH_SQL'\nSET sql_log_bin=0;\n")
		fmt.Fprintf(&b, "SET PASSWORD FOR 'root'@'localhost' = PASSWORD(%s);\n", sqlString(pass))
		fmt.Fprintf(&b, "GRANT ALL PRIVILEGES ON *.* TO 'root'@'%%' IDENTIFIED BY %s WITH GRANT OPTION;\n", sqlString(pass))
		b.WriteString(mysqlUserSQL(c.Get("user"), pass, true))
		b.WriteString("FLUSH PRIVILEGES;\nDBLAUNCH_SQL\nfi\n")
	}
	fmt.Fprintf(&b, "printf '[client]\\nuser=root\\npassword=%%s\\n' %s > /root/.my.cnf\nchmod 600 /root/.my.cnf\n", shellQuote(`"`+pass+`"`))
	return b.String()
}

func mariadbReplicate(ctx context.Context, x *Ctx, replica, src string, c *plan.Component, user, pass string) error {
	if wired, err := mysqlReplicaWired(ctx, x, replica, src); err != nil || wired {
		return err
	}
	pos := "MASTER_USE_GTID=slave_pos"
	if c.Has("nogtid") {
		out, err := x.Exec(ctx, src, `mysql -N -e "SHOW MASTER STATUS"`)
		if err != nil {
			return err
		}
		f := strings.Fields(out)
		if len(f) < 2 {
			return fmt.Errorf("%s: no binary log position: %q", src, out)
		}
		pos = fmt.Sprintf("MASTER_LOG_FILE=%s, MASTER_LOG_POS=%s", sqlString(f[0]), f[1])
	}
	sql := fmt.Sprintf("CHANGE MASTER TO MASTER_HOST=%s, MASTER_USER=%s, MASTER_PASSWORD=%s, %s;\nSTART SLAVE;",
		sqlString(src), sqlString(user), sqlString(pass), pos)
	if _, err := x.Exec(ctx, replica, "mysql <<'DBLAUNCH_SQL'\n"+sql+"\nDBLAUNCH_SQL\n"); err != nil {
		return err
	}
	err := waitFor(ctx, 90*time.Second, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, `mysql --vertical -e "SHOW SLAVE STATUS"`)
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

func mariadbChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	if c.Get("start-db") == "0" {
		return nil
	}
	checks := []Check{{Name: "root runs mysql without a password", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "mysql -N -e 'SELECT 1' >/dev/null")
		return err
	}}}
	if mariadbInGalera(x.Plan, n, c) {
		root, members := galeraCluster(x.Plan, n.Name, isMariaDB)
		return append(checks, Check{Name: fmt.Sprintf("synced member of a %d-node cluster", len(members)),
			Run: func(ctx context.Context) error { return pxcVerify(ctx, x, n.Name, root, members) }})
	}
	if src := c.Get("master"); src != "" {
		checks = append(checks, Check{Name: "replica threads run and a write on the current primary reaches " + n.Name, Run: func(ctx context.Context) error {
			return mysqlVerifyCurrent(ctx, x, n.Name, src)
		}})
	}
	return checks
}

// mariadbClientNames keeps mysql and mysqladmin working without the
// "Deprecated program name" warning of MariaDB 11: wrappers in
// /usr/local/bin, which comes first in PATH, run the new names.
const mariadbClientNames = `for p in mysql:mariadb mysqladmin:mariadb-admin mysqldump:mariadb-dump; do
  old=${p%%:*}; new=${p##*:}
  nb=$(command -v "$new" 2>/dev/null || true)
  if [ -n "$nb" ] && [ ! -e /usr/local/bin/$old ]; then printf '#!/bin/sh\nexec %s "$@"\n' "$nb" > /usr/local/bin/$old; chmod 755 /usr/local/bin/$old; fi
done
`
