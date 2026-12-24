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
			"node3 pgbouncer:node1,node2 node4 mongos-shard:rs0/node1,node2"), Options{})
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
	if nl := p.Nodes[3].Components[0].Nodes; strings.Join(nl, ",") != "node1,node2" {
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
