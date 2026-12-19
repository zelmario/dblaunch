package recipes

import (
	"regexp"
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/plan"
)

// testNode builds a plan node with one component and its options.
func testNode(name string, index int, kw string, opts map[string]string) *plan.Node {
	return &plan.Node{Name: name, Index: index, Components: []*plan.Component{{Keyword: kw, Options: opts}}}
}

func TestGaleraCluster(t *testing.T) {
	// node0 is the root without the galera option; node1 and node2 join it;
	// node3 is an async replica of node0, outside the cluster.
	p := &plan.Plan{Nodes: []*plan.Node{
		testNode("node0", 0, "mariadb", map[string]string{}),
		testNode("node1", 1, "mariadb", map[string]string{"master": "node0", "galera": ""}),
		testNode("node2", 2, "mariadb", map[string]string{"master": "node1", "galera": ""}),
		testNode("node3", 3, "mariadb", map[string]string{"master": "node0"}),
	}}
	for _, name := range []string{"node0", "node1", "node2"} {
		root, members := galeraCluster(p, name, isMariaDB)
		if root != "node0" || strings.Join(members, ",") != "node0,node1,node2" {
			t.Errorf("%s: root %q, members %v", name, root, members)
		}
	}
	if root, members := galeraCluster(p, "node3", isMariaDB); root != "node3" || len(members) != 1 {
		t.Errorf("node3: root %q, members %v, want an async replica alone", root, members)
	}
	if !mariadbInGalera(p, p.Nodes[0], p.Nodes[0].Components[0]) {
		t.Error("the root that members point at with galera is a Galera member")
	}
	if mariadbInGalera(p, p.Nodes[3], p.Nodes[3].Components[0]) {
		t.Error("an async replica is not a Galera member")
	}
}

func TestGaleraClusterLoop(t *testing.T) {
	// A master= loop must not hang.
	p := &plan.Plan{Nodes: []*plan.Node{
		testNode("node0", 0, "percona-xtradb-cluster", map[string]string{"master": "node1", "galera": ""}),
		testNode("node1", 1, "percona-xtradb-cluster", map[string]string{"master": "node0", "galera": ""}),
	}}
	if _, members := galeraCluster(p, "node0", isPXC); len(members) == 0 {
		t.Error("no members for a master= loop")
	}
}

func TestPgpassEsc(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                "plain",
		"verysecretpassword1^": "verysecretpassword1^",
		`a:b`:                  `a\:b`,
		`a\b`:                  `a\\b`,
		`a\:b`:                 `a\\\:b`,
	} {
		if got := pgpassEsc(in); got != want {
			t.Errorf("pgpassEsc(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDisableUnits(t *testing.T) {
	got := disableUnits("mysqld.service", "mysql.service")
	// One systemctl call per unit: systemd 255 does nothing for a list
	// with a missing unit.
	if !strings.Contains(got, "for u in mysqld.service mysql.service;") || !strings.Contains(got, `systemctl disable "$u"`) {
		t.Errorf("disableUnits = %q", got)
	}
}

func TestNewUUID(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		u := newUUID()
		if !re.MatchString(u) {
			t.Fatalf("newUUID() = %q, not a version 4 UUID", u)
		}
		if seen[u] {
			t.Fatalf("newUUID() repeated %q", u)
		}
		seen[u] = true
	}
}

func TestShared(t *testing.T) {
	x := &Ctx{}
	calls := 0
	gen := func() string { calls++; return newUUID() }
	a, b := x.Shared("galera/node0", gen), x.Shared("galera/node0", gen)
	if a != b || calls != 1 {
		t.Errorf("Shared returned %q and %q with %d calls, want one value", a, b, calls)
	}
	if x.Shared("galera/node3", gen) == a {
		t.Error("two keys share a value")
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote(`it's`); got != `'it'\''s'` {
		t.Errorf("shellQuote = %s", got)
	}
	if got := sqlString(`it's \x`); got != `'it''s \\x'` {
		t.Errorf("sqlString = %s", got)
	}
}
