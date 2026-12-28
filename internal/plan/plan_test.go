package plan

import (
	"strings"
	"testing"
)

func TestBuildExitCodes(t *testing.T) {
	cases := []struct {
		args string
		fast bool
		code int
		msg  string // substring of the error
	}{
		{"ps:8.4 node1 ps:8.4,master=node0", false, CodeOK, ""},
		{"pg node1 pg,master=node0,wal=logical", false, CodeOK, ""}, // comma form keeps options
		{"bar", false, CodeUnknownKeyword, `Did you mean "barman"`},
		{"ps:8.4,mastr=node0 node1 ps", false, CodeUnknownOption, `Did you mean "master"`},
		{"node01 ps", false, CodeUnknownKeyword, "not a node name"},
		{"node1x ps", false, CodeUnknownKeyword, "not a node name"},
		{"ps node1 ps,master=node3", false, CodeUnknownOption, "not in this deploy"},
		{"ps,master=node0", false, CodeUnknownOption, "points at the node itself"},
		{"pg:docker-image pgbackrest", false, CodeImageMixed, "cannot share a node"},
		{"pxc,docker-image", false, CodeUnknownOption, "has no image-based deploy"},
		{"os:el11 ps", false, CodeUnknownVersion, "unknown OS"},
		{"provider:lxd ps", false, CodeUnknownOption, "unknown provider"},
		{"haproxy-pg:node1,node5 node1 pg", false, CodeUnknownOption, "node5"},
		{"default ps node1 ps,master=default", false, CodeOK, ""},
		{"k3d ps", false, CodeUnknownOption, "Kubernetes keywords"},
		{"valkey:unstable,docker-image", false, CodeOK, ""},
		{"psmdb:8.0,replica-set=rs0 node1 psmdb:8.0,replica-set=rs0,primary=node0", false, CodeOK, ""},
		{"pxc node1 pxc,master=node0 node1 pxc,master=node0,galera", false, CodeError, "pxc is given twice"},
		{"k3d k8s-pg k8s-pg,standby", false, CodeOK, ""},
		{"pg:17 node1 pg:16,master=node0", false, CodeUnknownOption, "needs the same major"},
		{"ppg:17 patroni node1 ppg:16 patroni:master=node0", false, CodeUnknownOption, "needs the same major"},
		{"pg:16 node1 pg:17,master=node0,wal=logical", false, CodeOK, ""},
		{"pg:17 node1 pg:16,master=node0", true, CodeUnknownOption, "needs the same major"},
		{"pg:17 repmgr:5.5", false, CodeUnknownVersion, "repmgr takes no version"},
		{"pg:17 node1 pgbouncer:1.26.2,node0", false, CodeOK, ""},
		// Reported on 0.3.8: version= was listed but never read.
		{"pg,version=16.4", false, CodeOK, ""},
		{"pg:17,version=16", false, CodeUnknownVersion, "two versions"},
		// Patroni members are physical copies: wal=logical does not change that.
		{"ppg:17 patroni node1 ppg:16,wal=logical patroni:master=node0", false, CodeUnknownOption, "needs the same major"},
		{"pg:17 node1 pg:17,master=node0 node2 pg:17,master=node1", false, CodeOK, ""},
		{"pg:16,wal=logical node1 pg:17,master=node0,logical-db=postgres", false, CodeOK, ""},
	}
	for _, c := range cases {
		_, errs := Build(strings.Fields(c.args), Options{Fast: c.fast})
		if got := errs.ExitCode(); got != c.code {
			t.Errorf("%q: exit %d, want %d\n%v", c.args, got, c.code, errs)
			continue
		}
		if c.msg != "" && !strings.Contains(errs.Error(), c.msg) {
			t.Errorf("%q: error %q does not contain %q", c.args, errs.Error(), c.msg)
		}
	}
}

func TestBuildPlan(t *testing.T) {
	p, errs := Build(strings.Fields(
		"minio:docker-image node1 os:el9 psmdb:8.0,replica-set=rs0 pbm:s3=node0/backup "+
			"node2 os:el9 psmdb:8.0,replica-set=rs0,master=node1 pbm:s3=node0/backup "+
			"node3 mongos-cfg:node1 node4 mongos-shard:rs0/node1,node2"), Options{})
	if errs != nil {
		t.Fatal(errs)
	}
	if len(p.Nodes) != 5 {
		t.Fatalf("nodes = %d", len(p.Nodes))
	}
	if n := p.Nodes[0]; n.Provider != ProviderImage || n.OS != "" {
		t.Errorf("node0 = %+v", n)
	}
	n1 := p.Nodes[1]
	if n1.OS != "el9" || n1.Provider != ProviderOS {
		t.Errorf("node1 = %+v", n1)
	}
	psmdb := n1.Components[0]
	if psmdb.Keyword != "percona-server-mongodb" || psmdb.Typed != "psmdb" || psmdb.Spec != "8.0" {
		t.Errorf("psmdb = %+v", psmdb)
	}
	if psmdb.Options["user"] != "dba" || psmdb.Options["password"] != "secret" {
		t.Errorf("psmdb defaults = %v", psmdb.Options)
	}
	pbm := n1.Components[1]
	if len(pbm.Refs) != 1 || pbm.Refs[0].Node != "node0" || pbm.Refs[0].Extra != "backup" {
		t.Errorf("pbm refs = %+v", pbm.Refs)
	}
	if r := p.Nodes[2].Components[0].Refs; len(r) != 1 || r[0].Option != "master" || r[0].Node != "node1" {
		t.Errorf("node2 master ref = %+v", r)
	}
	pb, errs := Build(strings.Fields("pg:17 node1 pg:17,master=node0 node2 pgbouncer:node0,node1"), Options{})
	if errs != nil {
		t.Fatal(errs)
	}
	if nl := pb.Nodes[2].Components[0].Nodes; strings.Join(nl, ",") != "node0,node1" {
		t.Errorf("pgbouncer nodes = %v", nl)
	}
	if r := p.Nodes[4].Components[0].Refs; len(r) != 2 || r[0].Extra != "rs0" {
		t.Errorf("mongos refs = %+v", r)
	}
}

// A space after a trailing backslash reaches dblaunch as a lone " ".
func TestSpaceArgument(t *testing.T) {
	_, errs := Build([]string{"ps", " "}, Options{})
	if got := errs.ExitCode(); got != CodeUnknownKeyword {
		t.Fatalf("exit %d, want %d", got, CodeUnknownKeyword)
	}
	if !strings.Contains(errs.Error(), "space after a \\") {
		t.Errorf("error %q does not point at the backslash", errs.Error())
	}
}

func TestClosestIsDeterministic(t *testing.T) {
	first := closest("bar", []string{"pxc", "pg", "pmm", "barman", "k3d", "os"})
	for i := 0; i < 50; i++ {
		if got := closest("bar", []string{"os", "k3d", "barman", "pmm", "pg", "pxc"}); got != first {
			t.Fatalf("closest changed: %q then %q", first, got)
		}
	}
}

func TestFastFallsBackToOSNodes(t *testing.T) {
	p, perr := Build(strings.Fields("ps:8.4 node1 ps:8.4,master=node0 node2 percona-proxysql:master=node0"), Options{Namespace: "t", Fast: true})
	if perr != nil {
		t.Fatal(perr)
	}
	want := []string{ProviderImage, ProviderImage, ProviderOS}
	for i, n := range p.Nodes {
		if n.Provider != want[i] {
			t.Errorf("%s: provider %s, want %s", n.Name, n.Provider, want[i])
		}
	}
}

func TestPgbouncerVersion(t *testing.T) {
	p, errs := Build(strings.Fields("pg:17 node1 pgbouncer:1.26.2,node0"), Options{})
	if !errs.Empty() {
		t.Fatal(errs)
	}
	c := p.Nodes[1].Components[0]
	if c.Spec != "1.26.2" || len(c.Nodes) != 1 || c.Nodes[0] != "node0" {
		t.Errorf("spec %q nodes %v", c.Spec, c.Nodes)
	}
}

// pg,version=16.4 installs 16.4: a tester got 18.7 on 0.3.8.
func TestVersionOption(t *testing.T) {
	p, errs := Build(strings.Fields("pg,version=16.4"), Options{})
	if !errs.Empty() {
		t.Fatal(errs)
	}
	c := p.Nodes[0].Components[0]
	if c.Spec != "16.4" {
		t.Fatalf("spec %q, want 16.4", c.Spec)
	}
	if c.Release != nil && !strings.HasPrefix(c.Release.Version, "16.4") {
		t.Errorf("resolved %s, want 16.4", c.Release.Version)
	}
	if _, set := c.Options["version"]; set {
		t.Error("version= left in the options")
	}
}

// logical-db= on a replica makes it a logical replica: the example in
// instructions.md gave a streaming replica on 0.3.8.
func TestLogicalDBImpliesLogical(t *testing.T) {
	p, errs := Build(strings.Fields("pg:17,wal=logical node1 pg:17,master=node0,logical-db=postgres"), Options{})
	if !errs.Empty() {
		t.Fatal(errs)
	}
	if w := p.Nodes[1].Components[0].Get("wal"); w != "logical" {
		t.Errorf("node1 wal=%q, want logical", w)
	}
	p, _ = Build(strings.Fields("pg:17,logical-db=postgres"), Options{})
	if w := p.Nodes[0].Components[0].Get("wal"); w != "" {
		t.Errorf("a source with logical-db got wal=%q", w)
	}
}

// Tools log in with the server's credentials unless given their own:
// sysbench on a ps:8.4,password=foo node tried "secret" (0.3.9 review).
func TestInheritCredentials(t *testing.T) {
	cases := []struct {
		args       string
		node, comp int
		user, pass string
	}{
		{"ps:8.4,password=foo sysbench:oltprw", 0, 1, "root", "foo"},
		{"ps:8.4,password=foo node1 sysbench:oltprw,mysql=node0", 1, 0, "root", "foo"},
		{"ps:8.4,password=foo node1 percona-proxysql:master=node0", 1, 0, "root", "foo"},
		{"ps:8.4,password=foo node1 percona-proxysql:master=node0,password=bar", 1, 0, "root", "bar"},
		{"pg:17,user=bob,password=x node1 barman:source=node0", 1, 0, "bob", "x"},
		{"pg:17 node1 barman:source=node0", 1, 0, "postgres", "secret"},
		{"ps:8.4,password=foo node1 percona-proxysql:master=node0 node2 sysbench:oltprw,mysql=node1,port=6033", 2, 0, "root", "foo"},
		{"node2 sysbench:oltprw,mysql=node1,port=6033 node1 percona-proxysql:master=node0 node0 ps:8.4,password=foo", 0, 0, "root", "foo"},
	}
	for _, tc := range cases {
		p, errs := Build(strings.Fields(tc.args), Options{})
		if !errs.Empty() {
			t.Fatalf("%s: %v", tc.args, errs)
		}
		c := p.Nodes[tc.node].Components[tc.comp]
		if c.Get("user") != tc.user || c.Get("password") != tc.pass {
			t.Errorf("%s: %s logs in as %s/%s, want %s/%s", tc.args, c.Keyword, c.Get("user"), c.Get("password"), tc.user, tc.pass)
		}
	}
}

// --fast with an option the image does not apply deploys a full OS node;
// docker-image refuses it.
func TestImageOptions(t *testing.T) {
	p, errs := Build(strings.Fields("pg:17,user=bob node1 pg:17,master=node0"), Options{Fast: true})
	if !errs.Empty() {
		t.Fatal(errs)
	}
	if p.Nodes[0].Provider != ProviderOS || p.Nodes[1].Provider != ProviderImage {
		t.Errorf("providers %s %s, want os image", p.Nodes[0].Provider, p.Nodes[1].Provider)
	}
	if _, errs := Build(strings.Fields("pg:17,user=bob,docker-image"), Options{}); errs.Empty() {
		t.Error("docker-image with user= was accepted")
	}
	if _, errs := Build(strings.Fields("pg:17,memory=2g,docker-image"), Options{}); !errs.Empty() {
		t.Errorf("an image option was refused: %v", errs)
	}
}

func TestNodeListOptions(t *testing.T) {
	p, errs := Build(strings.Fields("pg:17,password=foo node1 pgbouncer:node0,password=foo"), Options{})
	if !errs.Empty() {
		t.Fatal(errs)
	}
	c := p.Nodes[1].Components[0]
	if c.Get("password") != "foo" || len(c.Nodes) != 1 {
		t.Errorf("options %v nodes %v", c.Options, c.Nodes)
	}
}

// A reference to a node that runs the wrong thing fails in plan, not
// half way through the deploy (0.3.9 review).
func TestRefTargets(t *testing.T) {
	bad := []string{
		"ps:8.4 pmm-client:server=node1 node1 ps:8.4",
		"pg:17 node1 percona-proxysql:master=node0",
		"ps:8.4 node1 nfs-client",
		"ps:8.4 node1 pg:17 barman:source=node0",
		"ps:8.4 node1 ps:8.4,kerberos-server=node0",
		"psmdb:8.0 node1 pgbouncer:node0",
	}
	for _, a := range bad {
		if _, errs := Build(strings.Fields(a), Options{}); errs.Empty() {
			t.Errorf("accepted: %s", a)
		}
	}
	good := []string{
		"pmm-server:docker-image node1 ps:8.4 pmm-client:server=node0",
		"ps:8.4 node1 percona-proxysql:master=node0",
		"pg:17 node1 barman:source=node0",
		// Installed but not registered: the prebuilt images (0.3.10 broke them).
		"ps:8.4 pmm-client",
		"psmdb:8.0 pbm pmm-client",
	}
	for _, a := range good {
		if _, errs := Build(strings.Fields(a), Options{}); !errs.Empty() {
			t.Errorf("%s: %v", a, errs)
		}
	}
}

// A PMM 2 server got a PMM 3 client (0.3.9 review).
func TestPMMClientFollowsServer(t *testing.T) {
	p, errs := Build(strings.Fields("ps:8.4 pmm-client:server=node1 node1 pmm-server:2.44.0,docker-image"), Options{})
	if !errs.Empty() {
		t.Fatal(errs)
	}
	if s := p.Nodes[0].Components[1].Spec; s != "2" {
		t.Errorf("pmm-client spec %q, want 2", s)
	}
	if _, errs := Build(strings.Fields("ps:8.4 pmm-client:3.5.0,server=node1 node1 pmm-server:2.44.0,docker-image"), Options{}); errs.Empty() {
		t.Error("a PMM 3 client of a PMM 2 server was accepted")
	}
}

// Windows nodes run PostgreSQL for now; what they do not run yet fails in
// plan, before a 5 GB ISO is downloaded.
func TestWindowsNodes(t *testing.T) {
	good := []string{
		"os:win2022 pg:17",
		"os:windows-server-2022 pg:17 node1 os:win2022 pg:17,master=node0",
		"os:win2022 pg:16,password=abc,sql=https://example.com/a.sql",
		"os:win2022",
		"os:win2022 pg:17 node1 ps:8.4",
	}
	for _, a := range good {
		p, errs := Build(strings.Fields(a), Options{})
		if !errs.Empty() {
			t.Errorf("refused %s: %v", a, errs)
			continue
		}
		if p.Nodes[0].Provider != ProviderWindows || p.Nodes[0].OS != "win2022" {
			t.Errorf("%s: node0 is %s %s", a, p.Nodes[0].Provider, p.Nodes[0].OS)
		}
	}
	if p, _ := Build(strings.Fields("os:win2022 pg:17"), Options{Fast: true}); p.Nodes[0].Provider != ProviderWindows {
		t.Errorf("--fast made a Windows node %s", p.Nodes[0].Provider)
	}
	bad := map[string]int{
		"os:win2022 ps:8.4":                         CodeUnknownOption,
		"os:win2022 psmdb:8.0":                      CodeUnknownOption,
		"os:win2022 pg:17 patroni":                  CodeUnknownOption,
		"os:win2022 pg:17,wal=logical":              CodeUnknownOption,
		"os:win2022 pg:17 node1 pg:17,master=node0": CodeUnknownOption,
		"pg:17 node1 os:win2022 pg:17,master=node0": CodeUnknownOption,
		"os:win2022 pg:17,docker-image":             CodeImageMixed,
		"os:win2019 pg:17":                          CodeUnknownVersion,
	}
	for a, code := range bad {
		_, errs := Build(strings.Fields(a), Options{})
		if errs.Empty() {
			t.Errorf("accepted: %s", a)
			continue
		}
		if errs.ExitCode() != code {
			t.Errorf("%s: code %d, want %d (%v)", a, errs.ExitCode(), code, errs)
		}
	}
	if _, errs := Build(strings.Fields("os:win2022 pg:17"), Options{Arch: "aarch64"}); errs.Empty() {
		t.Errorf("accepted Windows on aarch64")
	}
}
