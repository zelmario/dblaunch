package recipes

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/plan"
	"gopkg.in/yaml.v3"
)

// pgGraph builds the deploy graph of a deploy command line as deploy does
// for OS nodes, with a boot step per node, and fails when it does not
// validate.
func pgGraph(t *testing.T, args string) (*engine.Graph, *Ctx) {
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

// stepDeps returns a step's dependencies, failing when it is missing.
func stepDeps(t *testing.T, g *engine.Graph, id string) []string {
	t.Helper()
	if !g.Has(id) {
		t.Fatalf("no step %s", id)
	}
	var deps []string
	g.Each(func(s *engine.Step) {
		if s.ID == id {
			deps = s.Deps
		}
	})
	return deps
}

func wantDep(t *testing.T, g *engine.Graph, id, dep string) {
	t.Helper()
	if deps := stepDeps(t, g, id); !slices.Contains(deps, dep) {
		t.Errorf("%s does not wait for %s: %v", id, dep, deps)
	}
}

// haproxy-pg failed to build when a backend had no clustercheck, and
// always with Patroni backends.
func TestHAProxyPGBackends(t *testing.T) {
	g, x := pgGraph(t, "node0 pg:17,clustercheck node1 pg:17,master=node0 node2 haproxy-pg:node0,node1")
	wantDep(t, g, "node2/haproxy-pg/configure", "node1/postgresql/clustercheck")
	wantDep(t, g, "node1/postgresql/clustercheck", "node1/postgresql/replicate")
	conf := pgHAProxyConfig(x, componentOf(x.Node("node2"), func(kw string) bool { return kw == "haproxy-pg" }))
	for _, want := range []string{"option httpchk GET /primary", "option httpchk GET /replica", "server node1 node1:5432 maxconn 100 check port 9200"} {
		if !strings.Contains(conf, want) {
			t.Errorf("haproxy.cfg has no %q:\n%s", want, conf)
		}
	}

	g, x = pgGraph(t, "node0 pg:17 patroni node1 pg:17 patroni:master=node0 node2 haproxy-pg:node0,node1")
	wantDep(t, g, "node2/haproxy-pg/configure", "node1/patroni/start")
	if g.Has("node0/postgresql/clustercheck") {
		t.Error("a Patroni backend got clustercheck")
	}
	conf = pgHAProxyConfig(x, componentOf(x.Node("node2"), func(kw string) bool { return kw == "haproxy-pg" }))
	if !strings.Contains(conf, "server node0 node0:5432 maxconn 100 check port 8008") {
		t.Errorf("a Patroni backend is not checked on 8008:\n%s", conf)
	}
}

// pgsqlchk answers GET /primary and GET /replica as Patroni does, and a
// bare request as before.
func TestPgsqlchkPaths(t *testing.T) {
	g, _ := pgGraph(t, "node0 pg:17,clustercheck")
	if !g.Has("node0/postgresql/clustercheck") {
		t.Fatal("no clustercheck step")
	}
	dir := t.TempDir()
	chk := filepath.Join(dir, "chk")
	// The case statements of the script, run with a fixed role.
	script := `read -r req; set -- $req; path=${2:-/}; body=$ROLE
case "$path:$body" in
  /primary:primary|/replica:standby) code="200 OK" ;;
  /primary:*|/replica:*) code="503 Service Unavailable" ;;
  *:primary) code="200 OK" ;;
  *:standby) code="206 Partial Content" ;;
  *) code="503 Service Unavailable" ;;
esac
echo "$code"`
	src, _ := os.ReadFile("pgproxy.go")
	if !strings.Contains(string(src), `  /primary:primary|/replica:standby) code="200 OK" ;;`) {
		t.Fatal("pgsqlchk in pgproxy.go no longer matches this test")
	}
	if err := os.WriteFile(chk, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ req, role, want string }{
		{"GET /primary HTTP/1.0", "primary", "200 OK"},
		{"GET /primary HTTP/1.0", "standby", "503 Service Unavailable"},
		{"GET /replica HTTP/1.0", "standby", "200 OK"},
		{"GET /replica HTTP/1.0", "primary", "503 Service Unavailable"},
		{"GET / HTTP/1.0", "standby", "206 Partial Content"},
		{"GET / HTTP/1.0", "primary", "200 OK"},
		{"", "down", "503 Service Unavailable"},
	} {
		cmd := exec.Command("bash", chk)
		cmd.Stdin = strings.NewReader(c.req + "\n")
		cmd.Env = append(os.Environ(), "ROLE="+c.role)
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != c.want {
			t.Errorf("%q on a %s: %q %v, want %s", c.req, c.role, out, err, c.want)
		}
	}
}

// sql= on a physical replica: the file reaches it by replication from a
// writer that loads it, or is loaded on the writer.
func TestPGReplicaSQL(t *testing.T) {
	const f = "sql=http://files/a.sql"
	g, _ := pgGraph(t, "node0 pg:17,"+f+" node1 pg:17,master=node0,"+f)
	if g.Has("node1/postgresql/sql") {
		t.Error("a physical replica loads sql= its primary already loads")
	}
	g, _ = pgGraph(t, "node0 pg:17 node1 pg:17,master=node0,"+f)
	wantDep(t, g, "node1/postgresql/sql", "node0/postgresql/configure")

	g, _ = pgGraph(t, "node0 pg:17,"+f+" patroni node1 pg:17,"+f+" patroni:master=node0")
	if !g.Has("node0/postgresql/sql") || g.Has("node1/postgresql/sql") {
		t.Error("sql= runs on a Patroni replica, or not on the leader")
	}
	// A logical subscriber is its own primary.
	g, _ = pgGraph(t, "node0 pg:17,wal=logical node1 pg:17,master=node0,wal=logical,"+f)
	wantDep(t, g, "node1/postgresql/sql", "node1/postgresql/configure")
}

// A logical subscriber copies the schema once the source's sql= ran.
func TestPGLogicalWaitsForSourceSQL(t *testing.T) {
	g, _ := pgGraph(t, "node0 pg:17,wal=logical,sql=http://files/a.sql node1 pg:17,master=node0,wal=logical")
	wantDep(t, g, "node1/postgresql/replicate", "node0/postgresql/sql")
}

// pg_tde: a logical subscriber sets up its own keys; a Patroni replica
// does not (it is read-only), and clones after the leader's keys exist.
func TestPGTDESteps(t *testing.T) {
	g, _ := pgGraph(t, "node0 ppg:17,tde,wal=logical node1 ppg:17,tde,master=node0,wal=logical")
	wantDep(t, g, "node1/percona-postgresql/replicate", "node1/percona-postgresql/tde")

	g, _ = pgGraph(t, "node0 ppg:17,tde patroni node1 ppg:17,tde patroni:master=node0")
	if g.Has("node1/percona-postgresql/tde") {
		t.Error("a Patroni replica sets up pg_tde keys")
	}
	wantDep(t, g, "node1/patroni/start", "node0/percona-postgresql/tde")

	g, _ = pgGraph(t, "node0 ppg:17,tde node1 ppg:17,tde patroni:standby=node0")
	if g.Has("node1/percona-postgresql/tde") {
		t.Error("a standby cluster leader sets up pg_tde keys")
	}
	wantDep(t, g, "node1/patroni/start", "node0/percona-postgresql/tde")
}

// Replication into and out of Patroni: plain replicas wait for Patroni,
// pg_hba lets any user replicate, and Patroni keeps their slots.
func TestPGReplicaOfPatroni(t *testing.T) {
	g, x := pgGraph(t, "node0 pg:17 patroni node1 pg:17 patroni:master=node0 node2 pg:17,master=node1 node3 barman:source=node0,method=streaming-only")
	wantDep(t, g, "node2/postgresql/replicate", "node1/patroni/start")
	_, members := patroniCluster(x.Plan, "node0")
	slots := patroniExternalSlots(x, members)
	if !slices.Equal(slots, []string{"slot_node2", "barman"}) {
		t.Errorf("external slots %v", slots)
	}
	n := x.Node("node0")
	conf := patroniConfig(n, pgComponent(n), patroniComponent(n), "cluster1", members, "true", false, nil, slots)
	var y struct {
		Bootstrap struct {
			DCS struct {
				Ignore []map[string]string `yaml:"ignore_slots"`
			} `yaml:"dcs"`
		} `yaml:"bootstrap"`
		PostgreSQL struct {
			HBA []string `yaml:"pg_hba"`
		} `yaml:"postgresql"`
	}
	if err := yaml.Unmarshal([]byte(conf), &y); err != nil {
		t.Fatalf("%v\n%s", err, conf)
	}
	if !slices.Contains(y.PostgreSQL.HBA, "host replication all 0.0.0.0/0 md5") {
		t.Errorf("pg_hba %v", y.PostgreSQL.HBA)
	}
	if len(y.Bootstrap.DCS.Ignore) != 3 || y.Bootstrap.DCS.Ignore[0]["type"] != "logical" || y.Bootstrap.DCS.Ignore[1]["name"] != "slot_node2" {
		t.Errorf("ignore_slots %v", y.Bootstrap.DCS.Ignore)
	}
}

// A standby cluster of a plain server waits for it; its writer is the
// source, not the read-only standby leader.
func TestPatroniStandbyOfPlainPG(t *testing.T) {
	g, x := pgGraph(t, "node0 pg:17 node1 pg:17 patroni:standby=node0 node2 pg:17 patroni:master=node1")
	wantDep(t, g, "node1/patroni/start", "node0/postgresql/configure")
	for _, n := range []string{"node1", "node2"} {
		if w := pgStaticWriter(x, n); w != "node0" {
			t.Errorf("writer of %s: %s, want node0", n, w)
		}
	}
}

// Kerberos and LDAP on Patroni run after Patroni starts, on every member.
func TestPatroniKerberosLDAP(t *testing.T) {
	g, x := pgGraph(t, "node0 pg:17,kerberos-server=node2 patroni ldap-master:node3 node1 pg:17,kerberos-server=node2 patroni:master=node0 ldap-master:node3 node2 kerberos os:jammy node3 ldap")
	for _, n := range []string{"node0", "node1"} {
		wantDep(t, g, n+"/postgresql/kerberos", n+"/patroni/start")
		wantDep(t, g, n+"/ldap-master/postgresql", n+"/patroni/start")
		checks := ldapClientChecks(x, x.Node(n), componentOf(x.Node(n), func(kw string) bool { return kw == "ldap-master" }))
		if len(checks) != 2 {
			t.Errorf("%s: %d LDAP checks, want the PostgreSQL login too", n, len(checks))
		}
	}
	wantDep(t, g, "node1/postgresql/kerberos", "node0/postgresql/kerberos")

	// A physical replica waits for its copy; a logical subscriber without
	// logical-db still gets its own dba role (checked at run time).
	g, _ = pgGraph(t, "node0 pg:17,wal=logical node1 pg:17,master=node0,wal=logical ldap-master:node2 node2 ldap")
	wantDep(t, g, "node1/ldap-master/postgresql", "node1/postgresql/replicate")
}

// patroniConfScript adds the pg_hba line and the parameter to the local
// postgresql section of patroni.yml, once.
func TestPatroniConfScript(t *testing.T) {
	dir := t.TempDir()
	n := &plan.Node{Name: "node0"}
	pg := &plan.Component{Keyword: "postgresql", Spec: "17", Options: map[string]string{"password": "secret"}}
	c := &plan.Component{Keyword: "patroni", Options: map[string]string{}}
	conf := patroniConfig(n, pg, c, "cluster1", []string{"node0"}, "true", false, nil, nil)
	if err := os.WriteFile(filepath.Join(dir, "patroni.yml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	hba := `host all dba 0.0.0.0/0 ldap ldapserver=node3 ldapbasedn="ou=People,dc=percona,dc=local" ldapsearchattribute=uid`
	if err := os.WriteFile(filepath.Join(dir, "pg_hba.conf"), []byte(hba+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/etc/patroni/", dir+"/", "systemctl reload patroni", "echo reloaded", "chown postgres:", ": ").
		Replace(patroniConfScript(hba, []string{"krb_server_keyfile: /etc/postgres.keytab"}))
	script = "DATA=" + dir + "\npg() { :; }\nBIN=/bin\n" + script
	for i := 0; i < 2; i++ {
		out, err := exec.Command("bash", "-eo", "pipefail", "-c", script).CombinedOutput()
		if err != nil {
			t.Fatalf("run %d: %v: %s", i, err, out)
		}
		if reloaded := strings.Contains(string(out), "reloaded"); reloaded != (i == 0) {
			t.Errorf("run %d: reloaded %v", i, reloaded)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "patroni.yml"))
	var y struct {
		PostgreSQL struct {
			HBA        []string          `yaml:"pg_hba"`
			Parameters map[string]string `yaml:"parameters"`
		} `yaml:"postgresql"`
	}
	if err := yaml.Unmarshal(b, &y); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if len(y.PostgreSQL.HBA) == 0 || y.PostgreSQL.HBA[0] != hba || strings.Count(string(b), "ldapserver=") != 1 {
		t.Errorf("pg_hba %q", y.PostgreSQL.HBA)
	}
	if y.PostgreSQL.Parameters["krb_server_keyfile"] != "/etc/postgres.keytab" {
		t.Errorf("parameters %v", y.PostgreSQL.Parameters)
	}
}

// Patroni's scope follows pg cluster=, which pmm-client reports, unless
// patroni sets its own.
func TestPatroniScope(t *testing.T) {
	_, x := pgGraph(t, "node0 pg:17,cluster=prod patroni node1 pg:17 patroni:master=node0")
	if s := patroniScope(x, "node1"); s != "prod" {
		t.Errorf("scope %q, want prod", s)
	}
	_, x = pgGraph(t, "node0 pg:17,cluster=prod patroni:cluster=ha")
	if s := patroniScope(x, "node0"); s != "ha" {
		t.Errorf("scope %q, want ha", s)
	}
}

// A cascading repmgr standby registers under its own upstream.
func TestRepmgrUpstream(t *testing.T) {
	_, x := pgGraph(t, "node0 pg:16 repmgr node1 pg:16,master=node0 repmgr node2 pg:16,master=node1 repmgr")
	n := x.Node("node2")
	if s := repmgrRegisterScript(x, n, pgComponent(n), "node1", "secret"); !strings.Contains(s, "UP=11\n") || !strings.Contains(s, "--upstream-node-id=$UP") {
		t.Errorf("no upstream 11 for node2:\n%s", s)
	}
}

// opts-file's shared_preload_libraries keeps the libraries dbLaunch needs.
func TestPgOptsPreloadMerge(t *testing.T) {
	f := filepath.Join(t.TempDir(), "pg.conf")
	if err := os.WriteFile(f, []byte("shared_preload_libraries = 'pg_stat_statements, pg_tde'\nwork_mem = 8MB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &plan.Component{Keyword: "postgresql", Spec: "16", Options: map[string]string{"opts-file": f}}
	script, err := pgOptsFileScript(c, "pg_tde", "repmgr")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, `shared_preload_libraries = '\''repmgr,pg_stat_statements,pg_tde'\''`) {
		t.Errorf("no merged line:\n%s", script)
	}
	if script, _ := pgOptsFileScript(c, "pg_tde"); strings.Contains(script, "# dblaunch:") {
		t.Errorf("a list that has every library was rewritten:\n%s", script)
	}
	params, _, err := pgOptsMerged(c, []string{"repmgr"})
	if err != nil || params["shared_preload_libraries"] != "repmgr,pg_stat_statements,pg_tde" {
		t.Errorf("merged %v %v", params, err)
	}
	// Patroni: one shared_preload_libraries key, with pg_tde.
	pg := &plan.Component{Keyword: "percona-postgresql", Spec: "17", Options: map[string]string{"password": "secret", "tde": ""}}
	conf := patroniConfig(&plan.Node{Name: "node0"}, pg, &plan.Component{Keyword: "patroni", Options: map[string]string{}},
		"cluster1", []string{"node0"}, "true", false, []string{`shared_preload_libraries: "pg_tde,pg_stat_statements"`}, nil)
	var y map[string]any
	if err := yaml.Unmarshal([]byte(strings.NewReplacer("DBLAUNCH_DATA", "/d", "DBLAUNCH_BIN", "/b").Replace(conf)), &y); err != nil {
		t.Errorf("patroni.yml: %v", err)
	}
}

// kerberos-pg (0.3.10 box run): node2's verify wrote on node1 while
// node1's Kerberos step restarted PostgreSQL.
func TestPGRetryRestart(t *testing.T) {
	calls := 0
	err := pgRetryRestart(context.Background(), func() error {
		calls++
		if calls < 3 {
			return errors.New("FATAL:  terminating connection due to administrator command")
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Errorf("err = %v after %d calls", err, calls)
	}
	calls = 0
	err = pgRetryRestart(context.Background(), func() error { calls++; return errors.New("relation does not exist") })
	if err == nil || calls != 1 {
		t.Errorf("a real error was retried: %v after %d calls", err, calls)
	}
}
