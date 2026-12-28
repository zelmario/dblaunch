package recipes

import (
	"context"
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/plan"
)

func winGraph(t *testing.T, args string) (*engine.Graph, *Ctx) {
	t.Helper()
	p, errs := plan.Build(strings.Fields(args), plan.Options{})
	if !errs.Empty() {
		t.Fatal(errs)
	}
	g := engine.NewGraph()
	x := &Ctx{Plan: p}
	for _, n := range p.Nodes {
		g.Add(engine.Step{ID: BootStep(n.Name), Node: n.Name, Run: func(context.Context) error { return nil }})
		for _, c := range n.Components {
			r, ok := LookupWindows(c.Keyword)
			if !ok {
				t.Fatalf("no Windows recipe for %s", c.Keyword)
			}
			r.Steps(g, x, n, c)
		}
	}
	return g, x
}

// A Windows primary takes the password and SQL file asked for, and psql in
// dblaunch exec logs in with it.
func TestWindowsPGPrimary(t *testing.T) {
	g, x := winGraph(t, "os:win2022 pg:17,password=abc,sql=https://example.com/a.sql")
	var script string
	x.exec = func(_ context.Context, _, s string) (string, error) { script = s; return "", nil }
	if err := stepOf(g, "node0/postgresql/configure").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`ALTER USER postgres PASSWORD ''abc''`, "SetEnvironmentVariable('PGPASSWORD', 'abc', 'Machine')",
		"https://example.com/a.sql", `C:\Program Files\PostgreSQL\17`} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "pg_basebackup") {
		t.Errorf("a primary runs pg_basebackup")
	}
}

// A Windows replica waits for its source to be configured.
func TestWindowsPGReplicaOrder(t *testing.T) {
	g, _ := winGraph(t, "os:win2022 pg:17 node1 os:win2022 pg:17,master=node0")
	st := stepOf(g, "node1/postgresql/configure")
	if st == nil || !strings.Contains(strings.Join(st.Deps, " "), "node0/postgresql/configure") {
		t.Fatalf("replica step deps: %v", st)
	}
}
