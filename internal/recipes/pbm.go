package recipes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Percona Backup for MongoDB. On a replica set member, pbm-agent runs
// against the local mongod as dba, and the storage is a MinIO bucket
// (s3=nodeN[/bucket]) or a local directory. As in anydbver, a node
// without replica-set only gets the package.
func init() {
	register("percona-backup-mongodb", Recipe{Image: pbmImage, Steps: pbmSteps, Checks: pbmChecks})
}

const pbmBackupDir = "/var/lib/pbm-backups"

func pbmImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	return images.Install{Repo: r.Repo, Packages: r.Packages,
		Post: []string{"systemctl disable pbm-agent 2>/dev/null || true"}}, nil
}

// pbmRS returns the mongo component of a node, its replica set and the
// set's first member. rs is "" when the node is in no replica set or
// runs no mongod.
func pbmRS(x *Ctx, n *plan.Node) (mongo *plan.Component, rs, root string) {
	mongo = mongoComponent(n)
	if !mongodRuns(n, mongo) || mongo.Get("replica-set") == "" {
		return mongo, "", ""
	}
	root = mongoRoot(x, n.Name)
	if root == "" {
		return mongo, "", "" // a master= loop: the join step reports it
	}
	return mongo, mongo.Get("replica-set"), root
}

// NodeArgs returns extra docker run arguments a node's components need.
// PBM's filesystem storage must be the same directory on every agent, so
// nodes with pbm and no s3= share a volume of the namespace there.
func NodeArgs(x *Ctx, n *plan.Node) []string {
	if c := componentOf(n, func(kw string) bool { return kw == "percona-backup-mongodb" }); c != nil && c.Get("s3") == "" {
		return []string{"-v", x.Scope.Network() + "-pbm:" + pbmBackupDir}
	}
	return nil
}

// pbmCluster returns what PBM sees as one cluster: the config server
// replica set of a sharded cluster, else the node's own replica set. key
// names it, uri is how the pbm CLI connects to it, and cfgRoot is the
// first member of its config server replica set when sharded.
func pbmCluster(x *Ctx, n *plan.Node) (key, uri, cfgRoot string, sharded bool) {
	mongo, rs, root := pbmRS(x, n)
	if rs == "" {
		return "", "", "", false
	}
	user, pass := mongo.Get("user"), mongo.Get("password")
	if r := mongo.Get("role"); r == "shard" || r == "cfg" {
		for _, m := range x.Plan.Nodes {
			if mc, mrs, mroot := pbmRS(x, m); mrs != "" && mc.Get("role") == "cfg" && mroot == m.Name {
				return "cfg:" + m.Name, mongoRSURI(user, pass, m.Name, mrs), m.Name, true
			}
		}
	}
	return "rs:" + root, mongoRSURI(user, pass, root, rs), "", false
}

// pbmControl returns the node pbm config and backups run from: the
// first node of the plan with pbm in the same cluster. It need not be the
// first member of a set, which may have no pbm.
func pbmControl(x *Ctx, kw, key string) string {
	if key == "" {
		return ""
	}
	for _, m := range x.Plan.Nodes {
		if !hasKeyword(m, kw) {
			continue
		}
		if k, _, _, _ := pbmCluster(x, m); k == key {
			return m.Name
		}
	}
	return ""
}

// pbmRoleJS creates the role PBM needs, as anydbver does, and grants it to
// user. Several nodes run it at once: a duplicate is fine.
func pbmRoleJS(user string) string {
	return `for (let i = 0; i < 300 && !db.hello().isWritablePrimary; i++) sleep(100);
const a = db.getSiblingDB("admin");
try { a.createRole({role: "pbmAnyAction", privileges: [{resource: {anyResource: true}, actions: ["anyAction"]}], roles: []}); }
catch (e) { if (e.code !== 51002 && e.code !== 11000 && !/already exists|duplicate key/.test(e.message)) throw e; }
a.grantRolesToUser(` + fmt.Sprintf("%q", user) + `, ["pbmAnyAction"]);`
}

func pbmStorage(x *Ctx, c *plan.Component) (string, *minioTarget, error) {
	s3 := c.Get("s3")
	if s3 == "" {
		return fmt.Sprintf("storage:\n  type: filesystem\n  filesystem:\n    path: %s\n", pbmBackupDir), nil, nil
	}
	t, err := parseS3(x, s3)
	if err != nil {
		return "", nil, err
	}
	scheme := "https"
	if !t.TLS {
		scheme = "http"
	}
	return fmt.Sprintf(`storage:
  type: s3
  s3:
    endpointUrl: "%s://%s:9000"
    region: us-east-1
    bucket: %q
    prefix: pbm
    forcePathStyle: true
    insecureSkipTLSVerify: true
    credentials:
      access-key-id: %q
      secret-access-key: %q
`, scheme, t.Host, t.Bucket, t.Access, t.Secret), &t, nil
}

func pbmSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	mongo, rs, _ := pbmRS(x, n)
	if rs == "" {
		return
	}
	user, pass := mongo.Get("user"), mongo.Get("password")
	agentURI := fmt.Sprintf("mongodb://%s:%s@127.0.0.1:27017/?authSource=admin", urlEscape(user), urlEscape(pass))
	key, cliURI, cfgRoot, sharded := pbmCluster(x, n)
	control := pbmControl(x, c.Keyword, key)
	storage, target, err := pbmStorage(x, c)
	configure := StepID(n.Name, c.Keyword, "configure")
	if err != nil {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return err }})
		return
	}
	deps := []string{mongoMemberStep(x, n.Name)}
	if target != nil {
		deps = append(deps, StepID(target.Node, "minio", "configure"))
	}
	if n.Name == control && sharded && cfgRoot != n.Name {
		// pbm config writes to the config server replica set.
		if s := mongoMemberStep(x, cfgRoot); s != "" {
			deps = append(deps, s)
		}
	}
	// Each node grants the role on its own replica set, through whichever
	// member is primary: the first member may have no pbm, and after a
	// failover (playbook) it is not the primary.
	ownURI := mongoRSURI(user, pass, n.Name, rs)
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			if target != nil && target.Bucket != "" {
				if _, err := x.Exec(ctx, target.Node, "mc --insecure mb --ignore-existing local/"+target.Bucket+" >/dev/null"); err != nil {
					return err
				}
			}
			if _, err := x.Exec(ctx, n.Name, mongosh(ownURI, pbmRoleJS(user))); err != nil {
				return err
			}
			if n.Name == control && sharded && mongo.Get("role") != "cfg" {
				// The pbm CLI logs in to the config server replica set.
				if _, err := x.Exec(ctx, n.Name, mongosh(cliURI, pbmRoleJS(user))); err != nil {
					return err
				}
			}
			script := fmt.Sprintf(`env=/etc/sysconfig/pbm-agent; [ -d /etc/sysconfig ] || env=/etc/default/pbm-agent
printf 'PBM_MONGODB_URI="%%s"\n' %[1]s > "$env"; chmod 640 "$env"
mkdir -p %[3]s; chown mongod: %[3]s 2>/dev/null || chown mongodb: %[3]s 2>/dev/null || true
cat > /etc/pbm-storage.conf <<'DBLAUNCH_PBM'
%[4]sDBLAUNCH_PBM
cp /etc/pbm-storage.conf /root/pbm_config.yaml
grep -qs PBM_MONGODB_URI /root/.bashrc || printf 'export PBM_MONGODB_URI="%%s"\n' %[2]s >> /root/.bashrc
mkdir -p /etc/systemd/system/pbm-agent.service.d
printf '[Unit]\nAfter=mongod.service\n[Service]\nRestart=on-failure\nRestartSec=2\n' > /etc/systemd/system/pbm-agent.service.d/dblaunch.conf
systemctl daemon-reload
systemctl enable --now pbm-agent >/dev/null 2>&1 || { journalctl -u pbm-agent --no-pager | tail -15; exit 1; }
`, shellQuote(agentURI), shellQuote(cliURI), pbmBackupDir, storage)
			if n.Name == control {
				script += fmt.Sprintf("PBM_MONGODB_URI=%s pbm config --file /etc/pbm-storage.conf >/tmp/dblaunch-pbm-config.log 2>&1 || { cat /tmp/dblaunch-pbm-config.log; exit 1; }\n", shellQuote(cliURI))
			}
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if n.Name != control {
		return
	}
	// Every agent of the replica set, or of the whole sharded cluster,
	// reports to the control node. Shards show up in pbm status once
	// mongos has added them.
	var waits []string
	size := 0
	for _, m := range x.Plan.Nodes {
		if hasKeyword(m, c.Keyword) {
			if k, _, _, _ := pbmCluster(x, m); k == key {
				waits = append(waits, StepID(m.Name, c.Keyword, "configure"))
				size++
			}
		}
		if sharded && hasKeyword(m, "mongos-cfg") {
			waits = append(waits, StepID(m.Name, "mongos", "start"))
		}
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: waits, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error { return pbmWaitAgents(ctx, x, n.Name, cliURI, size, "") },
	})
}

type pbmStatus struct {
	Cluster []struct {
		RS    string `json:"rs"`
		Nodes []struct {
			Host  string   `json:"host"`
			Agent string   `json:"agent"`
			OK    bool     `json:"ok"`
			Errs  []string `json:"errors"`
		} `json:"nodes"`
	} `json:"cluster"`
}

// pbmWaitAgents waits until pbm status lists size agents, all ok. With
// host set, it waits only for the agent of that node.
func pbmWaitAgents(ctx context.Context, x *Ctx, node, uri string, size int, host string) error {
	return waitFor(ctx, 2*time.Minute, time.Second, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, node, "PBM_MONGODB_URI="+shellQuote(uri)+" pbm status -s cluster -o json 2>&1")
		if err != nil {
			return false, strings.TrimSpace(out), nil
		}
		st, err := parsePBMStatus(out)
		if err != nil {
			return false, err.Error(), nil
		}
		ok, bad := pbmAgentsOK(st, host)
		if host != "" {
			if ok > 0 && len(bad) == 0 {
				return true, "", nil
			}
			return false, fmt.Sprintf("the agent of %s is not ok %v", host, bad), nil
		}
		if ok >= size && len(bad) == 0 {
			return true, "", nil
		}
		return false, fmt.Sprintf("%d of %d agents ok %v", ok, size, bad), nil
	})
}

// parsePBMStatus reads pbm status -o json. PBM prints a warning line
// before the JSON when it does not support the server's version (2.17 on
// PSMDB 6.0).
func parsePBMStatus(out string) (pbmStatus, error) {
	var st pbmStatus
	if i := strings.Index(out, "{"); i > 0 {
		out = out[i:]
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return st, fmt.Errorf("pbm status: %s", strings.TrimSpace(out))
	}
	return st, nil
}

// pbmAgentsOK counts the members whose agent is ok and lists the others:
// a member without an agent is not ok. With host set, only the members
// on that node count.
func pbmAgentsOK(st pbmStatus, host string) (int, []string) {
	ok := 0
	var bad []string
	for _, rs := range st.Cluster {
		for _, nd := range rs.Nodes {
			if host != "" && nd.Host != host+":27017" {
				continue
			}
			if nd.OK {
				ok++
			} else {
				bad = append(bad, nd.Host+" "+strings.Join(nd.Errs, "; "))
			}
		}
	}
	return ok, bad
}

func pbmChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	installed := Check{Name: "pbm is installed", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "pbm version >/dev/null")
		return err
	}}
	key, uri, _, _ := pbmCluster(x, n)
	control := pbmControl(x, c.Keyword, key)
	if control == "" {
		return []Check{installed}
	}
	if n.Name != control {
		return []Check{{Name: "the pbm agent of " + n.Name + " is connected", Run: func(ctx context.Context) error {
			return pbmWaitAgents(ctx, x, n.Name, uri, 1, n.Name)
		}}}
	}
	size := 0
	for _, m := range x.Plan.Nodes {
		if hasKeyword(m, c.Keyword) {
			if k, _, _, _ := pbmCluster(x, m); k == key {
				size++
			}
		}
	}
	where := "the filesystem storage"
	if s3 := c.Get("s3"); s3 != "" {
		where = "MinIO on " + s3
	}
	return []Check{
		{Name: fmt.Sprintf("%d pbm agents are connected and ok", size), Run: func(ctx context.Context) error {
			return pbmWaitAgents(ctx, x, n.Name, uri, size, "")
		}},
		{Name: "pbm storage is configured", Run: func(ctx context.Context) error {
			out, err := x.Exec(ctx, n.Name, "PBM_MONGODB_URI="+shellQuote(uri)+" pbm config 2>&1")
			if err != nil {
				return err
			}
			if !strings.Contains(out, "storage:") {
				return fmt.Errorf("pbm config shows no storage: %s", strings.TrimSpace(out))
			}
			return nil
		}},
		{Name: "a logical backup reaches " + where, Run: func(ctx context.Context) error {
			script := "export PBM_MONGODB_URI=" + shellQuote(uri) + `
pbm backup --wait >/tmp/dblaunch-pbm-backup.log 2>&1 || { tail -15 /tmp/dblaunch-pbm-backup.log; exit 1; }
grep -q 'Backup .* completed\|done' /tmp/dblaunch-pbm-backup.log || { cat /tmp/dblaunch-pbm-backup.log; exit 1; }
`
			_, err := x.Exec(ctx, n.Name, script)
			return err
		}},
	}
}
