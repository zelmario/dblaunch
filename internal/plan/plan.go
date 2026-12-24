// Package plan turns parsed deploy arguments into a typed, validated
// deployment plan. Everything that can be checked without touching Docker
// is checked here, before anything is destroyed or created.
package plan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
				if !ok {
					errs.add(CodeUnknownVersion, n.Name+": unknown OS \""+t.Rest+"\"",
						"Supported: "+strings.Join(OSNames(), ", "))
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
				}
				image = true
			} else {
				osNode = true
			}
		}
		c := buildComponent(n.Name, kw, t, image || kw.Kind == keywords.ImageOnly, defined, o.Keep, errs)
		if e, ok := c.Options["expose"]; ok && e != "" && !image {
			n.Expose = append(n.Expose, e)
		}
		n.Components = append(n.Components, c)
	}
	for _, c := range n.Components {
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

// fastNode reports whether every keyword of a node can run from an image.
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
		if !kw.Image {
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
		switch v := c.Release.Series; {
		case strings.HasPrefix(v, "5.7"):
			return "2.4"
		case strings.HasPrefix(v, "8.0"), strings.HasPrefix(v, "8.4"), strings.HasPrefix(v, "9.7"):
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
		if n.Provider != ProviderOS {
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
			r, err := o.Catalog.Resolve(c.Keyword, spec, n.OS, o.Arch)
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
