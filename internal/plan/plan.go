// Package plan turns parsed deploy arguments into a typed, validated
// deployment plan. Everything that can be checked without touching Docker
// is checked here, before anything is destroyed or created.
package plan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/zelmario/dblaunch/internal/catalog"
	"github.com/zelmario/dblaunch/internal/dsl"
	"github.com/zelmario/dblaunch/internal/keywords"
)

// Provider of a node.
const (
	ProviderOS    = "os"    // real OS container with systemd
	ProviderImage = "image" // vendor image (docker-image, --fast)
	ProviderK8s   = "k8s"   // k3d cluster
)

// Plan is a validated deployment.
type Plan struct {
	Namespace string  `json:"namespace"`
	Fast      bool    `json:"fast,omitempty"`
	Nodes     []*Node `json:"nodes"`
}

// Node is one container (or one k3d cluster).
type Node struct {
	Name     string   `json:"name"`
	Index    int      `json:"index"`
	OS       string   `json:"os,omitempty"`
	Provider string   `json:"provider"`
	Expose   []string `json:"expose,omitempty"`
	// Image is the vendor image of an image node, filled by the commands
	// that know the default tags (plan, deploy).
	Image      string       `json:"image,omitempty"`
	Components []*Component `json:"components"`
}

// Component is one keyword deployed on a node.
type Component struct {
	Keyword string            `json:"keyword"`
	Typed   string            `json:"typed,omitempty"` // alias as typed, when different
	Spec    string            `json:"version_spec,omitempty"`
	Release *catalog.Release  `json:"release,omitempty"`
	Image   string            `json:"image,omitempty"` // docker-image=<image[:tag]> when given
	Options map[string]string `json:"options,omitempty"`
	Nodes   []string          `json:"nodes,omitempty"` // node-list keywords
	Refs    []Ref             `json:"refs,omitempty"`
	// typed holds the options given on the command line, as opposed to
	// defaults: tools inherit credentials only where none were typed.
	typed map[string]bool
}

// Ref is an edge from a component option to another node.
type Ref struct {
	Option string `json:"option"`
	Node   string `json:"node"`
	Extra  string `json:"extra,omitempty"` // bucket for s3=nodeN/bucket, port for server=nodeN:port
}

// Resolver finds the release for a product version on an OS and arch.
type Resolver interface {
	Resolve(keyword, spec, os, arch string) (*catalog.Release, error)
}

// Options control plan building.
type Options struct {
	Namespace string
	Fast      bool
	Arch      string   // x86_64 or aarch64
	Catalog   Resolver // nil skips version resolution
	// Keep is set for deploy --keep: references may point at nodes that
	// already exist in the namespace.
	Keep bool
}

// supportedOS maps accepted os: values to canonical names.
var supportedOS = map[string]string{
	"el7": "el7", "centos7": "el7",
	"el8": "el8", "rocky8": "el8", "rockylinux8": "el8",
	"el9": "el9", "rocky9": "el9", "rockylinux9": "el9",
	"el10": "el10", "rocky10": "el10", "rockylinux10": "el10",
	"focal": "focal", "20.04": "focal", "ubuntu-20.04": "focal", "ubuntu20.04": "focal",
	"jammy": "jammy", "22.04": "jammy", "ubuntu-22.04": "jammy", "ubuntu22.04": "jammy",
	"noble": "noble", "24.04": "noble", "ubuntu-24.04": "noble", "ubuntu24.04": "noble",
	"bookworm": "bookworm", "debian-12": "bookworm", "debian12": "bookworm",
	"sles15": "sles15",
}

// OSNames returns the canonical OS names, sorted.
func OSNames() []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range supportedOS {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func resolveKeyword(s string) string {
	if k, ok := keywords.Lookup(s); ok {
		return k.Name
	}
	return s
}

func rawValue(s string) bool {
	if s == "os" || s == "provider" {
		return true
	}
	k, ok := keywords.Lookup(s)
	return ok && k.NodeList
}

// Build parses and validates deploy arguments.
func Build(args []string, o Options) (*Plan, *Errors) {
	errs := &Errors{}
	if o.Arch == "" {
		o.Arch = "x86_64"
	}
	nodes, perrs := dsl.Parse(args, resolveKeyword, rawValue)
	for _, e := range perrs {
		errs.add(CodeUnknownKeyword, e.Error(), "")
	}
	p := &Plan{Namespace: o.Namespace, Fast: o.Fast}
	defined := map[int]bool{}
	for _, n := range nodes {
		defined[n.Index] = true
	}
	for _, dn := range nodes {
		p.Nodes = append(p.Nodes, buildNode(dn, o, defined, errs))
	}
	inheritCredentials(p)
	patroniScopeFromPG(p)
	checkRefTargets(p, errs)
	checkGTIDModes(p, errs)
	checkPBMEveryMember(p, errs)
	pmmClientMajor(p, errs)
	checkWindows(p, o, errs)
	if errs.Empty() && o.Catalog != nil {
		resolveVersions(p, o, errs)
	}
	if errs.Empty() {
		checkPGMajors(p, errs)
	}
	if errs.Empty() {
		return p, nil
	}
	return p, errs
}

var (
	pgServers    = []string{"postgresql", "percona-postgresql"}
	mongoServers = []string{"percona-server-mongodb", "mongodb"}
)

// refTargets names, for a keyword's option that points at a node, the
// keywords that node must run. A wrong target used to fail half way
// through the deploy, after every image was built.
var refTargets = map[string]map[string][]string{
	"pmm-client":             {"server": {"pmm-server"}, "mysql": mysqlServers},
	"coroot-client":          {"server": {"coroot-server"}},
	"percona-proxysql":       {"master": mysqlServers},
	"percona-orchestrator":   {"master": mysqlServers},
	"sysbench":               {"mysql": append([]string{"percona-proxysql", "haproxy-galera", "percona-haproxy"}, mysqlServers...)},
	"barman":                 {"source": pgServers},
	"nfs-client":             {"server": {"nfs-server"}},
	"percona-backup-mongodb": {"s3": {"minio"}},
	"pgbackrest":             {"s3": {"minio"}},
	"patroni":                {"master": pgServers, "standby": pgServers},
	"postgresql":             {"master": pgServers, "kerberos-server": {"kerberos"}},
	"percona-postgresql":     {"master": pgServers, "kerberos-server": {"kerberos"}},
	"percona-server":         {"master": mysqlServers, "kerberos-server": {"kerberos"}},
	"mysql":                  {"master": mysqlServers},
	"mariadb":                {"master": mysqlServers},
	"percona-server-mongodb": {"master": mongoServers, "kerberos-server": {"kerberos"}},
	"mongodb":                {"master": mongoServers},
	"ldap-master":            {"ldap-master": {"ldap"}},
	"pgbouncer":              {"pgbouncer": append([]string{"haproxy-pg", "haproxy-patroni"}, pgServers...)},
	"haproxy-pg":             {"haproxy-pg": pgServers},
	"haproxy-patroni":        {"haproxy-patroni": {"patroni"}},
}

// requiredRefs are options a keyword cannot work without. pmm-client is not
// here: without server= it installs the client unregistered, which is how
// the prebuilt images carry it.
var requiredRefs = map[string]string{"nfs-client": "server"}

// checkGTIDModes refuses async replication between a server with GTIDs and
// one without (nogtid): MySQL stops it with "gtid_mode=OFF on the source,
// ON on the replica". PXC always runs with GTIDs; MariaDB has no gtid_mode.
func checkGTIDModes(p *Plan, errs *Errors) {
	byName := map[string]*Node{}
	for _, n := range p.Nodes {
		byName[n.Name] = n
	}
	gtidServer := func(n *Node) *Component {
		for _, c := range n.Components {
			switch c.Keyword {
			case "percona-server", "mysql", "alisql", "percona-xtradb-cluster":
				return c
			}
		}
		return nil
	}
	for _, n := range p.Nodes {
		c := gtidServer(n)
		if c == nil || c.Keyword == "percona-xtradb-cluster" || c.Has("group-replication") || c.Has("galera") {
			continue
		}
		src := c.Options["master"]
		sn := byName[src]
		if src == "" || sn == nil {
			continue
		}
		sc := gtidServer(sn)
		if sc == nil {
			continue
		}
		if c.Has("nogtid") != sc.Has("nogtid") {
			errs.add(CodeUnknownOption, n.Name+": nogtid must be set on both "+n.Name+" and its source "+src+
				": gtid_mode=OFF on one side and ON on the other cannot replicate", "")
		}
	}
}

// checkPBMEveryMember refuses pbm on only some members of a replica set:
// PBM needs pbm-agent next to every mongod, and its backups fail with
// "no progress from leader" when the primary has none.
func checkPBMEveryMember(p *Plan, errs *Errors) {
	members := map[string][]*Node{}
	withPBM := map[string]bool{}
	for _, n := range p.Nodes {
		for _, c := range n.Components {
			if (c.Keyword == "percona-server-mongodb" || c.Keyword == "mongodb") && c.Options["replica-set"] != "" {
				rs := c.Options["replica-set"]
				members[rs] = append(members[rs], n)
				if hasKeyword(n, "percona-backup-mongodb") {
					withPBM[rs] = true
				}
			}
		}
	}
	for rs, ns := range members {
		if !withPBM[rs] {
			continue
		}
		for _, n := range ns {
			if !hasKeyword(n, "percona-backup-mongodb") {
				errs.add(CodeUnknownOption, n.Name+": replica set "+rs+" has pbm on other members but not on "+n.Name+
					": PBM needs pbm-agent next to every mongod", "Add pbm to "+n.Name+".")
			}
		}
	}
}

func checkRefTargets(p *Plan, errs *Errors) {
	byName := map[string]*Node{}
	for _, n := range p.Nodes {
		byName[n.Name] = n
	}
	runs := func(n *Node, kws []string) bool {
		for _, c := range n.Components {
			if slices.Contains(kws, c.Keyword) {
				return true
			}
		}
		return false
	}
	for _, n := range p.Nodes {
		for _, c := range n.Components {
			if opt, ok := requiredRefs[c.Keyword]; ok && c.Options[opt] == "" {
				errs.add(CodeUnknownOption, fmt.Sprintf("%s: %s needs %s=nodeN", n.Name, c.Keyword, opt),
					fmt.Sprintf("Name the node it uses: %s:%s=node0", c.Keyword, opt))
			}
			targets := refTargets[c.Keyword]
			for _, r := range c.Refs {
				want, ok := targets[r.Option]
				if !ok {
					continue
				}
				t := byName[r.Node]
				if t == nil || runs(t, want) {
					continue // a node of an earlier deploy (--keep), or right
				}
				errs.add(CodeUnknownOption, fmt.Sprintf("%s: %s %s=%s: %s runs no %s", n.Name, c.Keyword, r.Option, r.Node, r.Node, strings.Join(want, " or ")),
					fmt.Sprintf("Point %s at the node that runs it.", r.Option))
			}
		}
	}
}

// pmmClientMajor makes an unpinned pmm-client follow its server's major
// (a PMM 3 client cannot register with PMM 2), and refuses a pinned
// client of the other major.
func pmmClientMajor(p *Plan, errs *Errors) {
	major := func(spec string) string {
		if spec == "" || spec == "latest" {
			return ""
		}
		m, _, _ := strings.Cut(spec, ".")
		return m
	}
	for _, n := range p.Nodes {
		for _, c := range n.Components {
			if c.Keyword != "pmm-client" {
				continue
			}
			host, _, _ := strings.Cut(c.Options["server"], ":")
			var srv *Component
			for _, t := range p.Nodes {
				if t.Name != host {
					continue
				}
				for _, tc := range t.Components {
					if tc.Keyword == "pmm-server" {
						srv = tc
					}
				}
			}
			if srv == nil {
				continue
			}
			want := major(srv.Spec)
			if want == "" {
				continue // the newest server: the newest client matches it
			}
			switch have := major(c.Spec); {
			case have == "":
				c.Spec = want
			case have != want:
				errs.add(CodeUnknownVersion, fmt.Sprintf("%s: pmm-client %s cannot register with PMM Server %s on %s", n.Name, c.Spec, srv.Spec, host),
					fmt.Sprintf("Give the client the server's major: pmm-client:%s, or leave its version out", want))
			}
		}
	}
}

// patroniScopeFromPG names a Patroni cluster after pg's cluster= when
// patroni:cluster= was not typed: ppg:17,cluster=prod patroni runs scope
// prod, as the cluster label PMM gets says. Resolved here, so a playbook
// from the saved plan uses the same scope.
func patroniScopeFromPG(p *Plan) {
	for _, n := range p.Nodes {
		var pg, pat *Component
		for _, c := range n.Components {
			switch c.Keyword {
			case "postgresql", "percona-postgresql":
				pg = c
			case "patroni":
				pat = c
			}
		}
		if pg != nil && pat != nil && pg.typed["cluster"] && !pat.typed["cluster"] {
			pat.Options["cluster"] = pg.Options["cluster"]
		}
	}
}

// credentialSources are tools that log in to a database server on
// another node (or their own): the option naming it ("" for the tool's
// own node) and the server keywords.
var credentialSources = map[string]struct {
	ref     string
	servers []string
}{
	"sysbench":             {"mysql", append([]string{"percona-proxysql"}, mysqlServers...)},
	"percona-proxysql":     {"master", mysqlServers},
	"percona-orchestrator": {"master", mysqlServers},
	"barman":               {"source", []string{"postgresql", "percona-postgresql"}},
}

var mysqlServers = []string{"percona-server", "mysql", "mariadb", "percona-xtradb-cluster", "alisql", "mydb"}

// inheritCredentials gives a tool the user and password of the server it
// logs in to, unless they were typed: with ps:8.4,password=foo, sysbench
// on the node must not try the default password.
func inheritCredentials(p *Plan) {
	byName := map[string]*Node{}
	for _, n := range p.Nodes {
		byName[n.Name] = n
	}
	// Twice: sysbench through ProxySQL takes what ProxySQL took from its
	// server, wherever the nodes sit in the command.
	for range 2 {
		inheritOnce(p, byName)
	}
}

func inheritOnce(p *Plan, byName map[string]*Node) {
	for _, n := range p.Nodes {
		for _, c := range n.Components {
			src, ok := credentialSources[c.Keyword]
			if !ok {
				continue
			}
			target := n
			if src.ref != "" {
				if v := c.Options[src.ref]; v != "" {
					name, _, _ := strings.Cut(v, ":")
					name, _, _ = strings.Cut(name, "/")
					target = byName[name]
				}
			}
			if target == nil {
				continue
			}
			for _, sc := range target.Components {
				if !slices.Contains(src.servers, sc.Keyword) {
					continue
				}
				for _, k := range []string{"user", "password"} {
					if v, set := sc.Options[k]; set && !c.typed[k] {
						c.Options[k] = v
					}
				}
				break
			}
		}
	}
}

// checkPGMajors rejects a physical PostgreSQL replica of another major
// than its source: streaming replication copies the data files, which
// only one major reads. Logical replication (wal=logical) crosses majors.
func checkPGMajors(p *Plan, errs *Errors) {
	pgOf := func(n *Node) *Component {
		for _, c := range n.Components {
			if c.Keyword == "postgresql" || c.Keyword == "percona-postgresql" {
				return c
			}
		}
		return nil
	}
	major := func(c *Component) string {
		if c.Release != nil && c.Release.Series != "" {
			return c.Release.Series
		}
		v, _, _ := strings.Cut(c.Spec, ".")
		if v == "9" || v == "8" { // 9.6, 8.4: two parts before PostgreSQL 10
			parts := strings.SplitN(c.Spec, ".", 3)
			if len(parts) > 1 {
				v += "." + parts[1]
			}
		}
		return v
	}
	byName := map[string]*Node{}
	for _, n := range p.Nodes {
		byName[n.Name] = n
		for _, c := range n.Components {
			if c.Keyword == "repmgr" && c.Spec != "" && c.Spec != "latest" {
				errs.add(CodeUnknownVersion, n.Name+": repmgr takes no version: its package is built for each PostgreSQL major, and dbLaunch installs the one for this node's PostgreSQL",
					"Leave the version out: repmgr")
			}
		}
	}
	for _, n := range p.Nodes {
		pg := pgOf(n)
		if pg == nil {
			continue
		}
		src, patroni := pg.Get("master"), false
		for _, c := range n.Components {
			if c.Keyword == "patroni" {
				// Patroni members are physical copies, wal=logical or not.
				patroni = true
				if c.Get("master") != "" {
					src = c.Get("master")
				}
			}
		}
		if pg.Get("wal") == "logical" && !patroni {
			continue
		}
		if src == "" || byName[src] == nil || pgOf(byName[src]) == nil {
			continue
		}
		have, want := major(pg), major(pgOf(byName[src]))
		if have == "" || want == "" || have == "latest" || want == "latest" || have == want {
			continue
		}
		hint := fmt.Sprintf("Give %s PostgreSQL %s, or add wal=logical for logical replication across majors", n.Name, want)
		if patroni {
			hint = fmt.Sprintf("Give %s PostgreSQL %s: Patroni members are physical copies of the leader", n.Name, want)
		}
		errs.add(CodeUnknownOption, fmt.Sprintf("%s: PostgreSQL %s cannot stream from %s, which runs PostgreSQL %s: a physical replica needs the same major", n.Name, have, src, want), hint)
	}
}

func buildNode(dn dsl.Node, o Options, defined map[int]bool, errs *Errors) *Node {
	if o.Fast && !fastNode(dn) {
		// --fast runs from images where every keyword of the node has
		// one; a node with a keyword that has none (pbm, proxysql,
		// pgbouncer...) is a full OS node, as without --fast.
		o.Fast = false
	}
	win := windowsNode(dn)
	if win != "" {
		// Windows nodes install from their own disks: no images.
		o.Fast = false
	}
	n := &Node{Name: dn.Name, Index: dn.Index, OS: keywords.DefaultOS, Provider: ProviderOS}
	image, osNode, k8s := false, false, false
	var osTyped string
	seen := map[string]bool{}
	for _, t := range dn.Tokens {
		kw, ok := keywords.Lookup(t.Keyword)
		if !ok {
			errs.unknownKeyword(n.Name, t)
			continue
		}
		// A node runs each service once; operators are the exception (two
		// k8s-pg clusters, a primary and its standby, on one k3d).
		if kw.Kind != keywords.K8s && kw.Kind != keywords.Meta {
			if seen[kw.Name] {
				errs.add(CodeError, n.Name+": "+t.Keyword+" is given twice (in \""+t.Raw+"\")",
					"Each node takes a keyword once. Was "+n.Name+" written twice where the next node was meant?")
				continue
			}
			seen[kw.Name] = true
		}
		switch kw.Kind {
		case keywords.Meta:
			switch kw.Name {
			case "os":
				osTyped = t.Rest
				canon, ok := supportedOS[strings.ToLower(t.Rest)]
				if win != "" {
					canon, ok = win, true
				}
				if !ok {
					errs.add(CodeUnknownVersion, n.Name+": unknown OS \""+t.Rest+"\"",
						"Supported: "+strings.Join(append(OSNames(), "win2022"), ", "))
					continue
				}
				n.OS = canon
			case "provider":
				if t.Rest != "kubectl" {
					errs.add(CodeUnknownOption, n.Name+": unknown provider \""+t.Rest+"\"", "The only provider value is kubectl.")
					continue
				}
				k8s = true
			}
			continue
		case keywords.K8s:
			k8s = true
		case keywords.ImageOnly:
			image = true
		default:
			if kw.Name == "coroot-client" {
				// An agent next to whatever runs on the node, image or OS.
				break
			}
			if t.Has("docker-image") || o.Fast {
				if !kw.Image {
					errs.add(CodeUnknownOption, n.Name+": "+kw.Name+" has no image-based deploy",
						"Drop docker-image (or --fast) to deploy it on a full OS node.")
				} else if opt := imageUnsupported(kw, t); opt != "" {
					errs.add(CodeUnknownOption, n.Name+": "+t.Keyword+","+opt+" needs the full OS deploy: the "+kw.Name+" image does not apply it",
						"Drop docker-image to deploy "+n.Name+" on a full OS node, or drop "+opt+"=.")
				}
				image = true
			} else {
				osNode = true
			}
		}
		c := buildComponent(n.Name, kw, t, image || kw.Kind == keywords.ImageOnly, defined, o.Keep, errs)
		if e, ok := c.Options["expose"]; ok && c.typed["expose"] {
			switch {
			case kw.Kind == keywords.K8s && kw.Name != "crunchy-postgres-operator":
				errs.add(CodeUnknownOption, n.Name+": "+t.Keyword+",expose: only crunchy exposes its service from Kubernetes",
					"Reach the cluster with dblaunch exec, or kubectl port-forward from dblaunch shell.")
			case kw.Kind != keywords.K8s && e == "":
				errs.add(CodeUnknownOption, n.Name+": "+t.Keyword+",expose needs a port: expose=3306 or expose=13306:3306", "")
			}
		}
		if e, ok := c.Options["expose"]; ok && e != "" && !image {
			n.Expose = append(n.Expose, e)
		}
		n.Components = append(n.Components, c)
	}
	for _, c := range n.Components {
		if (c.Keyword == "percona-server-mongodb" || c.Keyword == "mongodb") && c.typed["role"] {
			switch r := c.Options["role"]; {
			case r != "shard" && r != "cfg":
				errs.add(CodeUnknownOption, n.Name+": role="+r+": a MongoDB node is role=shard or role=cfg", "Leave role= out for a plain replica set.")
			case c.Options["replica-set"] == "":
				errs.add(CodeUnknownOption, n.Name+": role="+r+" needs replica-set=: shards and config servers are replica sets", "Add replica-set=rs0 (or cfg for the config servers).")
			}
		}
		if c.Keyword == "ldap-master" && hasKeyword(n, "mongodb") {
			errs.add(CodeUnknownOption, n.Name+": ldap-master on MongoDB Community: LDAP logins are a Percona Server for MongoDB feature",
				"Use psmdb instead of mongodb on "+n.Name+".")
		}
		if c.Keyword == "ldap-master" && c.Has("native") && !hasPSMDB(n) {
			errs.add(CodeUnknownOption, n.Name+": ldap-master:...,native needs psmdb on the node",
				"Native LDAP is a Percona Server for MongoDB feature. Without native, ldap-master works with any database.")
		}
	}
	switch {
	case k8s:
		n.Provider, n.OS = ProviderK8s, ""
		if image || osNode {
			errs.add(CodeUnknownOption, n.Name+": Kubernetes keywords cannot share a node with other keywords",
				"Put k3d and operators on their own node.")
		}
	case win != "" && image:
		errs.add(CodeImageMixed, n.Name+": docker-image does not apply to a Windows node", "Drop docker-image (and --fast) from "+n.Name+".")
	case win != "":
		n.Provider = ProviderWindows
	case image:
		n.Provider, n.OS = ProviderImage, ""
		if osNode && !o.Fast {
			errs.add(CodeImageMixed, n.Name+": docker-image keywords cannot share a node with OS keywords",
				"Keep one docker-image keyword per node, or drop docker-image.")
		}
		if osTyped != "" {
			errs.add(CodeImageMixed, n.Name+": os:"+osTyped+" does not apply to an image node", "Drop os: or docker-image.")
		}
	}
	return n
}

// imageOptions are the options the image-based deploy of a database
// applies, besides version=, expose= and the image options (docker-image,
// memory...). Any other option needs the full OS deploy: --fast deploys
// such a node on a full OS, and docker-image refuses it, rather than
// accept an option and ignore it. Keywords not listed apply every option.
var imageOptions = map[string][]string{
	"percona-server":         {"master", "password", "server-id", "group-replication", "nogtid"},
	"mysql":                  {"master", "password", "server-id", "group-replication", "nogtid"},
	"mariadb":                {"master", "password"},
	"postgresql":             {"master", "password", "wal", "logical-db", "opts-file"},
	"percona-postgresql":     {"master", "password", "wal", "logical-db", "opts-file"},
	"percona-server-mongodb": {"master", "password", "user", "replica-set", "role"},
	"mongodb":                {"master", "password", "user", "replica-set", "role"},
}

// imageUnsupported returns the first option of t the image-based deploy
// of kw would ignore, or "".
func imageUnsupported(kw *keywords.Keyword, t dsl.Token) string {
	allowed, listed := imageOptions[kw.Name]
	if !listed {
		return ""
	}
	for _, o := range t.Options {
		name := o.Name
		if a, ok := keywords.OptionAliases[name]; ok {
			name = a
		}
		if name == "version" || name == "expose" || slices.Contains(allowed, name) {
			continue
		}
		if _, isImage := kw.Option(name, true); isImage {
			if _, isOS := kw.Option(name, false); !isOS {
				continue // docker-image, memory, cpus...
			}
		}
		return name
	}
	return ""
}

// fastNode reports whether every keyword of a node can run from an image,
// with every option it was given.
func fastNode(dn dsl.Node) bool {
	for _, t := range dn.Tokens {
		kw, ok := keywords.Lookup(t.Keyword)
		if !ok {
			continue
		}
		switch kw.Kind {
		case keywords.Meta, keywords.K8s, keywords.ImageOnly:
			continue
		}
		if kw.Name == "coroot-client" {
			continue
		}
		if !kw.Image || imageUnsupported(kw, t) != "" {
			return false
		}
	}
	return true
}

func buildComponent(node string, kw *keywords.Keyword, t dsl.Token, image bool, defined map[int]bool, keep bool, errs *Errors) *Component {
	c := &Component{Keyword: kw.Name, Spec: t.Version, Options: map[string]string{}}
	if t.Keyword != kw.Name {
		c.Typed = t.Keyword
	}
	if kw.NodeList {
		rest := t.Rest
		if kw.Name == "ldap-master" {
			// ldap-master:node0,native: PSMDB's own LDAP support instead
			// of saslauthd.
			var parts []string
			for _, p := range strings.Split(rest, ",") {
				if p == "native" {
					c.Options["native"] = ""
					continue
				}
				parts = append(parts, p)
			}
			rest = strings.Join(parts, ",")
		}
		if kw.Name == "pgbouncer" {
			// pgbouncer:1.26.2,node1,node2: a version may come before the
			// node list, which anydbver's syntax has no room for.
			if first, more, _ := strings.Cut(rest, ","); first == "latest" || first != "" && first[0] >= '0' && first[0] <= '9' {
				c.Spec, rest = first, more
			}
		}
		// Options may follow the node list: pgbouncer:node0,password=foo.
		var parts []string
		for _, p := range strings.Split(rest, ",") {
			name, val, isOpt := strings.Cut(p, "=")
			if !isOpt {
				parts = append(parts, p)
				continue
			}
			if _, ok := kw.Option(name, false); !ok {
				errs.add(CodeUnknownOption, fmt.Sprintf("%s: %s: unknown option %s=", node, kw.Name, name),
					"Its options: "+strings.Join(kw.OptionNames(false), ", "))
				continue
			}
			if name == "version" {
				c.Spec = val
				continue
			}
			if c.typed == nil {
				c.typed = map[string]bool{}
			}
			c.typed[name] = true
			c.Options[name] = val
		}
		rest = strings.Join(parts, ",")
		c.Nodes, c.Refs = parseNodeList(node, kw.Name, rest, defined, keep, errs)
		return c
	}
	if image && c.Spec == "" && len(t.Options) > 0 && !t.Options[0].HasValue {
		// Image tags need not look like versions: valkey:unstable,docker-image.
		if _, known := kw.Option(t.Options[0].Name, true); !known {
			c.Spec = t.Options[0].Name
			t.Options = t.Options[1:]
		}
	}
	if dsl.IsNodeRef(t.Version) {
		// ldap-master:node1 style handled by NodeList; here a node in the
		// version slot is an error.
		errs.add(CodeUnknownVersion, node+": "+t.Raw+": a node name is not a version", "")
	}
	for _, opt := range t.Options {
		name := opt.Name
		if a, ok := keywords.OptionAliases[name]; ok {
			name = a
		}
		def, ok := kw.Option(name, image)
		if !ok {
			errs.unknownOption(node, kw, t, opt.Name, image)
			continue
		}
		val := opt.Value
		if !opt.HasValue || val == "" {
			val = def.Default
			if def.Kind == keywords.Flag && val == "" {
				val = "true"
			}
		}
		if name == "docker-image" {
			c.Image = opt.Value
			continue
		}
		if c.typed == nil {
			c.typed = map[string]bool{}
		}
		c.typed[name] = true
		c.Options[name] = val
		if def.Kind == keywords.NodeRef || isNodeValued(name) {
			if r, ok := parseRef(node, name, val, defined, keep, errs); ok {
				c.Refs = append(c.Refs, r)
			}
		}
	}
	if v := c.Options["version"]; v != "" {
		// pg,version=16.4 is pg:16.4 written as an option.
		if c.Spec != "" && c.Spec != v {
			errs.add(CodeUnknownVersion, fmt.Sprintf("%s: %s: two versions, %s and version=%s", node, t.Raw, c.Spec, v),
				"Give the version once: "+t.Keyword+":"+v+" or "+t.Keyword+",version="+v+".")
		} else {
			c.Spec = v
		}
		delete(c.Options, "version")
	}
	for _, name := range []string{"opts-file", "entrypoint"} {
		// Files read on this machine: resolved now, so the deploy reads
		// the file plan checked.
		f, set := c.Options[name]
		if !set {
			continue
		}
		abs, err := filepath.Abs(f)
		if err == nil {
			_, err = os.Stat(abs)
		}
		if f == "" || err != nil {
			errs.add(CodeUnknownOption, fmt.Sprintf("%s: %s=%s: no such file on this machine", node, name, f),
				"Give the path of a file on the machine that runs dblaunch. anydbver's bundled configs/ files are not part of dbLaunch.")
			continue
		}
		c.Options[name] = abs
	}
	for _, def := range kw.Options {
		if _, set := c.Options[def.Name]; !set && def.Default != "" && def.Kind != keywords.Flag &&
			def.Name != "version" && def.Kind != keywords.NodeRef {
			c.Options[def.Name] = def.Default
		}
	}
	if (kw.Name == "postgresql" || kw.Name == "percona-postgresql") &&
		c.Options["master"] != "" && c.Options["logical-db"] != "" && c.Options["wal"] == "" {
		// logical-db names what to subscribe to: a logical replica.
		c.Options["wal"] = "logical"
	}
	return c
}

// isNodeValued reports options whose value starts with a node reference
// even though they also carry extra data (s3=node0/bucket, server=node0:8443).
func isNodeValued(name string) bool {
	switch name {
	case "s3", "server", "mysql", "source":
		return true
	}
	return false
}

func parseRef(node, opt, val string, defined map[int]bool, keep bool, errs *Errors) (Ref, bool) {
	target, extra := val, ""
	if i := strings.IndexAny(val, "/:"); i >= 0 {
		target, extra = val[:i], val[i+1:]
	}
	idx, ok := dsl.NodeIndex(target)
	if !ok {
		if opt == "s3" || opt == "server" {
			return Ref{}, false // an external URL or host
		}
		errs.add(CodeUnknownOption, node+": "+opt+"="+val+" is not a node", "Use node0, node1, ... or default.")
		return Ref{}, false
	}
	if !defined[idx] && !keep {
		errs.add(CodeUnknownOption, node+": "+opt+"="+val+" refers to "+dsl.NodeName(idx)+", which is not in this deploy", "")
		return Ref{}, false
	}
	if dsl.NodeName(idx) == node && opt == "master" {
		errs.add(CodeUnknownOption, node+": master="+val+" points at the node itself", "")
		return Ref{}, false
	}
	return Ref{Option: opt, Node: dsl.NodeName(idx), Extra: extra}, true
}

// parseNodeList reads node lists such as "node1,node2", "rs0/node1,node2"
// and "rs0/node0,node1,rs1/node3,node4".
func parseNodeList(node, kw, rest string, defined map[int]bool, keep bool, errs *Errors) ([]string, []Ref) {
	if rest == "" {
		errs.add(CodeUnknownOption, node+": "+kw+" needs a node list, for example "+kw+":node1,node2", "")
		return nil, nil
	}
	var nodes []string
	var refs []Ref
	for _, part := range strings.Split(rest, ",") {
		set := ""
		if i := strings.IndexByte(part, '/'); i >= 0 {
			set, part = part[:i], part[i+1:]
		}
		idx, ok := dsl.NodeIndex(part)
		if !ok {
			errs.add(CodeUnknownOption, node+": "+kw+": "+part+" is not a node", "Use node0, node1, ...")
			continue
		}
		if !defined[idx] && !keep {
			errs.add(CodeUnknownOption, node+": "+kw+" refers to "+dsl.NodeName(idx)+", which is not in this deploy", "")
			continue
		}
		name := dsl.NodeName(idx)
		nodes = append(nodes, name)
		refs = append(refs, Ref{Option: kw, Node: name, Extra: set})
	}
	return nodes, refs
}

// xtrabackupSeries returns the XtraBackup series that matches the MySQL
// server of a node, or "" when the node has none.
func xtrabackupSeries(n *Node) string {
	for _, c := range n.Components {
		switch c.Keyword {
		case "percona-server", "mysql", "percona-xtradb-cluster":
		default:
			continue
		}
		if c.Release == nil {
			return ""
		}
		// XtraBackup 2.4 backs up 5.6 and 5.7; from 8.0 on, each server
		// series has its own (8.1, 8.2 and 8.3 too). A series without one,
		// such as MySQL 9.1, fails to resolve rather than get another.
		switch v := c.Release.Series; {
		case strings.HasPrefix(v, "5.6"), strings.HasPrefix(v, "5.7"):
			return "2.4"
		case len(v) >= 3 && (v[0] == '8' || v[0] == '9'):
			return v[:3]
		}
		return ""
	}
	return ""
}

// pinnedTools are products whose versions joined the catalogue after the
// first releases: with an older catalogue, a version asked for must fail
// rather than install whatever build is newest.
var pinnedTools = map[string]bool{"patroni": true, "pgbackrest": true, "pgbouncer": true, "barman": true}

func resolveVersions(p *Plan, o Options, errs *Errors) {
	for _, n := range p.Nodes {
		if n.Provider != ProviderOS && n.Provider != ProviderWindows {
			continue
		}
		// XtraBackup last: unpinned, it follows the server of its node.
		comps := make([]*Component, 0, len(n.Components))
		for _, c := range n.Components {
			if c.Keyword != "percona-xtrabackup" {
				comps = append(comps, c)
			}
		}
		for _, c := range n.Components {
			if c.Keyword == "percona-xtrabackup" {
				comps = append(comps, c)
			}
		}
		for _, c := range comps {
			kw, _ := keywords.Lookup(c.Keyword)
			if !kw.Product {
				continue
			}
			spec := c.Spec
			if spec == "latest" {
				spec = ""
			}
			if c.Keyword == "percona-xtrabackup" && spec == "" {
				// The backup tool must match the server it copies: the
				// summary then shows the build that is installed.
				spec = xtrabackupSeries(n)
			}
			osName := n.OS
			if n.Provider == ProviderWindows {
				// The Linux packages give the versions that exist; the EDB
				// installer of the same version is checked before the
				// deploy.
				osName = keywords.DefaultOS
			}
			r, err := o.Catalog.Resolve(c.Keyword, spec, osName, o.Arch)
			if errors.Is(err, catalog.ErrUnknownProduct) {
				if spec != "" && pinnedTools[c.Keyword] {
					// An older catalogue: installing the newest build
					// would ignore the version asked for.
					errs.add(CodeUnknownVersion, n.Name+": this version catalogue has no "+c.Keyword+" versions, so "+c.Keyword+":"+spec+" cannot be pinned",
						"Run dblaunch update, or leave the version out")
				}
				// Not in the catalogue yet: its recipe picks the version.
				continue
			}
			if err != nil {
				errs.add(CodeUnknownVersion, n.Name+": "+err.Error(), "")
				continue
			}
			if n.Provider == ProviderWindows {
				// The version alone: Windows gets the EDB installer of it,
				// not the Linux package release.
				w := *r
				w.Version, _, _ = strings.Cut(r.Version, "-")
				w.OS, w.Packages, w.PackageVersion, w.Repo, w.Extras = n.OS, nil, "", catalog.Repo{}, nil
				r = &w
			}
			c.Release = r
		}
	}
}

// Get returns an option value, or "" when it is not set.
func (c *Component) Get(name string) string { return c.Options[name] }

func hasPSMDB(n *Node) bool {
	for _, c := range n.Components {
		if c.Keyword == "percona-server-mongodb" {
			return true
		}
	}
	return false
}

// Has reports whether an option or flag was set.
func (c *Component) Has(name string) bool { _, ok := c.Options[name]; return ok }

func hasKeyword(n *Node, kw string) bool {
	for _, c := range n.Components {
		if c.Keyword == kw {
			return true
		}
	}
	return false
}
