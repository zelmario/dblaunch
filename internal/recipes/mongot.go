package recipes

import (
	"context"
	"fmt"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// percona-search-mongodb (mongot), as in anydbver: mongot runs next to
// each mongod of a replica set, syncs from the local mongod as user
// mongot (searchCoordinator), and serves search over gRPC on
// localhost:27028. It needs PSMDB 8.3+ or MongoDB 8.2+ with replica-set.
// Unlike anydbver, every wait is bounded and verify runs a real $search.
func init() {
	register("percona-search-mongodb", Recipe{Image: mongotImage, Steps: mongotSteps, Checks: mongotChecks})
}

const (
	mongotGRPC   = "localhost:27028"
	mongotHealth = "8080"
)

// mongotParams are the mongod startup parameters that point it at mongot.
var mongotParams = []string{
	"searchIndexManagementHostAndPort=" + mongotGRPC,
	"mongotHost=" + mongotGRPC,
	"skipAuthenticationToSearchIndexManagementServer=false",
	"useGrpcForSearch=true",
	"searchTLSMode=disabled",
}

func mongotCheckMongo(n *plan.Node) (*plan.Component, error) {
	m := mongoComponent(n)
	if m == nil {
		return nil, fmt.Errorf("mongot needs psmdb or mongodb on the same node")
	}
	if m.Get("replica-set") == "" {
		return nil, fmt.Errorf("mongot needs a replica set: add replica-set=rs0 to %s", m.Keyword)
	}
	v := m.Spec
	if m.Release != nil {
		v = m.Release.Version
	}
	min := "8.3"
	if m.Keyword == "mongodb" {
		min = "8.2"
	}
	if v != "" && v != "latest" && !atLeast(v, min) {
		return nil, fmt.Errorf("mongot needs %s %s or newer, not %s", m.Keyword, min, v)
	}
	return m, nil
}

func mongotImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	if _, err := mongotCheckMongo(n); err != nil {
		return images.Install{}, err
	}
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved for %s", c.Keyword, o.Name)
	}
	params := ""
	for _, p := range mongotParams {
		params += " --setParameter " + p
	}
	// mongod reads the parameters from its unit's OPTIONS at first start,
	// so the replica set never restarts for them.
	post := []string{
		"systemctl disable mongot 2>/dev/null || true",
		fmt.Sprintf(`f=/etc/sysconfig/mongod; [ -d /etc/sysconfig ] || f=/etc/default/mongod; touch $f; grep -q '^OPTIONS=' $f || echo 'OPTIONS="-f /etc/mongod.conf"' >> $f; sed -i 's|^OPTIONS="\(.*\)"|OPTIONS="\1%s"|' $f`, params),
	}
	return images.Install{Repo: r.Repo, Packages: r.Packages, Post: post}, nil
}

// mongotConfig is /etc/mongot/mongot.yml. The disk thresholds are raised
// from mongot's defaults (initial sync pauses at 85% disk use, mongot
// crashes at 95%): test hosts often run fuller than that, and a paused
// initial sync leaves every search index PENDING with no error to see.
func mongotConfig() string {
	return `syncSource:
  replicaSet:
    hostAndPort: "localhost:27017"
    scramAuth:
      username: mongot
      passwordFile: "/etc/mongot/secrets/passwordFile"
      authSource: admin
      tls:
        enabled: false
storage:
  dataPath: "/var/lib/mongot"
server:
  grpc:
    address: "` + mongotGRPC + `"
    tls:
      mode: "disabled"
metrics:
  enabled: true
  address: "0.0.0.0:9946"
healthCheck:
  address: "0.0.0.0:` + mongotHealth + `"
logging:
  verbosity: INFO
advancedConfigs:
  diskMonitor:
    resumeInitialSyncThreshold: 0.96
    pauseInitialSyncThreshold: 0.97
    resumeReplicationThreshold: 0.97
    pauseReplicationThreshold: 0.98
    crashThreshold: 0.99
`
}

func mongotSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	m, err := mongotCheckMongo(n)
	if err != nil {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return err }})
		return
	}
	primary := m.Get("master") == ""
	pass := m.Get("password")
	root := n.Name
	deps := []string{StepID(n.Name, m.Keyword, "initiate")}
	if !primary {
		root = mongoRoot(x, n.Name)
		deps = []string{StepID(n.Name, m.Keyword, "join")}
	}
	// The mongot user is created once, on the replica set's first node;
	// every mongot then starts at the same time.
	deps = append(deps, StepID(root, c.Keyword, "user"))
	if primary {
		g.Add(engine.Step{
			ID: StepID(n.Name, c.Keyword, "user"), Node: n.Name, Deps: []string{StepID(n.Name, m.Keyword, "initiate")}, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error {
				js := fmt.Sprintf(`for (let i = 0; i < 600 && !db.hello().isWritablePrimary; i++) sleep(100);
if (!db.getSiblingDB("admin").getUser("mongot"))
  db.getSiblingDB("admin").createUser({user: "mongot", pwd: %q, roles: [{role: "searchCoordinator", db: "admin"}]});`, pass)
				_, err := x.Exec(ctx, n.Name, mongosh(mongoURI(m.Get("user"), pass), js))
				return err
			},
		})
	}
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 4 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`u=mongod; id mongod >/dev/null 2>&1 || u=mongodb
mkdir -p /etc/mongot/secrets /var/lib/mongot/tmp
printf '%%s' %[1]s > /etc/mongot/secrets/passwordFile
chown $u: /etc/mongot/secrets/passwordFile; chmod 400 /etc/mongot/secrets/passwordFile
chown -R $u: /var/lib/mongot
cat > /etc/mongot/mongot.yml <<'DBLAUNCH_MONGOT'
%[2]sDBLAUNCH_MONGOT
chown root:$u /etc/mongot/mongot.yml; chmod 640 /etc/mongot/mongot.yml
systemctl enable mongot >/dev/null 2>&1; systemctl restart mongot
for i in $(seq 1 600); do
  curl -m 15 -sf http://127.0.0.1:%[3]s/health 2>/dev/null | grep -q SERVING && exit 0
  sleep 0.2
done
echo "mongot is not SERVING after 2 minutes"; journalctl -u mongot --no-pager | tail -20; exit 1
`, shellQuote(pass), mongotConfig(), mongotHealth)
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

func mongotChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	m, err := mongotCheckMongo(n)
	checks := []Check{{Name: "mongot reports SERVING", Run: func(ctx context.Context) error {
		if err != nil {
			return err
		}
		_, err := x.Exec(ctx, n.Name, "curl -m 15 -sf http://127.0.0.1:"+mongotHealth+"/health | grep -q SERVING")
		return err
	}}}
	if err != nil || m.Get("master") != "" {
		return checks
	}
	// A search index answers a $search query on the first node.
	// The new index became queryable after more than 2 minutes once on the
	// box (3 mongot nodes): the query waits 270 s, the check 5 minutes.
	return append(checks, Check{Name: "a $search query finds a document through mongot", Timeout: 5 * time.Minute, Run: func(ctx context.Context) error {
		js := `const d = db.getSiblingDB("dblaunch_search");
d.movies.drop();
d.movies.insertMany([{title: "The quick brown fox"}, {title: "A lazy dog sleeps"}, {title: "Foxes in the snow"}]);
d.movies.createSearchIndex("default", {mappings: {dynamic: true}});
let n = 0, state = "not listed";
const end = Date.now() + 270000;
while (Date.now() < end) {
  const idx = d.movies.getSearchIndexes().find(x => x.name === "default");
  if (idx) state = idx.status + (idx.queryable ? ", queryable" : ", not queryable");
  if (idx && idx.queryable) {
    n = d.movies.aggregate([{$search: {index: "default", text: {query: "fox", path: "title"}}}]).toArray().length;
    if (n > 0) break;
  }
  sleep(500);
}
if (n === 0) { print("no $search result after 270 s; the index is " + state); quit(1); }
d.dropDatabase();`
		_, err := x.Exec(ctx, n.Name, mongosh(mongoURI(m.Get("user"), m.Get("password")), js))
		return err
	}})
}
