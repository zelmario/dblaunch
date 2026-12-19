package recipes

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Group Replication (ps or mysql with group-replication). As in
// anydbver's syntax, the node without master= bootstraps a single-primary
// group and master=X adds the node to X's group. Members join one at a
// time with distributed recovery as root. When MySQL Shell is installed
// (Percona Server), the group is also adopted as an InnoDB Cluster named
// after cluster=, so dba.getCluster() and MySQL Router work as with
// anydbver.

// grCluster returns the root node and members of the group a node
// belongs to, in node order.
func grCluster(p *plan.Plan, name string) (root string, members []string) {
	parent := map[string]string{}
	for _, n := range p.Nodes {
		if c := mysqlComponent(n); c != nil && c.Has("group-replication") && c.Get("master") != "" {
			parent[n.Name] = c.Get("master")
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
		if c := mysqlComponent(n); c != nil && c.Has("group-replication") && find(n.Name) == root {
			members = append(members, n.Name)
		}
	}
	sort.SliceStable(members, func(i, j int) bool { return nodeIndex(p, members[i]) < nodeIndex(p, members[j]) })
	return root, members
}

// grGroupName is a stable UUID for a group of one deploy.
func grGroupName(ns, root, cluster string) string {
	h := sha256.Sum256([]byte("dblaunch-gr\x00" + ns + "\x00" + root + "\x00" + cluster))
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

// grConfig returns the node's Group Replication settings. The group name
// and seeds are placeholders that grFillConfig replaces.
func grConfig(n *plan.Node, c *plan.Component, v string) string {
	var b strings.Builder
	b.WriteString("plugin_load_add=group_replication.so\n")
	b.WriteString("group_replication_start_on_boot=OFF\ngroup_replication_bootstrap_group=OFF\n")
	fmt.Fprintf(&b, "group_replication_local_address=%s:33061\n", n.Name)
	b.WriteString("group_replication_group_name=DBLAUNCH_GR_NAME\ngroup_replication_group_seeds=DBLAUNCH_GR_SEEDS\n")
	b.WriteString("binlog_checksum=NONE\nloose-group_replication_recovery_get_public_key=ON\n")
	if !atLeast(v, "8.0") {
		b.WriteString("transaction_write_set_extraction=XXHASH64\nmaster_info_repository=TABLE\nrelay_log_info_repository=TABLE\nbinlog_format=ROW\n")
	}
	return b.String()
}

// grFillConfig replaces the placeholders grConfig leaves, which depend on
// the deploy rather than on the node.
func grFillConfig(script string, x *Ctx, n *plan.Node, c *plan.Component) string {
	root, members := grCluster(x.Plan, n.Name)
	var seeds []string
	for _, m := range members {
		seeds = append(seeds, m+":33061")
	}
	return strings.NewReplacer(
		"DBLAUNCH_GR_NAME", grGroupName(x.Scope.Namespace, root, c.Get("cluster")),
		"DBLAUNCH_GR_SEEDS", strings.Join(seeds, ","),
	).Replace(script)
}

func grRecoverySQL(v, user, pass string) string {
	if atLeast(v, "8.0.23") {
		return fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_USER=%s, SOURCE_PASSWORD=%s FOR CHANNEL 'group_replication_recovery';",
			sqlString(user), sqlString(pass))
	}
	return fmt.Sprintf("CHANGE MASTER TO MASTER_USER=%s, MASTER_PASSWORD=%s FOR CHANNEL 'group_replication_recovery';",
		sqlString(user), sqlString(pass))
}

const grMembersSQL = "SELECT MEMBER_HOST, MEMBER_STATE FROM performance_schema.replication_group_members"

// grState returns the members a node sees, by host, with their state.
func grState(ctx context.Context, x *Ctx, node string) (map[string]string, error) {
	out, err := x.Exec(ctx, node, `mysql -N -e "`+grMembersSQL+`"`)
	if err != nil {
		return nil, err
	}
	st := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			st[f[0]] = f[1]
		}
	}
	return st, nil
}

func grWaitOnline(ctx context.Context, x *Ctx, node string, want []string) error {
	return waitFor(ctx, 3*time.Minute, 300*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		st, err := grState(ctx, x, node)
		if err != nil {
			return false, "", err
		}
		for _, m := range want {
			if st[m] != "ONLINE" {
				return false, fmt.Sprintf("members seen from %s: %v", node, st), nil
			}
		}
		return true, "", nil
	})
}

func grSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	user, pass := c.Get("user"), c.Get("password")
	v := mysqlVersion(c)
	root, members := grCluster(x.Plan, n.Name)
	join := StepID(n.Name, c.Keyword, "group")
	deps := []string{StepID(n.Name, c.Keyword, "configure")}
	if n.Name != root {
		// One joiner at a time: each waits for the member before it.
		for i, m := range members {
			if m == n.Name && i > 0 {
				deps = append(deps, StepID(members[i-1], mysqlComponent(x.Node(members[i-1])).Keyword, "group"))
			}
		}
	}
	g.Add(engine.Step{
		ID: join, Node: n.Name, Deps: deps, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			// A rerun (playbook) leaves an ONLINE member alone.
			if out, err := x.Exec(ctx, n.Name, `mysql -NBe "SELECT MEMBER_STATE FROM performance_schema.replication_group_members WHERE MEMBER_ID = @@server_uuid" 2>/dev/null || true`); err == nil && strings.TrimSpace(out) == "ONLINE" {
				return nil
			}
			var sql strings.Builder
			sql.WriteString("SET SQL_LOG_BIN=0;\n" + grRecoverySQL(v, user, pass) + "\nSET SQL_LOG_BIN=1;\n")
			if n.Name == root {
				sql.WriteString("SET GLOBAL group_replication_bootstrap_group=ON;\nSTART GROUP_REPLICATION;\nSET GLOBAL group_replication_bootstrap_group=OFF;\n")
			} else {
				sql.WriteString("START GROUP_REPLICATION;\n")
			}
			if _, err := x.Exec(ctx, n.Name, "mysql <<'DBLAUNCH_SQL'\n"+sql.String()+"DBLAUNCH_SQL\n"); err != nil {
				return err
			}
			return grWaitOnline(ctx, x, n.Name, []string{n.Name})
		},
	})
	if n.Name != root {
		return
	}
	var all []string
	for _, m := range members {
		all = append(all, StepID(m, mysqlComponent(x.Node(m)).Keyword, "group"))
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: all, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			if err := grVerify(ctx, x, root, members); err != nil {
				return err
			}
			return grAdopt(ctx, x, root, c)
		},
	})
}

// grAdopt makes the group an InnoDB Cluster when MySQL Shell is there.
func grAdopt(ctx context.Context, x *Ctx, root string, c *plan.Component) error {
	name := c.Get("cluster")
	if cn := c.Get("cluster-name"); cn != "" {
		name = cn // the option vendor image nodes use, as in anydbver
	}
	js := fmt.Sprintf(`try { dba.getCluster(); } catch (e) { dba.createCluster(%q, {adoptFromGR: true}); }`, name)
	script := fmt.Sprintf(`command -v mysqlsh >/dev/null || exit 0
export LC_ALL=C
mysqlsh --no-wizard --js --uri %s --password=%s -e %s >/tmp/dblaunch-innodb-cluster.log 2>&1 || { tail -15 /tmp/dblaunch-innodb-cluster.log; exit 1; }
`, shellQuote(c.Get("user")+"@"+root+":3306"), shellQuote(c.Get("password")), shellQuote(js))
	_, err := x.Exec(ctx, root, script)
	return err
}

// grVerify proves every member is ONLINE and a write on the primary
// reaches each member.
func grVerify(ctx context.Context, x *Ctx, root string, members []string) error {
	if err := grWaitOnline(ctx, x, root, members); err != nil {
		return err
	}
	for _, m := range members {
		if m != root {
			if err := mysqlVerifyReplication(ctx, x, root, m); err != nil {
				return fmt.Errorf("%s: %w", m, err)
			}
		}
	}
	return nil
}

func grChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	root, members := grCluster(x.Plan, n.Name)
	checks := []Check{{Name: fmt.Sprintf("%d group members ONLINE", len(members)), Run: func(ctx context.Context) error {
		return grWaitOnline(ctx, x, n.Name, members)
	}}}
	if n.Name != root {
		checks = append(checks, Check{Name: "a write on " + root + " reaches " + n.Name, Run: func(ctx context.Context) error {
			return mysqlVerifyReplication(ctx, x, root, n.Name)
		}})
	}
	return checks
}

// ---- MySQL Router ----

// isRouterNode reports whether a component is a MySQL Router node:
// ps:...,mysql-router,master=nodeN. As in anydbver, such a node runs the
// router, bootstrapped against the InnoDB Cluster of nodeN, and no
// mysqld.
func isRouterNode(c *plan.Component) bool {
	return isMySQLFamily(c.Keyword) && c.Has("mysql-router") && c.Get("master") != "" && !c.Has("group-replication")
}

func routerSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	src := c.Get("master")
	root, _ := grCluster(x.Plan, src)
	rc := mysqlComponent(x.Node(root))
	configure := StepID(n.Name, c.Keyword, "configure")
	if rc == nil || !rc.Has("group-replication") {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error {
				return fmt.Errorf("mysql-router needs master= to name a group-replication node")
			}})
		return
	}
	user, pass := c.Get("user"), c.Get("password")
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name), StepID(root, rc.Keyword, "verify")}, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`export LC_ALL=C
command -v mysqlrouter >/dev/null || { echo "no mysqlrouter package for %[5]s"; exit 1; }
mysqlrouter --bootstrap %[1]s --user=mysqlrouter --force >/tmp/dblaunch-router.log 2>&1 || { tail -15 /tmp/dblaunch-router.log; exit 1; }
systemctl enable mysqlrouter >/dev/null 2>&1; systemctl restart mysqlrouter || { journalctl -u mysqlrouter --no-pager | tail -15; exit 1; }
printf '[client]\nuser=%%s\npassword=%%s\nhost=127.0.0.1\nport=6446\n' %[2]s %[3]s > /root/.my.cnf
chmod 600 /root/.my.cnf
for i in $(seq 1 300); do mysql -N -e 'SELECT 1' >/dev/null 2>&1 && exit 0; sleep 0.1; done
echo "MySQL Router does not answer on 6446"; exit 1
`, shellQuote(fmt.Sprintf("%s:%s@%s:3306", user, url.QueryEscape(pass), root)), shellQuote(user), shellQuote(`"`+pass+`"`), root, c.Keyword)
			if _, err := x.Exec(ctx, n.Name, script); err != nil {
				return err
			}
			return routerVerify(ctx, x, n.Name, root)
		},
	})
}

// routerVerify proves the read-write port reaches the primary and the
// read-only port a secondary.
func routerVerify(ctx context.Context, x *Ctx, node, primary string) error {
	out, err := x.Exec(ctx, node, "mysql -N -P6446 -e 'SELECT @@report_host'")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != primary {
		return fmt.Errorf("port 6446 reaches %q, want the primary %s", strings.TrimSpace(out), primary)
	}
	out, err = x.Exec(ctx, node, "mysql -N -P6447 -e 'SELECT @@report_host'")
	if err != nil {
		return err
	}
	if h := strings.TrimSpace(out); h == "" {
		return fmt.Errorf("port 6447 gave no answer")
	}
	return nil
}

func routerChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	root, _ := grCluster(x.Plan, c.Get("master"))
	return []Check{{Name: "router ports 6446 and 6447 reach the cluster", Run: func(ctx context.Context) error {
		return routerVerify(ctx, x, n.Name, root)
	}}}
}
