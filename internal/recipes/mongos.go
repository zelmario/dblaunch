package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/plan"
)

// mongos for a sharded cluster, as in anydbver's syntax: the node also
// runs psmdb (or mongodb) for the binaries, mongos-cfg:cfg0/node6,node7
// names the config server replica set, and mongos-shard:rs0/node0,node1,
// rs1/node3 the shards to add. mongos listens on 27017, mongod stays
// stopped, and root's mongosh logs in to mongos as dba.
func init() {
	register("mongos-cfg", Recipe{Steps: mongosSteps, Checks: mongosChecks})
	register("mongos-shard", Recipe{})
}

// mongosSet is one replica set named in a mongos node list.
type mongosSet struct {
	Name  string
	Hosts []string
}

// mongosSets groups a node-list keyword's refs by replica set name: the
// name appears before the first node of each set ("rs0/node0,node1").
func mongosSets(c *plan.Component) []mongosSet {
	if c == nil {
		return nil
	}
	var sets []mongosSet
	for _, r := range c.Refs {
		if r.Extra != "" || len(sets) == 0 {
			sets = append(sets, mongosSet{Name: r.Extra})
		}
		sets[len(sets)-1].Hosts = append(sets[len(sets)-1].Hosts, r.Node)
	}
	return sets
}

func (s mongosSet) seed() string {
	hosts := make([]string, len(s.Hosts))
	for i, h := range s.Hosts {
		hosts[i] = h + ":27017"
	}
	return s.Name + "/" + strings.Join(hosts, ",")
}

// mongoMemberStep is the step after which a node's mongod is a working
// member of its replica set.
func mongoMemberStep(x *Ctx, name string) string {
	c := mongoComponent(x.Node(name))
	if c == nil {
		return ""
	}
	if c.Get("replica-set") != "" && c.Get("master") != "" {
		return StepID(name, c.Keyword, "join")
	}
	return StepID(name, c.Keyword, "initiate")
}

func mongosSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	step := StepID(n.Name, "mongos", "start")
	mongo := mongoComponent(n)
	cfg := mongosSets(c)
	shards := mongosSets(componentOf(n, func(kw string) bool { return kw == "mongos-shard" }))
	if mongo == nil || len(cfg) != 1 || cfg[0].Name == "" {
		g.Add(engine.Step{ID: step, Node: n.Name, Deps: []string{BootStep(n.Name)}, Run: func(context.Context) error {
			if mongo == nil {
				return fmt.Errorf("mongos needs psmdb or mongodb on %s", n.Name)
			}
			return fmt.Errorf("mongos-cfg needs one config replica set, for example mongos-cfg:cfg0/node6,node7,node8")
		}})
		return
	}
	user, pass := mongo.Get("user"), mongo.Get("password")
	deps := []string{StepID(n.Name, mongo.Keyword, "configure")}
	for _, set := range append(append([]mongosSet(nil), cfg...), shards...) {
		for _, h := range set.Hosts {
			if s := mongoMemberStep(x, h); s != "" {
				deps = append(deps, s)
			}
		}
	}
	g.Add(engine.Step{
		ID: step, Node: n.Name, Deps: deps, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			if _, err := x.Exec(ctx, n.Name, mongosStartScript(x, cfg[0])); err != nil {
				return err
			}
			var js strings.Builder
			for _, s := range shards {
				fmt.Fprintf(&js, `if (!db.adminCommand({listShards: 1}).shards.some(s => s._id === %[1]q)) {
  let last = "";
  for (let i = 0; i < 300; i++) {
    try { sh.addShard(%[2]q); last = ""; break; } catch (e) { last = e.message; sleep(200); }
  }
  if (last) throw new Error("addShard %[1]s: " + last);
}
`, s.Name, s.seed())
			}
			// Same role anydbver grants for PBM.
			js.WriteString(`const a = db.getSiblingDB("admin");
try { a.createRole({role: "pbmAnyAction", privileges: [{resource: {anyResource: true}, actions: ["anyAction"]}], roles: []}); }
catch (e) { if (e.code !== 51002 && !/already exists/.test(e.message)) throw e; }
a.grantRolesToUser(` + fmt.Sprintf("%q", user) + `, ["pbmAnyAction"]);`)
			_, err := x.Exec(ctx, n.Name, mongosh(mongoURI(user, pass), js.String()))
			return err
		},
	})
	if len(shards) > 0 {
		g.Add(engine.Step{
			ID: StepID(n.Name, "mongos", "verify"), Node: n.Name, Deps: []string{step}, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error { return mongosVerify(ctx, x, n.Name, user, pass, shards) },
		})
	}
}

func mongosStartScript(x *Ctx, cfg mongosSet) string {
	return fmt.Sprintf(`u=mongod; id mongod >/dev/null 2>&1 || u=mongodb
logdir=/var/log/mongo; [ -d $logdir ] || logdir=/var/log/mongodb
printf '%%s\n' %[1]s > /etc/mongos-keyfile
chown $u: /etc/mongos-keyfile; chmod 400 /etc/mongos-keyfile
cat > /etc/mongos.conf <<DBLAUNCH_CONF
# Written by dblaunch.
systemLog:
  destination: file
  logAppend: true
  path: $logdir/mongos.log
net:
  port: 27017
  bindIp: 0.0.0.0
security:
  keyFile: /etc/mongos-keyfile
sharding:
  configDB: %[2]s
DBLAUNCH_CONF
cat > /etc/systemd/system/mongos.service <<DBLAUNCH_UNIT
[Unit]
Description=MongoDB router (dblaunch)
After=network-online.target
[Service]
User=$u
Group=$u
ExecStart=$(command -v mongos) -f /etc/mongos.conf
Restart=on-failure
RestartSec=1
LimitNOFILE=64000
[Install]
WantedBy=multi-user.target
DBLAUNCH_UNIT
systemctl disable --now mongod >/dev/null 2>&1 || true
systemctl daemon-reload
systemctl enable --now mongos >/dev/null 2>&1 || { journalctl -u mongos --no-pager | tail -20; exit 1; }
for i in $(seq 1 1200); do (exec 3<>/dev/tcp/127.0.0.1/27017) 2>/dev/null && exit 0; sleep 0.1; done
echo "mongos is not listening on 27017"; tail -20 $logdir/mongos.log; exit 1
`, shellQuote(mongoKeyfile(x.Scope.Namespace, cfg.Name)), cfg.seed())
}

// mongosVerify proves the router lists every shard and that a hashed
// sharded collection takes writes through it. Each router writes to its
// own database, so several mongos nodes can verify at the same time.
func mongosVerify(ctx context.Context, x *Ctx, node, user, pass string, shards []mongosSet) error {
	var ids []string
	for _, s := range shards {
		ids = append(ids, fmt.Sprintf("%q", s.Name))
	}
	js := fmt.Sprintf(`const want = [%s];
const have = db.adminCommand({listShards: 1}).shards.map(s => s._id);
const missing = want.filter(w => !have.includes(w));
if (missing.length) throw new Error("shards missing: " + missing.join(","));
const name = %q;
const d = db.getSiblingDB(name);
d.dropDatabase();
sh.enableSharding(name);
sh.shardCollection(name + ".c", {_id: "hashed"});
const docs = []; for (let i = 0; i < 1000; i++) docs.push({_id: i});
d.c.insertMany(docs);
const n = d.c.countDocuments({});
d.dropDatabase();
if (n !== 1000) throw new Error("read " + n + " of 1000 documents through mongos");
`, strings.Join(ids, ","), "dblaunch_verify_"+node)
	_, err := x.Exec(ctx, node, mongosh(mongoURI(user, pass), js))
	return err
}

func mongosChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	mongo := mongoComponent(n)
	if mongo == nil {
		return nil
	}
	user, pass := mongo.Get("user"), mongo.Get("password")
	shards := mongosSets(componentOf(n, func(kw string) bool { return kw == "mongos-shard" }))
	checks := []Check{{Name: "root runs mongosh on mongos as " + user + " without a password", Run: func(ctx context.Context) error {
		out, err := x.Exec(ctx, n.Name, `echo 'print("ok:" + (db.hello().msg === "isdbgrid") + ":" + db.runCommand({connectionStatus: 1}).authInfo.authenticatedUsers.length)' | $(command -v mongosh || command -v mongo) --quiet`)
		if err != nil {
			return err
		}
		if !strings.Contains(out, "ok:true:1") {
			return fmt.Errorf("not logged in to mongos: %s", strings.TrimSpace(out))
		}
		return nil
	}}}
	if len(shards) > 0 {
		checks = append(checks, Check{Name: fmt.Sprintf("%d shards listed and a sharded write works", len(shards)),
			Run: func(ctx context.Context) error { return mongosVerify(ctx, x, n.Name, user, pass, shards) }})
	}
	return checks
}
