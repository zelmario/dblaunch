package recipes

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/plan"
	"gopkg.in/yaml.v3"
)

// mongoGraph plans a deploy and builds the configuration steps of every
// node, as deploy does after the nodes boot.
func mongoGraph(t *testing.T, args string) (*engine.Graph, *Ctx, error) {
	t.Helper()
	t.Setenv("DBLAUNCH_HOME", t.TempDir())
	p, errs := plan.Build(strings.Fields(args), plan.Options{Namespace: "t"})
	if errs != nil {
		t.Fatalf("plan: %v", errs)
	}
	g := engine.NewGraph()
	x := &Ctx{Plan: p, Scope: docker.NewScope("u", "t")}
	UsePlan(p)
	for _, n := range p.Nodes {
		g.Add(engine.Step{ID: BootStep(n.Name), Node: n.Name, Run: func(context.Context) error { return nil }})
		for _, c := range n.Components {
			if r, ok := Lookup(c.Keyword); ok && r.Steps != nil {
				r.Steps(g, x, n, c)
			}
		}
	}
	return g, x, g.Validate()
}

func stepOf(g *engine.Graph, id string) *engine.Step {
	var s *engine.Step
	g.Each(func(st *engine.Step) {
		if st.ID == id {
			s = st
		}
	})
	return s
}

func hasDep(s *engine.Step, dep string) bool {
	for _, d := range s.Deps {
		if d == dep {
			return true
		}
	}
	return false
}

func nodeOf(x *Ctx, name string) *plan.Node { return x.Node(name) }

// The keyfile is kept per namespace: a member added later (deploy --keep)
// or a playbook run must write the key the running members have.
func TestMongoKeyfilePersisted(t *testing.T) {
	t.Setenv("DBLAUNCH_HOME", t.TempDir())
	k1 := mongoKeyfile("ns1", "rs0")
	if k1 == "" || k1 != mongoKeyfile("ns1", "cfg0") {
		t.Fatal("the replica sets of a namespace do not share one key")
	}
	// A new dblaunch process reads the key from the data directory.
	keyfileMu.Lock()
	keyfiles = map[string]string{}
	keyfileMu.Unlock()
	if k := mongoKeyfile("ns1", "rs0"); k != k1 {
		t.Errorf("key not reused: %q, want %q", k, k1)
	}
	if mongoKeyfile("ns2", "rs0") == k1 {
		t.Error("two namespaces share a key")
	}
	if fi, err := os.Stat(mongoKeyfilePath("ns1")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("key file: %v %v", fi, err)
	}
	// A key already on the node is kept, and the owner works on Debian,
	// where the mongodb-org user is mongodb.
	s := mongoKeyfileScript("/etc/rs0-keyfile", k1)
	if !strings.Contains(s, "[ -s /etc/rs0-keyfile ] ||") || !strings.Contains(s, "id -un mongodb") || strings.Contains(s, "mongod:mongod") {
		t.Errorf("keyfile script:\n%s", s)
	}
	c := &plan.Component{Keyword: "mongodb", Options: map[string]string{"replica-set": "rs0", "user": "dba", "password": "secret"}}
	x := &Ctx{Plan: &plan.Plan{}, Scope: docker.NewScope("u", "ns1")}
	script, err := mongoConfigureScript(x, c, "rs0", "dba", "secret", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, "chown mongod:mongod") || !strings.Contains(script, s) {
		t.Errorf("configure script does not use the keyfile script:\n%s", script)
	}
}

// pbm on the secondaries only is refused.
func TestPBMWithoutRootPBM(t *testing.T) {
	// PBM needs an agent next to every mongod: backups failed with "no
	// progress from leader" on the box, so plan refuses the topology.
	_, errs := plan.Build(strings.Fields("node0 psmdb:8.0,replica-set=rs0 node1 psmdb:8.0,replica-set=rs0,master=node0 pbm node2 psmdb:8.0,replica-set=rs0,master=node0 pbm"), plan.Options{Namespace: "t"})
	if errs == nil || !strings.Contains(errs.Error(), "pbm-agent next to every mongod") {
		t.Errorf("errs = %v", errs)
	}
}

// master= naming a member that joined itself.
func TestMongoCascadingMaster(t *testing.T) {
	g, x, err := mongoGraph(t, "node0 psmdb:8.0,replica-set=rs0 node1 psmdb:8.0,replica-set=rs0,master=node0 node2 psmdb:8.0,replica-set=rs0,master=node1")
	if err != nil {
		t.Fatal(err)
	}
	j := stepOf(g, "node2/percona-server-mongodb/join")
	if !hasDep(j, "node0/percona-server-mongodb/initiate") {
		t.Errorf("join deps %v", j.Deps)
	}
	if mongoRoot(x, "node2") != "node0" {
		t.Error("root of node2")
	}
	// rs.add goes to the primary through the replica set, not to a
	// member with directConnection.
	s := mongoAddMemberScript("node2", "rs0", "node0", "dba", "secret")
	if !strings.Contains(s, "\nt='mongodb://dba:secret@node0:27017/admin?authSource=admin&replicaSet=rs0'\n") {
		t.Errorf("add script:\n%s", s)
	}
	loop := &Ctx{Plan: &plan.Plan{Nodes: []*plan.Node{
		testNode("node0", 0, "percona-server-mongodb", map[string]string{"replica-set": "rs0", "master": "node1"}),
		testNode("node1", 1, "percona-server-mongodb", map[string]string{"replica-set": "rs0", "master": "node0"}),
	}}}
	if r := mongoRoot(loop, "node0"); r != "" {
		t.Errorf("loop root %q", r)
	}
}

// After a failover node0 is a secondary: a rerun waits for any primary and
// only a primary creates the user.
func TestMongoInitiateRerun(t *testing.T) {
	s := mongoInitiateScript("node0", "rs0", false, "dba", "secret")
	for _, want := range []string{"fresh ? h.isWritablePrimary : !!h.primary", "if (db.hello().isWritablePrimary) {", "r.ok === 0"} {
		if !strings.Contains(s, want) {
			t.Errorf("initiate script has no %q:\n%s", want, s)
		}
	}
}

// The YAML of mongod.conf keeps 2-space indentation, and the LDAP and
// Kerberos edits keep authorization and keyFile under security and one
// setParameter section.
func TestMongoConfEdits(t *testing.T) {
	c := &plan.Component{Keyword: "percona-server-mongodb", Options: map[string]string{}}
	base := mongoConfig(c, "rs0")
	merged, err := mergeMongoYAML(base, "setParameter:\n  diagnosticDataCollectionEnabled: false\n  authenticationMechanisms: SCRAM-SHA-256\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(merged, "\n  authorization: enabled\n") || strings.Contains(merged, "\n    authorization") {
		t.Errorf("merged with 4-space indent:\n%s", merged)
	}
	// Kerberos first (before initiate), then LDAP: both mechanisms stay.
	out, err := editMongoConfText(merged, func(conf map[string]any) { addMongoAuthMechanisms(conf, "GSSAPI") })
	if err != nil {
		t.Fatal(err)
	}
	out, err = editMongoConfText(out, func(conf map[string]any) {
		mongoSection(conf, "security")["ldap"] = mongoNativeLDAP("node9", "it's secret")
		addMongoAuthMechanisms(conf, "PLAIN")
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "setParameter:") != 1 {
		t.Errorf("setParameter appears more than once:\n%s", out)
	}
	var y struct {
		Security struct {
			Authorization string `yaml:"authorization"`
			KeyFile       string `yaml:"keyFile"`
			LDAP          struct {
				Servers string `yaml:"servers"`
				Bind    struct {
					QueryPassword string `yaml:"queryPassword"`
				} `yaml:"bind"`
			} `yaml:"ldap"`
		} `yaml:"security"`
		SetParameter map[string]any `yaml:"setParameter"`
	}
	if err := yaml.Unmarshal([]byte(out), &y); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if y.Security.Authorization != "enabled" || y.Security.KeyFile != "/etc/rs0-keyfile" || y.Security.LDAP.Servers != "node9" ||
		y.Security.LDAP.Bind.QueryPassword != "it's secret" {
		t.Errorf("security: %+v\n%s", y.Security, out)
	}
	if y.SetParameter["authenticationMechanisms"] != "SCRAM-SHA-256,GSSAPI,PLAIN" || y.SetParameter["diagnosticDataCollectionEnabled"] != false {
		t.Errorf("setParameter: %v", y.SetParameter)
	}
	// Twice is the same as once (playbook).
	again, _ := editMongoConfText(out, func(conf map[string]any) { addMongoAuthMechanisms(conf, "PLAIN", "GSSAPI") })
	if again != out {
		t.Errorf("not idempotent:\n%s\n%s", out, again)
	}
	fresh, _ := editMongoConfText(base, func(conf map[string]any) { addMongoAuthMechanisms(conf, "PLAIN") })
	if !strings.Contains(fresh, "authenticationMechanisms: SCRAM-SHA-1,SCRAM-SHA-256,PLAIN") {
		t.Errorf("default mechanisms:\n%s", fresh)
	}
}

// dblaunch_msh runs mongosh with directConnection, or the legacy mongo
// shell without it (PSMDB 4.4 and 5.0 ship no mongosh everywhere).
func TestMongoShellFallback(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	for _, sh := range []string{"mongo", "mongosh"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, sh), []byte("#!"+bash+"\necho "+sh+" \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bash, "-c", mongoShellFunc+`dblaunch_msh "mongodb://h:27017/?authSource=%24external" --eval x`)
		cmd.Env = []string{"PATH=" + dir}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", sh, err, out)
		}
		want := sh + " --quiet --norc mongodb://h:27017/?authSource=%24external --eval x"
		if sh == "mongosh" {
			want = "mongosh --quiet --norc mongodb://h:27017/?authSource=%24external&directConnection=true --eval x"
		}
		if strings.TrimSpace(string(out)) != want {
			t.Errorf("got %q, want %q", out, want)
		}
	}
	// The LDAP and Kerberos scripts go through it.
	for _, f := range []string{"ldap.go", "kerberos.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "mongosh --quiet") {
			t.Errorf("%s calls mongosh directly", f)
		}
	}
}

// Nodes without a running mongod: ldap-master on mongos, kerberos-server
// with start-db=0, ldap-master with start-db=0.
func TestMongoWithoutMongod(t *testing.T) {
	for _, args := range []string{
		"node0 ldap node1 psmdb:8.0,replica-set=cfg0,role=cfg node2 psmdb:8.0,replica-set=rs0,role=shard node3 psmdb:8.0 ldap-master:node0 mongos-cfg:cfg0/node1 mongos-shard:rs0/node2",
		"node0 os:jammy kerberos node1 psmdb:8.0,start-db=0,kerberos-server=node0",
		"node0 os:jammy kerberos node1 psmdb:8.0,kerberos-server=node0 mongos-cfg:cfg0/node2 node2 psmdb:8.0,replica-set=cfg0,role=cfg",
	} {
		if _, _, err := mongoGraph(t, args); err != nil {
			t.Errorf("%s: %v", args, err)
		}
	}
	g, x, err := mongoGraph(t, "node0 ldap node1 psmdb:8.0,start-db=0 ldap-master:node0")
	if err != nil {
		t.Fatal(err)
	}
	if stepOf(g, "node1/ldap-master/mongodb") != nil {
		t.Error("LDAP step without mongod")
	}
	n := nodeOf(x, "node1")
	if checks := ldapClientChecks(x, n, n.Components[1]); len(checks) != 1 {
		t.Errorf("checks without mongod: %d", len(checks))
	}
}

// Kerberos (GSSAPI) and LDAP with saslauthd on one node: the LDAP step
// runs after the Kerberos restart, and each adds its mechanism.
func TestMongoKerberosAndLDAP(t *testing.T) {
	g, _, err := mongoGraph(t, "node0 os:jammy kerberos node1 ldap node2 psmdb:8.0,kerberos-server=node0 ldap-master:node1")
	if err != nil {
		t.Fatal(err)
	}
	if !hasDep(stepOf(g, "node2/percona-server-mongodb/initiate"), "node2/percona-server-mongodb/kerberos") {
		t.Error("initiate does not wait for the Kerberos restart")
	}
	if !hasDep(stepOf(g, "node2/ldap-master/mongodb"), "node2/percona-server-mongodb/initiate") {
		t.Error("the LDAP step does not run after initiate")
	}
}

// MongoDB Community has no LDAP or Kerberos authentication: plan says
// so instead of leaving a mongod that refuses logins.
func TestMongoCommunityLDAP(t *testing.T) {
	// Plan refuses it first; the recipe keeps its own guard for saved
	// plans from older releases.
	_, errs := plan.Build(strings.Fields("node0 ldap node1 mongodb:8.0 ldap-master:node0"), plan.Options{Namespace: "t"})
	if errs == nil || !strings.Contains(errs.Error(), "Community") {
		t.Errorf("errs = %v", errs)
	}
}

// psmdb-kerberos-ldap (0.3.10 box run): the Kerberos user was created
// while the LDAP step restarted mongod, and both edit mongod.conf.
func TestMongoKerberosLDAPOrder(t *testing.T) {
	g, _, err := mongoGraph(t, "kerberos os:jammy node1 ldap node2 os:jammy psmdb:8.0,kerberos-server=node0 ldap-master:node1")
	if err != nil {
		t.Fatal(err)
	}
	ldap := stepOf(g, "node2/ldap-master/mongodb")
	user := stepOf(g, "node2/percona-server-mongodb/kerberos-user")
	if ldap == nil || user == nil {
		t.Fatal("missing steps")
	}
	if !slices.Contains(ldap.Deps, "node2/percona-server-mongodb/kerberos") {
		t.Errorf("LDAP step does not wait for Kerberos: %v", ldap.Deps)
	}
	if !slices.Contains(user.Deps, "node2/ldap-master/mongodb") {
		t.Errorf("Kerberos user does not wait for LDAP: %v", user.Deps)
	}
}

// psmdb-kerberos-ldap (0.3.10 box run): LDAP wrote mech_list: plain to
// mongod's SASL file, and GSSAPI logins failed with "Couldn't find mech".
func TestMongoLDAPKeepsGSSAPI(t *testing.T) {
	g, x, err := mongoGraph(t, "kerberos os:jammy node1 ldap node2 os:jammy psmdb:8.0,kerberos-server=node0 ldap-master:node1")
	if err != nil {
		t.Fatal(err)
	}
	var scripts []string
	x.exec = func(_ context.Context, node, script string) (string, error) {
		if node == "node2" {
			scripts = append(scripts, script)
		}
		return "authenticationMechanisms: SCRAM-SHA-256\n", nil
	}
	_ = stepOf(g, "node2/ldap-master/mongodb").Run(context.Background())
	if !strings.Contains(strings.Join(scripts, "\n"), "mech_list: plain gssapi") {
		t.Errorf("mech_list drops GSSAPI")
	}
}
