package recipes

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/k8s"
	"github.com/zelmario/dblaunch/internal/plan"
)

// MongoDB: Percona Server for MongoDB and MongoDB Community share one
// recipe. What a user of anydbver relies on is kept: the "dba" user with
// the root role (password "secret"), authorization on, port 27017 on every
// interface, a keyfile per replica set, a 1 GB WiredTiger cache, and
// mongosh logging in as dba for root without a password.
func init() {
	r := Recipe{Image: mongoImage, Steps: mongoSteps, Checks: mongoChecks}
	register("percona-server-mongodb", r)
	register("mongodb", r)
}

func isMongo(kw string) bool { return kw == "percona-server-mongodb" || kw == "mongodb" }

func mongoImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	post := []string{
		"cp -n /etc/mongod.conf /etc/mongod.conf.package",
		// mongod starts once its node configuration is written.
		"systemctl disable mongod.service 2>/dev/null || true",
	}
	return images.Install{Repo: r.Repo, Repos: perconaDeps(r.Repo), Packages: withKerberosClient(c, o, r.Packages), Post: post}, nil
}

// keyfiles caches the keyfile of each namespace. Every replica set of a
// namespace shares it, so shards, config servers and mongos of a sharded
// cluster authenticate to each other. The key is kept in the data
// directory: a member added later with deploy --keep, or a playbook run,
// must use the key the running members already have.
var (
	keyfileMu sync.Mutex
	keyfiles  = map[string]string{}
)

// mongoKeyfilePath is where the key of a namespace is kept.
func mongoKeyfilePath(ns string) string {
	return filepath.Join(k8s.DataDir(), "secrets", "mongodb-"+ns+".keyfile")
}

func mongoKeyfile(ns, rs string) string {
	keyfileMu.Lock()
	defer keyfileMu.Unlock()
	path := mongoKeyfilePath(ns)
	if v, ok := keyfiles[path]; ok {
		return v
	}
	key := ""
	if b, err := os.ReadFile(path); err == nil {
		key = strings.TrimSpace(string(b))
	}
	// mongod accepts 6 to 1024 base64 characters.
	if len(key) < 6 || len(key) > 1024 {
		b := make([]byte, 96)
		_, _ = rand.Read(b)
		key = base64.StdEncoding.EncodeToString(b)
		// Without a data directory the key still works for this deploy.
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
			tmp := path + ".tmp"
			if os.WriteFile(tmp, []byte(key+"\n"), 0o600) == nil {
				_ = os.Rename(tmp, path)
			}
		}
	}
	keyfiles[path] = key
	return key
}

// mongoKeyfileScript writes a keyfile for mongod or mongos. A key that is
// already on the node is kept: the running members of its set use it,
// and mongod reads the file only at start.
func mongoKeyfileScript(path, key string) string {
	return fmt.Sprintf(`[ -s %[1]s ] || printf '%%s\n' %[2]s > %[1]s
ku=$(id -un mongod 2>/dev/null || id -un mongodb 2>/dev/null || echo root)
chown "$ku": %[1]s && chmod 400 %[1]s
`, path, shellQuote(key))
}

func mongoConfig(c *plan.Component, rs string) string {
	var b strings.Builder
	b.WriteString(`# Written by dblaunch.
storage:
  dbPath: DBLAUNCH_DBPATH
  wiredTiger:
    engineConfig:
      cacheSizeGB: 1
systemLog:
  destination: file
  logAppend: true
  path: DBLAUNCH_LOGPATH
net:
  port: 27017
  bindIp: 0.0.0.0
security:
  authorization: enabled
`)
	if rs != "" {
		fmt.Fprintf(&b, "  keyFile: /etc/%s-keyfile\nreplication:\n  replSetName: %s\n", rs, rs)
	}
	switch c.Get("role") {
	case "shard":
		b.WriteString("sharding:\n  clusterRole: shardsvr\n")
	case "cfg":
		b.WriteString("sharding:\n  clusterRole: configsvr\n")
	}
	return b.String()
}

func mongoSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	rs := c.Get("replica-set")
	user, pass := c.Get("user"), c.Get("password")
	configure := StepID(n.Name, c.Keyword, "configure")
	// On a mongos node, mongos takes port 27017 and mongod stays stopped.
	mongos := isMongosNode(n)
	start := c.Get("start-db") != "0" && !mongos
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			script, err := mongoConfigureScript(x, c, rs, user, pass, start)
			if err != nil {
				return err
			}
			_, err = x.Exec(ctx, n.Name, script)
			return err
		},
	})
	kdc := c.Get("kerberos-server")
	if kdc != "" {
		kerberosMongoSteps(g, x, n, c, kdc)
	}
	if !start {
		return
	}
	// With kerberos-server=, the keytab step restarts mongod, so it runs
	// before the node initiates or joins a replica set.
	ready := configure
	if kdc != "" {
		ready = StepID(n.Name, c.Keyword, "kerberos")
	}
	src := c.Get("master")
	if rs == "" || src == "" {
		// Standalone, or the first member of a replica set.
		g.Add(engine.Step{
			ID: StepID(n.Name, c.Keyword, "initiate"), Node: n.Name, Deps: []string{ready}, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := x.Exec(ctx, n.Name, mongoInitiateScript(n.Name, rs, c.Get("role") == "cfg", user, pass))
				return err
			},
		})
		return
	}
	join := StepID(n.Name, c.Keyword, "join")
	fail := func(err error) {
		g.Add(engine.Step{ID: join, Node: n.Name, Deps: []string{ready},
			Run: func(context.Context) error { return err }})
	}
	if mongoComponent(x.Node(src)) == nil {
		fail(fmt.Errorf("%s runs no MongoDB server to join", src))
		return
	}
	// master= may name any member, also one that joined itself: the
	// member is added through the first member of the set, which is
	// initiated first, and rs.add runs on whichever member is primary.
	root := mongoRoot(x, n.Name)
	rootNode := x.Node(root)
	rootComp := mongoComponent(rootNode)
	switch {
	case root == "":
		fail(fmt.Errorf("master= of %s loops and names no first member of replica set %s", n.Name, rs))
		return
	case !mongodRuns(rootNode, rootComp):
		fail(fmt.Errorf("%s, the first member of replica set %s, runs no mongod (start-db=0 or mongos)", root, rs))
		return
	case rootComp.Get("replica-set") != rs:
		fail(fmt.Errorf("%s is in replica set %q, %s in %q: master= must name a member of the same set", n.Name, rs, root, rootComp.Get("replica-set")))
		return
	}
	joinDeps := []string{ready, StepID(root, rootComp.Keyword, "initiate")}
	if mongoLDAPStep(rootNode, rootComp) {
		// The first member restarts mongod for LDAP while it is the only
		// member, so it stays primary and rs.add does not race it.
		joinDeps = append(joinDeps, StepID(root, "ldap-master", "mongodb"))
	}
	g.Add(engine.Step{
		ID: join, Node: n.Name, Timeout: 3 * time.Minute,
		Deps: joinDeps,
		Run: func(ctx context.Context) error {
			if _, err := x.Exec(ctx, root, mongoAddMemberScript(n.Name, rs, root, user, pass)); err != nil {
				return err
			}
			// Proof: the member logs in with the replicated dba user and
			// reports itself SECONDARY.
			_, err := x.Exec(ctx, n.Name, mongoWaitSecondaryScript(n.Name, user, pass))
			return err
		},
	})
}

// mongoRoot returns the first member of a node's replica set: the end of
// its master= chain. It returns "" when the chain loops.
func mongoRoot(x *Ctx, name string) string {
	seen := map[string]bool{}
	for {
		c := mongoComponent(x.Node(name))
		if c == nil || c.Get("replica-set") == "" || c.Get("master") == "" {
			return name
		}
		if seen[name] {
			return ""
		}
		seen[name] = true
		name = c.Get("master")
	}
}

// mongodRuns reports whether mongod runs on a node: not with start-db=0,
// and not on a mongos node, where mongos takes the port.
func mongodRuns(n *plan.Node, c *plan.Component) bool {
	return n != nil && c != nil && c.Get("start-db") != "0" && !isMongosNode(n)
}

// mongoLDAPStep reports whether ldap-master adds its MongoDB step to a
// node (ldap-master/mongodb).
func mongoLDAPStep(n *plan.Node, c *plan.Component) bool {
	return hasKeyword(n, "ldap-master") && mongodRuns(n, c)
}

// mongoRSURI connects to the primary of a replica set, seeded with host,
// as user. Without rs it connects to the local mongod.
func mongoRSURI(user, pass, host, rs string) string {
	if rs == "" {
		return mongoURI(user, pass)
	}
	return fmt.Sprintf("mongodb://%s:%s@%s:27017/admin?authSource=admin&replicaSet=%s", urlEscape(user), urlEscape(pass), host, rs)
}

func mongoComponent(n *plan.Node) *plan.Component {
	if n == nil {
		return nil
	}
	for _, c := range n.Components {
		if isMongo(c.Keyword) {
			return c
		}
	}
	return nil
}

// isMongosNode reports whether a node runs mongos.
func isMongosNode(n *plan.Node) bool {
	return hasKeyword(n, "mongos-cfg") || hasKeyword(n, "mongos-shard")
}

func mongoConfigureScript(x *Ctx, c *plan.Component, rs, user, pass string, start bool) (string, error) {
	conf := mongoConfig(c, rs)
	extra, err := readOptsFile(c)
	if err != nil {
		return "", err
	}
	if extra != "" {
		if conf, err = mergeMongoYAML(conf, extra); err != nil {
			return "", fmt.Errorf("%s: %w", c.Get("opts-file"), err)
		}
	}
	uri := fmt.Sprintf("mongodb://%s:%s@127.0.0.1:27017/admin", urlEscape(user), urlEscape(pass))
	var b strings.Builder
	b.WriteString(`orig=/etc/mongod.conf.package
dbpath=$(awk '$1=="dbPath:"{print $2}' $orig); dbpath=${dbpath:-/var/lib/mongo}
logpath=$(awk '$1=="path:"{print $2}' $orig); logpath=${logpath:-/var/log/mongodb/mongod.log}
cat > /etc/mongod.conf <<'DBLAUNCH_CONF'
`)
	b.WriteString(conf)
	b.WriteString("DBLAUNCH_CONF\n")
	b.WriteString(`sed -i -e "s#DBLAUNCH_DBPATH#$dbpath#" -e "s#DBLAUNCH_LOGPATH#$logpath#" /etc/mongod.conf
# Keep how the package's unit runs mongod (older units fork).
grep -q '^processManagement:' /etc/mongod.conf || awk '/^processManagement:/{f=1;print;next} f&&/^[^ ]/{f=0} f' $orig >> /etc/mongod.conf
`)
	if rs != "" {
		b.WriteString(mongoKeyfileScript("/etc/"+rs+"-keyfile", mongoKeyfile(x.Scope.Namespace, rs)))
	}
	// root runs mongosh (and the legacy shell) as dba without a password.
	fmt.Fprintf(&b, "printf 'db = connect(%%s);\\n' %s | tee /root/.mongoshrc.js > /root/.mongorc.js\n",
		shellQuote(`"`+uri+`"`))
	if start {
		// Older units create the pid file in a pre-start step that runs as
		// root (PermissionsStartOnly). el7's systemd replacement runs it as
		// the service user, and mongod then cannot write /var/run/mongod.pid.
		b.WriteString(`pid=$(awk '$1=="pidFilePath:"{print $2}' /etc/mongod.conf)
if [ -n "$pid" ]; then
  u=$(id -un mongod 2>/dev/null || id -un mongodb 2>/dev/null || echo root)
  d=$(dirname "$pid"); mkdir -p "$d"
  case "$d" in /run|/var/run) ;; *) chown "$u": "$d" ;; esac
  touch "$pid"; chown "$u": "$pid"
fi
`)
		b.WriteString(`systemctl enable --now mongod >/dev/null 2>&1 || { systemctl status mongod --no-pager -l | tail -20; exit 1; }
for i in $(seq 1 1200); do (exec 3<>/dev/tcp/127.0.0.1/27017) 2>/dev/null && exit 0; sleep 0.05; done
echo "mongod is not listening on 27017"; tail -20 "$logpath"; exit 1
`)
	}
	return b.String(), nil
}

// mongoInitiateScript initiates the replica set (when there is one) and
// creates the dba user through the localhost exception. On a rerun
// (playbook) the set refuses unauthenticated commands: it exists, and
// another member may be primary after a failover, so the script only
// waits for the set to have a primary.
func mongoInitiateScript(node, rs string, configsvr bool, user, pass string) string {
	var js strings.Builder
	if rs != "" {
		cfg := ""
		if configsvr {
			cfg = ", configsvr: true"
		}
		// mongosh throws when rs.initiate fails; the legacy shell returns
		// ok: 0.
		fmt.Fprintf(&js, `const known = /already initialized|requires authentication|not authorized/;
let fresh = false;
try {
  const r = rs.initiate({_id: %q%s, members: [{_id: 0, host: %q}]});
  if (r && r.ok === 0) { if (!known.test(r.errmsg)) throw new Error(r.errmsg); } else fresh = true;
} catch (e) { if (!known.test(e.message)) throw e; }
const ready = () => { const h = db.hello(); return fresh ? h.isWritablePrimary : !!h.primary; };
for (let i = 0; i < 600 && !ready(); i++) sleep(100);
if (!ready()) throw new Error("no primary after 60s");
`, rs, cfg, node+":27017")
	}
	// Only a primary takes the user; on a rerun it exists already.
	fmt.Fprintf(&js, `const admin = db.getSiblingDB("admin");
if (db.hello().isWritablePrimary) {
  try { admin.createUser({user: %[1]q, pwd: %[2]q, roles: ["root"]}); }
  catch (e) { if (e.code !== 51003 && !/already exists|requires authentication|not authorized/.test(e.message)) throw e; }
}
`, user, pass)
	return mongosh("mongodb://127.0.0.1:27017/admin?directConnection=true", js.String())
}

// mongoAddScript adds a member through the local mongod, which must be
// the primary (image nodes).
func mongoAddScript(member, user, pass string) string {
	return mongoAddMemberScript(member, "", "", user, pass)
}

// mongoAddMemberScript adds a member to replica set rs through its
// primary, found from seed, retrying while another reconfiguration is
// in progress. Members join in parallel, and two rs.add calls can read
// the same configuration: on PSMDB 4.4 the second one then replaced the
// first, and that member was never added. The member must stay in the
// configuration for 5 s in a row, and is added again when it disappears.
// Without rs it runs against the local mongod.
func mongoAddMemberScript(member, rs, seed, user, pass string) string {
	return mongosh(mongoRSURI(user, pass, seed, rs), fmt.Sprintf(`const host = %q;
// The legacy shell's rs.add picked an _id another member had just taken
// (PSMDB 5.0), and failed on every retry, even with an explicit _id: the
// script runs the reconfiguration itself. Commands go to the primary,
// which may have changed since the set was initiated.
const admin = db.getSiblingDB("admin");
let last = "", seen = 0;
const end = Date.now() + 150000;
while (Date.now() < end && seen < 25) {
  let conf = null;
  try {
    const c = admin.runCommand({replSetGetConfig: 1});
    if (!c.ok) throw new Error(c.errmsg);
    conf = c.config;
  } catch (e) { last = e.message; sleep(200); continue; }
  if (conf.members.some(m => m.host === host)) { seen++; last = ""; sleep(200); continue; }
  seen = 0;
  const id = Math.max(...conf.members.map(m => m._id)) + 1;
  conf.version++;
  conf.members.push({_id: id, host: host});
  // mongosh throws when a command fails; the legacy shell returns ok: 0.
  let r;
  try { r = admin.runCommand({replSetReconfig: conf}); } catch (e) { r = {ok: 0, errmsg: e.message}; }
  if (r.ok) { last = ""; } else { last = r.errmsg; sleep(200 + Math.floor(Math.random() * 300)); }
}
if (seen < 25) throw new Error("rs.add " + host + ": " + (last || "the member does not stay in the configuration"));`, member+":27017"))
}

// mongoWaitSecondaryScript runs on a new member. It logs in as dba, which
// works only once the user has replicated, and waits for SECONDARY.
func mongoWaitSecondaryScript(member, user, pass string) string {
	return mongosh("", fmt.Sprintf(`const host = %q;
let state = "";
for (let i = 0; i < 600; i++) {
  try {
    const conn = connect(%q);
    const me = conn.adminCommand({replSetGetStatus: 1}).members.find(m => m.self);
    state = me ? me.stateStr : "";
    if (state === "SECONDARY" || state === "PRIMARY") break;
  } catch (e) { state = e.message; }
  sleep(100);
}
if (state !== "SECONDARY" && state !== "PRIMARY") throw new Error(host + " is " + state);`, member+":27017", mongoURI(user, pass)))
}

// mongosh returns a bash script that runs js with mongosh against uri
// (empty for --nodb). Scripts run from a file, so a thrown error makes
// mongosh exit non-zero.
func mongosh(uri, js string) string {
	target := "--nodb"
	if uri != "" {
		target = shellQuote(uri)
	}
	// Servers older than 5.0 on el7 ship only the legacy mongo shell,
	// which runs the same scripts but rejects directConnection.
	return "f=$(mktemp --suffix .js)\ncat > \"$f\" <<'DBLAUNCH_JS'\n" + js + "\nDBLAUNCH_JS\n" +
		"t=" + target + "\n" +
		"if command -v mongosh >/dev/null; then sh=mongosh; else sh=mongo; t=$(printf '%s' \"$t\" | sed -e 's/?directConnection=true$//' -e 's/[?&]directConnection=true//'); fi\n" +
		"rc=0; $sh --quiet --norc \"$t\" \"$f\" || rc=$?\nrm -f \"$f\"\nexit $rc\n"
}

func mongoURI(user, pass string) string {
	return fmt.Sprintf("mongodb://%s:%s@127.0.0.1:27017/admin?directConnection=true", urlEscape(user), urlEscape(pass))
}

// urlEscape escapes the characters that break a MongoDB URI user info.
func urlEscape(s string) string {
	r := strings.NewReplacer("%", "%25", "@", "%40", ":", "%3A", "/", "%2F", "?", "%3F", "#", "%23", "[", "%5B", "]", "%5D")
	return r.Replace(s)
}

func mongoChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	if !mongodRuns(n, c) {
		return nil
	}
	var checks []Check
	if c.Get("kerberos-server") != "" && c.Keyword != "mongodb" {
		checks = append(checks, kerberosMongoCheck(x, n))
	}
	checks = append(checks, Check{
		Name: "root runs mongosh as " + c.Get("user") + " without a password",
		Run: func(ctx context.Context) error {
			// Interactive mongosh reads .mongoshrc.js, as a user's shell does.
			out, err := x.Exec(ctx, n.Name, `echo 'print("ok:" + db.runCommand({connectionStatus: 1}).authInfo.authenticatedUsers.length)' | $(command -v mongosh || command -v mongo) --quiet`)
			if err != nil {
				return err
			}
			if !strings.Contains(out, "ok:1") {
				return fmt.Errorf("not authenticated: %s", strings.TrimSpace(out))
			}
			return nil
		},
	})
	rs := c.Get("replica-set")
	if rs == "" {
		return checks
	}
	return append(checks, Check{Name: "member of replica set " + rs, Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, mongoWaitSecondaryScript(n.Name, c.Get("user"), c.Get("password")))
		return err
	}})
}
