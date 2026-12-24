package deploy

import (
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/catalog"
	"github.com/zelmario/dblaunch/internal/corpus"
	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/plan"
)

// playbook on a sharded cluster whose members run from images: mongos on
// the OS node waits for the members' join steps, which only exist as
// stubs. 0.3.x failed with "depends on unknown step node1/.../join".
func TestReconfigureStubsJoin(t *testing.T) {
	t.Setenv("DBLAUNCH_HOME", t.TempDir())
	args := "node0 psmdb:8.0,docker-image,replica-set=rs0,role=shard node1 psmdb:8.0,docker-image,replica-set=rs0,role=shard,master=node0 " +
		"node2 psmdb:8.0,docker-image,replica-set=cfg0,role=cfg node3 psmdb:8.0 mongos-cfg:cfg0/node2 mongos-shard:rs0/node0,node1"
	p, errs := plan.Build(strings.Fields(args), plan.Options{Namespace: "t"})
	if errs != nil {
		t.Fatal(errs)
	}
	g, err := Build(p, Options{Scope: docker.NewScope("u", "t"), Reconfigure: true})
	if err != nil {
		t.Fatal(err)
	}
	if !g.Has("node1/percona-server-mongodb/join") {
		t.Error("no stub for node1's join")
	}
	// deploy --keep adds a mongos node to OS members that are deployed.
	p, errs = plan.Build(strings.Fields("node0 psmdb:8.0,replica-set=rs0,role=shard node1 psmdb:8.0,replica-set=rs0,role=shard,master=node0 "+
		"node2 psmdb:8.0,replica-set=cfg0,role=cfg node3 psmdb:8.0 mongos-cfg:cfg0/node2 mongos-shard:rs0/node0,node1"), plan.Options{Namespace: "t"})
	if errs != nil {
		t.Fatal(errs)
	}
	for _, n := range p.Nodes {
		n.Components[0].Release = &catalog.Release{Version: "8.0.4-1", OS: n.OS, Packages: []string{"percona-server-mongodb"}}
	}
	g, err = Build(p, Options{Scope: docker.NewScope("u", "t"), Keep: true, Existing: []string{"node0", "node1", "node2"}})
	if err != nil {
		t.Fatal(err)
	}
	if !g.Has("node3/mongos/start") || !g.Has("node1/percona-server-mongodb/join") {
		t.Error("mongos or the join stub is missing")
	}
}

// Every deploy help example builds a step graph (as playbook does, which
// needs no image): a missing dependency used to show up only on deploy.
func TestCorpusGraphsBuild(t *testing.T) {
	t.Setenv("DBLAUNCH_HOME", t.TempDir())
	for _, e := range corpus.Examples() {
		p, errs := plan.Build(e.Args, plan.Options{Namespace: "t"})
		if errs != nil {
			continue // needs the catalogue; plan's tests cover validation
		}
		if _, err := Build(p, Options{Scope: docker.NewScope("u", "t"), Reconfigure: true}); err != nil {
			t.Errorf("%s: %v", e.Name, err)
		}
	}
}
