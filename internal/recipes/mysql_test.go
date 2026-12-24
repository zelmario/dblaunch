package recipes

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zelmario/dblaunch/internal/catalog"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// myGraph builds the deploy graph of a deploy command line as deploy does
// for OS nodes, with a boot step per node.
func myGraph(t *testing.T, args string) (*engine.Graph, *Ctx) {
	t.Helper()
	p, errs := plan.Build(strings.Fields(args), plan.Options{Namespace: "t"})
	if errs != nil {
		t.Fatalf("plan %q: %v", args, errs)
	}
	UsePlan(p)
	x := &Ctx{Plan: p}
	g := engine.NewGraph()
	for _, n := range p.Nodes {
		g.Add(engine.Step{ID: BootStep(n.Name), Node: n.Name})
		for _, c := range n.Components {
			if r, ok := Lookup(c.Keyword); ok && r.Steps != nil {
				r.Steps(g, x, n, c)
			}
		}
	}
	if err := g.Validate(); err != nil {
		t.Fatalf("%s: %v", args, err)
	}
	return g, x
}

func myStep(t *testing.T, g *engine.Graph, id string) *engine.Step {
	t.Helper()
	var st *engine.Step
	g.Each(func(s *engine.Step) {
		if s.ID == id {
			st = s
		}
	})
	if st == nil {
		t.Fatalf("no step %s", id)
	}
	return st
}

// fakeServers stands in for the nodes: each node answers SHOW REPLICA
// STATUS from its source and threads, read_only, its group state, and
// records every script it runs.
type fakeServers struct {
	mu       sync.Mutex
	source   map[string]string // node -> Source_Host, "" for none
	stopped  map[string]bool   // replication configured but not running
	readOnly map[string]bool
	marker   map[string]bool
	grState  map[string]string // node -> its own MEMBER_STATE
	primary  string            // GR primary every member reports
	down     map[string]bool
	ran      map[string][]string
	answer   func(node, script string) (string, bool)
}

func newFake() *fakeServers {
	return &fakeServers{source: map[string]string{}, stopped: map[string]bool{}, readOnly: map[string]bool{},
		marker: map[string]bool{}, grState: map[string]string{}, down: map[string]bool{}, ran: map[string][]string{}}
}

func (f *fakeServers) exec(_ context.Context, node, script string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran[node] = append(f.ran[node], script)
	if f.down[node] {
		return "", errDown
	}
	if f.answer != nil {
		if out, ok := f.answer(node, script); ok {
			return out, nil
		}
	}
	switch {
	case strings.Contains(script, replicaMarker) && strings.Contains(script, "echo wired"):
		if f.marker[node] {
			return "wired\n", nil
		}
		return "", nil
	case strings.HasPrefix(script, "touch "+replicaMarker):
		f.marker[node] = true
		return "", nil
	case strings.Contains(script, "SHOW REPLICA STATUS") || strings.Contains(script, "SHOW SLAVE STATUS"):
		src := f.source[node]
		if src == "" {
			return "", nil
		}
		run := "Yes"
		if f.stopped[node] {
			run = "No"
		}
		return "*** 1. row ***\nSource_Host: " + src + "\nReplica_IO_Running: " + run + "\nReplica_SQL_Running: " + run + "\n", nil
	case strings.Contains(script, "CHANGE REPLICATION SOURCE TO") || strings.Contains(script, "CHANGE MASTER TO"):
		i := strings.Index(script, "SOURCE_HOST='")
		if i < 0 {
			i = strings.Index(script, "MASTER_HOST='")
		}
		rest := script[i+len("SOURCE_HOST='"):]
		f.source[node] = rest[:strings.Index(rest, "'")]
		f.stopped[node] = false
		return "", nil
	case strings.Contains(script, "@@global.read_only"):
		if f.readOnly[node] {
			return "1\n", nil
		}
		return "0\n", nil
	case strings.Contains(script, "MEMBER_ID = @@server_uuid"):
		return f.grState[node] + "\n", nil
	case strings.Contains(script, "MEMBER_ROLE = 'PRIMARY'"):
		return f.primary + "\n", nil
	case strings.Contains(script, "SHOW DATABASES LIKE"):
		db := script[strings.Index(script, "LIKE '")+6:]
		return db[:strings.Index(db, "'")] + "\n", nil
	}
	return "", nil
}

// ran reports whether node ran a script that contains s.
func (f *fakeServers) didRun(node, s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.ran[node], func(r string) bool { return strings.Contains(r, s) })
}

type downErr struct{}

func (downErr) Error() string { return "exit status 1: node down" }

var errDown = downErr{}

func checkNamed(t *testing.T, checks []Check, prefix string) Check {
	t.Helper()
	for _, c := range checks {
		if strings.HasPrefix(c.Name, prefix) {
			return c
		}
	}
	t.Fatalf("no check %q in %v", prefix, checks)
	return Check{}
}

// After Orchestrator promoted node1, verify must check the topology as it
// is: node2 and node0 replicate from node1, and node1 takes writes.
func TestMySQLVerifyAfterFailover(t *testing.T) {
	_, x := myGraph(t, "node0 ps:8.4 node1 ps:8.4,master=node0 node2 ps:8.4,master=node0")
	f := newFake()
	x.exec = f.exec
	f.source["node0"], f.source["node2"] = "node1", "node1"
	ctx := context.Background()

	chk := checkNamed(t, mysqlChecks(x, x.Node("node2"), mysqlComponent(x.Node("node2"))), "replica threads run")
	if err := chk.Run(ctx); err != nil {
		t.Fatalf("node2: %v", err)
	}
	if !f.didRun("node1", "CREATE DATABASE IF NOT EXISTS dblaunch_verify_node2") || f.didRun("node0", "CREATE DATABASE") {
		t.Errorf("the write must go to the new primary node1: %v", f.ran)
	}
	chk = checkNamed(t, mysqlChecks(x, x.Node("node1"), mysqlComponent(x.Node("node1"))), "replica threads run")
	if err := chk.Run(ctx); err != nil {
		t.Errorf("promoted node1: %v", err)
	}
	f.readOnly["node1"] = true
	if err := chk.Run(ctx); err == nil {
		t.Error("a read-only node1 that replicates from nobody passed")
	}
	// node0, the old source, replicates from node1 now.
	chk = checkNamed(t, mysqlChecks(x, x.Node("node0"), mysqlComponent(x.Node("node0"))), "replication into node0")
	if err := chk.Run(ctx); err != nil {
		t.Errorf("node0: %v", err)
	}
	f.stopped["node2"] = true
	chk = checkNamed(t, mysqlChecks(x, x.Node("node2"), mysqlComponent(x.Node("node2"))), "replica threads run")
	if err := chk.Run(ctx); err == nil || !strings.Contains(err.Error(), "io=No") {
		t.Errorf("stopped threads: %v", err)
	}
}

// A playbook rerun must not wire node1 back to node0 once a switchover
// made it the primary.
func TestMySQLReplicateRerun(t *testing.T) {
	_, x := myGraph(t, "node0 ps:8.4 node1 ps:8.4,master=node0")
	c := mysqlComponent(x.Node("node1"))
	ctx := context.Background()
	for name, setup := range map[string]func(f *fakeServers){
		"node0 replicates from node1": func(f *fakeServers) { f.source["node0"] = "node1" },
		"dbLaunch wired it before":    func(f *fakeServers) { f.marker["node1"] = true },
		"replicates from another":     func(f *fakeServers) { f.source["node1"] = "node9"; f.stopped["node1"] = true },
		"already replicates":          func(f *fakeServers) { f.source["node1"] = "node0" },
	} {
		f := newFake()
		x.exec = f.exec
		setup(f)
		if err := mysqlReplicate(ctx, x, "node1", "node0", c, "root", "secret"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if f.didRun("node1", "CHANGE REPLICATION SOURCE") {
			t.Errorf("%s: node1 was rewired", name)
		}
	}
	// A new replica is wired once, and marked.
	f := newFake()
	x.exec = f.exec
	if err := mysqlReplicate(ctx, x, "node1", "node0", c, "root", "secret"); err != nil {
		t.Fatal(err)
	}
	if !f.didRun("node1", "CHANGE REPLICATION SOURCE TO SOURCE_HOST='node0'") || !f.marker["node1"] {
		t.Errorf("a new replica was not wired and marked: %v", f.ran["node1"])
	}
	// Our own attempt that failed (configured from node0, stopped, no
	// marker) is wired again.
	f = newFake()
	x.exec = f.exec
	f.source["node1"], f.stopped["node1"] = "node0", true
	if err := mysqlReplicate(ctx, x, "node1", "node0", c, "root", "secret"); err != nil || !f.didRun("node1", "CHANGE REPLICATION SOURCE") {
		t.Errorf("a failed attempt was not retried: %v", err)
	}
}

// The ProxySQL step on a rerun after a failover puts the current primary
// in the writer hostgroup and never makes it read-only; replicas get a
// read_only that survives a restart.
func TestProxySQLCurrentPrimary(t *testing.T) {
	g, x := myGraph(t, "node0 ps:8.4 node1 ps:8.4,master=node0 node2 ps:8.4,master=node0 node3 percona-proxysql:master=node0")
	f := newFake()
	f.source["node0"], f.source["node2"] = "node1", "node1"
	f.answer = func(node, script string) (string, bool) {
		if node != "node3" {
			return "", false
		}
		switch {
		case strings.Contains(script, "FOR UPDATE"):
			return "node1\n", true
		case strings.Contains(script, "SELECT @@report_host"):
			return "node2\n", true
		}
		return "", false
	}
	x.exec = f.exec
	if err := myStep(t, g, "node3/percona-proxysql/configure").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.didRun("node1", "read_only") {
		t.Error("the new primary node1 was made read-only")
	}
	for _, r := range []string{"node0", "node2"} {
		if !f.didRun(r, "SET PERSIST read_only=1") || !f.didRun(r, "zz-dblaunch-read-only.cnf") {
			t.Errorf("%s: read_only does not survive a restart", r)
		}
	}
	if !f.didRun("node3", "VALUES (1, 'node1', 3306)") || !f.didRun("node3", "VALUES (2, 'node0', 3306)") {
		t.Errorf("node1 is not the writer: %v", f.ran["node3"])
	}
	if !f.didRun("node1", "CREATE USER IF NOT EXISTS 'repl'") {
		t.Error("the monitor user must be created on the writable primary")
	}
}

// Group Replication checks write on the current primary, and the router
// accepts whichever member is primary behind 6446.
func TestGRCurrentPrimary(t *testing.T) {
	_, x := myGraph(t, "node0 ps:8.4,group-replication node1 ps:8.4,group-replication,master=node0 node2 ps:8.4,group-replication,master=node0 node3 ps:8.4,mysql-router,master=node0")
	f := newFake()
	f.primary = "node1"
	f.answer = func(node, script string) (string, bool) {
		if strings.Contains(script, "MEMBER_HOST, MEMBER_STATE") {
			return "node0 ONLINE\nnode1 ONLINE\nnode2 ONLINE\n", true
		}
		if node == "node3" && strings.Contains(script, "-P6446") {
			return "node1\t0\n", true
		}
		if node == "node3" && strings.Contains(script, "-P6447") {
			return "node2\n", true
		}
		return "", false
	}
	x.exec = f.exec
	ctx := context.Background()
	chk := checkNamed(t, mysqlChecks(x, x.Node("node0"), mysqlComponent(x.Node("node0"))), "a write on the primary")
	if err := chk.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !f.didRun("node1", "CREATE DATABASE IF NOT EXISTS dblaunch_verify_node0") || f.didRun("node0", "CREATE DATABASE") {
		t.Errorf("the write must go to the primary node1: %v", f.ran)
	}
	if err := routerVerify(ctx, x, "node3"); err != nil {
		t.Errorf("router: %v", err)
	}
	f.answer = func(node, script string) (string, bool) {
		if strings.Contains(script, "-P6446") {
			return "node0\t1\n", true
		}
		return "", false
	}
	if err := routerVerify(ctx, x, "node3"); err == nil {
		t.Error("6446 reaching a super_read_only secondary passed")
	}
	if !strings.Contains(grPrimarySQL("5.7.44"), "group_replication_primary_member") {
		t.Error("5.7 has no MEMBER_ROLE")
	}
}

// A root restarted OFFLINE joins the group the others still run; it
// bootstraps only when no member is in a group.
func TestGRRootRerunJoins(t *testing.T) {
	g, x := myGraph(t, "node0 ps:8.4,group-replication node1 ps:8.4,group-replication,master=node0 node2 ps:8.4,group-replication,master=node0")
	join := myStep(t, g, "node0/percona-server/group")
	ctx := context.Background()

	f := newFake()
	f.grState["node0"], f.grState["node1"], f.grState["node2"] = "OFFLINE", "ONLINE", "ONLINE"
	f.answer = func(node, script string) (string, bool) {
		if strings.Contains(script, "START GROUP_REPLICATION") {
			f.grState["node0"] = "ONLINE"
		}
		if strings.Contains(script, "MEMBER_HOST, MEMBER_STATE") {
			return node + " " + f.grState[node] + "\n", true
		}
		return "", false
	}
	x.exec = f.exec
	if err := join.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !f.didRun("node0", "START GROUP_REPLICATION") || f.didRun("node0", "bootstrap_group=ON") {
		t.Errorf("node0 must join the running group: %v", f.ran["node0"])
	}

	f.ran = map[string][]string{}
	f.grState["node0"], f.grState["node1"], f.grState["node2"] = "OFFLINE", "OFFLINE", ""
	if err := join.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !f.didRun("node0", "bootstrap_group=ON") {
		t.Error("with no member online the root must bootstrap")
	}
}

// A nogtid replica takes its start position when its replicate step runs:
// loads on the source, and on the source of its source, wait for it.
func TestNogtidLoadWaitsForReplicas(t *testing.T) {
	g, _ := myGraph(t, "node0 ps:8.0,nogtid,sql=http://h/a.sql node1 ps:8.0,master=node0,nogtid node2 ps:8.0,master=node1,nogtid")
	deps := myStep(t, g, "node0/percona-server/sql").Deps
	for _, want := range []string{"node1/percona-server/replicate", "node2/percona-server/replicate"} {
		if !slices.Contains(deps, want) {
			t.Errorf("node0's sql load does not wait for %s: %v", want, deps)
		}
	}
	g, _ = myGraph(t, "node0 mariadb,sql=http://h/a.sql node1 mariadb,master=node0,nogtid")
	if deps := myStep(t, g, "node0/mariadb/sql").Deps; !slices.Contains(deps, "node1/mariadb/replicate") {
		t.Errorf("mariadb: %v", deps)
	}
	// With GTIDs the replica asks for what it misses: no wait.
	g, _ = myGraph(t, "node0 ps:8.0,sql=http://h/a.sql node1 ps:8.0,master=node0")
	if deps := myStep(t, g, "node0/percona-server/sql").Deps; len(deps) != 1 {
		t.Errorf("GTID: %v", deps)
	}
}

// start-db=0 leaves the server stopped: nothing that needs it runs.
func TestMySQLStartDB0(t *testing.T) {
	g, _ := myGraph(t, "node0 ps:8.4 node1 ps:8.4,master=node0,start-db=0 node2 percona-proxysql:master=node0")
	if g.Has("node1/percona-server/replicate") || g.Has("node1/percona-server/verify") {
		t.Error("a stopped replica got a replicate step")
	}
	if deps := myStep(t, g, "node2/percona-proxysql/configure").Deps; slices.Contains(deps, "node1/percona-server/replicate") {
		t.Errorf("ProxySQL waits for a stopped replica: %v", deps)
	}
	g, _ = myGraph(t, "node0 ps:8.4,start-db=0,sql=http://h/a.sql node1 mariadb,start-db=0,sql=http://h/a.sql node2 pxc:8.0,start-db=0,sql=http://h/a.sql")
	for _, s := range []string{"node0/percona-server/sql", "node1/mariadb/sql", "node2/percona-xtradb-cluster/sql"} {
		if g.Has(s) {
			t.Errorf("%s with start-db=0", s)
		}
	}
	g, x := myGraph(t, "node0 ps:8.4,rocksdb,start-db=0")
	f := newFake()
	x.exec = f.exec
	if err := myStep(t, g, "node0/percona-server/configure").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.didRun("node0", "ps-admin") || f.didRun("node0", "systemctl enable --now") {
		t.Error("start-db=0 ran ps-admin or started the server")
	}
	// A replica of a stopped source fails with the reason.
	g, x = myGraph(t, "node0 ps:8.4,start-db=0 node1 ps:8.4,master=node0")
	x.exec = newFake().exec
	if err := myStep(t, g, "node1/percona-server/replicate").Run(context.Background()); err == nil || !strings.Contains(err.Error(), "start-db=0") {
		t.Errorf("replica of a stopped source: %v", err)
	}
}

// Every PXC node with clustercheck creates the user where it is missing,
// and the step fails unless clustercheck answers 200.
func TestClustercheckJoiner(t *testing.T) {
	g, x := myGraph(t, "node0 pxc:8.0,clustercheck node1 pxc:8.0,master=node0,galera,clustercheck")
	f := newFake()
	x.exec = f.exec
	if err := myStep(t, g, "node1/percona-xtradb-cluster/clustercheck").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.didRun("node1", "CREATE USER IF NOT EXISTS 'clustercheckuser'") {
		t.Error("the joiner does not create clustercheckuser")
	}
	for _, el7 := range []bool{false, true} {
		s := clustercheckScript(el7)
		if strings.Contains(s, "curl -m 15 -s -o") || !strings.Contains(s, "curl -m 15 -sf -o /dev/null") {
			t.Errorf("el7=%v: the wait passes on a 503", el7)
		}
	}
}

// Percona Server releases the catalogue pins no Shell or Router for get
// the newest from the repository.
func TestPSShellFallback(t *testing.T) {
	r := &catalog.Release{Version: "8.0.20-11", Repo: catalog.Repo{Kind: "rpm", Name: "ps-80-release", BaseURL: "https://repo.percona.com/ps-80/yum/release/8/RPMS/x86_64"},
		Packages: []string{"percona-server-server-8.0.20-11.1.el8"}, Extras: map[string][]string{}}
	n := testNode("node0", 0, "percona-server", map[string]string{"group-replication": "", "mysql-router": ""})
	c := n.Components[0]
	c.Release = r
	in, err := mysqlImage(n, c, images.OS{Name: "el8", Family: images.FamilyEL})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"percona-mysql-shell", "percona-mysql-router"} {
		if !slices.Contains(in.Packages, p) {
			t.Errorf("no %s fallback: %v", p, in.Packages)
		}
	}
	r.Extras["mysql-shell"] = []string{"percona-mysql-shell-8.0.33-1.el8"}
	in, _ = mysqlImage(n, c, images.OS{Name: "el8", Family: images.FamilyEL})
	if slices.Contains(in.Packages, "percona-mysql-shell") {
		t.Error("the fallback replaced a pinned Shell")
	}

	// Without mysqlsh, the group step fails when a router needs the cluster.
	_, x := myGraph(t, "node0 ps:8.0,group-replication node1 ps:8.0,group-replication,master=node0 node2 ps:8.0,mysql-router,master=node0")
	f := newFake()
	x.exec = f.exec
	_ = grAdopt(context.Background(), x, "node0", mysqlComponent(x.Node("node0")))
	if !f.didRun("node0", "mysql-router on node2 needs the InnoDB Cluster") {
		t.Errorf("no clear error without mysqlsh: %v", f.ran["node0"])
	}
}

// dba is created on the GR primary once the group is ONLINE, and every
// member loads auth_pam at startup, since secondaries are super_read_only.
func TestLDAPGroupReplication(t *testing.T) {
	g, x := myGraph(t, "node0 ps:8.4,group-replication ldap-master:node3 node1 ps:8.4,group-replication,master=node0 ldap-master:node3 node2 ps:8.4,group-replication,master=node0 node3 ldap")
	step := myStep(t, g, "node1/ldap-master/mysql")
	if !slices.Contains(step.Deps, "node0/percona-server/verify") {
		t.Errorf("the dba user is created before the group is ONLINE: %v", step.Deps)
	}
	f := newFake()
	f.primary = "node0"
	x.exec = f.exec
	if err := step.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.didRun("node0", "CREATE USER IF NOT EXISTS 'dba'") || f.didRun("node1", "CREATE USER") {
		t.Errorf("dba must be created on the primary only: %v", f.ran)
	}
	if f.didRun("node0", "sql_log_bin=0") {
		t.Error("dba must reach the members through the group")
	}
	if !f.didRun("node1", "/etc/pam.d/mysqld") {
		t.Error("no PAM service on node1")
	}
	// node2 has no ldap-master and still loads auth_pam: it applies the
	// CREATE USER ... IDENTIFIED WITH auth_pam.
	cnf := grFillConfig(grConfig(x.Node("node2"), mysqlComponent(x.Node("node2")), "8.4.3"), x, x.Node("node2"), mysqlComponent(x.Node("node2")))
	if !strings.Contains(cnf, "plugin_load_add=auth_pam.so") {
		t.Errorf("node2 does not load auth_pam:\n%s", cnf)
	}
}
