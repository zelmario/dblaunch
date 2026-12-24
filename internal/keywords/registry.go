// Package keywords defines the deploy DSL vocabulary: every keyword, its
// aliases, the options it accepts and their defaults. The vocabulary is
// compatible with anydbver's, so commands written for anydbver mean the
// same thing to dblaunch.
package keywords

import (
	"sort"
	"strings"
)

// Kind says where a keyword runs.
type Kind int

const (
	// OSNode keywords install software on a real OS node (or an image node
	// with docker-image or --fast, when Image is true).
	OSNode Kind = iota
	// ImageOnly keywords always run from a vendor image (pmm-server, coroot-server).
	ImageOnly
	// K8s keywords run on a k3d cluster.
	K8s
	// Meta keywords change the node itself (os, provider).
	Meta
)

// OptKind says how an option value is interpreted.
type OptKind int

const (
	Value    OptKind = iota // free text
	Flag                    // present or absent; a value may refine it
	NodeRef                 // nodeN or default; resolves to the node
	NodeRefs                // comma separated list of nodes (node-list keywords)
)

// Option is one option a keyword accepts.
type Option struct {
	Name    string
	Default string // applied when the option is absent; empty means none
	Kind    OptKind
}

// Keyword is one DSL keyword.
type Keyword struct {
	Name     string
	Aliases  []string
	Kind     Kind
	NodeList bool // the whole value after ':' is a node list (no options)
	Image    bool // has an image-based implementation (docker-image, --fast)
	Product  bool // versions come from the catalogue
	Options  []Option
	// ImageOptions are accepted only when the node runs from an image.
	ImageOptions []Option
}

// Option returns the named option, looking at image options too when image is set.
func (k *Keyword) Option(name string, image bool) (Option, bool) {
	for _, o := range k.Options {
		if o.Name == name {
			return o, true
		}
	}
	if image {
		for _, o := range k.ImageOptions {
			if o.Name == name {
				return o, true
			}
		}
	}
	return Option{}, false
}

// OptionNames lists the valid option names, sorted.
func (k *Keyword) OptionNames(image bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(opts []Option) {
		for _, o := range opts {
			if !seen[o.Name] {
				seen[o.Name] = true
				out = append(out, o.Name)
			}
		}
	}
	add(k.Options)
	if image {
		add(k.ImageOptions)
	}
	sort.Strings(out)
	return out
}

// Default values shared by many keywords.
const (
	DefaultPassword = "secret"
	DefaultCluster  = "cluster1"
	// MinIO requires a secret key of 8 characters or more: its own default.
	DefaultMinioAccess   = "minioadmin"
	DefaultMinioSecret   = "minioadmin"
	DefaultMinioBucket   = "backup"
	DefaultMongoUser     = "dba"
	DefaultMongoPassword = "secret"
	DefaultOS            = "el8"
)

func v(name, def string) Option    { return Option{Name: name, Default: def, Kind: Value} }
func f(name, def string) Option    { return Option{Name: name, Default: def, Kind: Flag} }
func ref(name string) Option       { return Option{Name: name, Kind: NodeRef} }
func refd(name, def string) Option { return Option{Name: name, Default: def, Kind: NodeRef} }
func opts(o ...Option) []Option    { return o }
func join(a ...[]Option) []Option {
	var r []Option
	for _, x := range a {
		r = append(r, x...)
	}
	return r
}

// Common option groups.
var (
	common = opts(v("version", ""), v("expose", ""))

	mysqlBase = opts(
		v("user", "root"), v("password", DefaultPassword), v("opts-file", ""),
		v("cluster", DefaultCluster), ref("master"), v("start-db", "1"),
		f("group-replication", ""), f("mysql-router", ""), v("sql", ""),
	)
	pgBase = opts(
		v("user", "postgres"), v("password", DefaultPassword), ref("master"), v("opts-file", ""),
		v("cluster", DefaultCluster), v("wal", ""), v("logical-db", ""),
		v("start-db", "1"), f("clustercheck", ""), ref("kerberos-server"), v("sql", ""),
	)
	mongoBase = opts(
		v("cluster", DefaultCluster), v("opts-file", ""), ref("master"), v("start-db", "1"),
		v("role", ""), v("replica-set", ""), v("user", DefaultMongoUser),
		v("password", DefaultMongoPassword),
	)
	// Options of image nodes that anydbver reads in its docker-image provider.
	imageCommon = opts(v("cpus", ""), v("cpuset", ""), v("memory", ""), v("docker-image", ""))
	imageDB     = join(imageCommon, opts(v("entrypoint", ""), v("args", ""), v("server-id", ""), v("cluster-name", "")))
	k8sCommon   = opts(v("cluster-name", DefaultCluster), v("namespace", ""), f("helm", ""),
		v("replicas", ""), v("db-version", ""), v("s3", ""), v("bucket", ""), v("region", "us-east-1"))
)

var all = []*Keyword{
	// MySQL family
	{Name: "percona-server", Aliases: []string{"ps", "percona-server-mysql"}, Product: true, Image: true,
		Options:      join(common, mysqlBase, opts(ref("kerberos-server"), f("rocksdb", ""), f("nogtid", ""))),
		ImageOptions: imageDB},
	{Name: "mysql", Product: true, Image: true,
		Options: join(common, mysqlBase), ImageOptions: imageDB},
	// AliSQL is not in anydbver: dbLaunch adds it for its DuckDB engine.
	{Name: "alisql", Product: true,
		Options: join(common, opts(v("user", "root"), v("password", DefaultPassword), v("opts-file", ""),
			v("cluster", DefaultCluster), ref("master"), v("start-db", "1"), v("sql", ""),
			f("nogtid", ""), f("duckdb", "")))},
	{Name: "mydb", Product: true,
		Options: join(common, mysqlBase, opts(f("nogtid", "")))},
	{Name: "mariadb", Product: true, Image: true,
		Options:      join(common, mysqlBase, opts(f("nogtid", ""), f("galera", ""))),
		ImageOptions: imageDB},
	{Name: "percona-xtradb-cluster", Aliases: []string{"pxc"}, Product: true,
		Options: join(common, opts(v("user", "root"), v("password", DefaultPassword), v("opts-file", ""),
			v("cluster", DefaultCluster), ref("master"), v("start-db", "1"), v("sql", ""),
			f("clustercheck", ""), f("galera", "")))},
	{Name: "percona-xtrabackup", Aliases: []string{"pxb"}, Product: true, Options: common},
	{Name: "percona-proxysql", Product: true,
		Options: join(common, opts(ref("master"), v("user", "root"), v("password", DefaultPassword)))},
	{Name: "percona-orchestrator", Product: true,
		Options: join(common, opts(ref("master"), v("user", "root"), v("password", DefaultPassword)))},
	{Name: "sysbench", Product: true,
		Options: join(common, opts(v("user", "root"), v("password", DefaultPassword), ref("mysql"),
			v("port", ""), f("oltprw", "")))},
	{Name: "haproxy-galera", NodeList: true, Options: common},
	{Name: "percona-haproxy", Product: true, Options: join(common, opts(v("repo", "")))},

	// PostgreSQL family
	{Name: "postgresql", Aliases: []string{"pg", "postgres"}, Product: true, Image: true,
		Options: join(common, pgBase), ImageOptions: imageDB},
	{Name: "percona-postgresql", Aliases: []string{"ppg", "percona-postgres"}, Product: true, Image: true,
		Options:      join(common, pgBase, opts(v("tde", ""), f("tde-wal", ""))),
		ImageOptions: imageDB},
	{Name: "patroni", Product: true, Options: join(common, opts(ref("master"), v("cluster", DefaultCluster), ref("standby")))},
	{Name: "repmgr", Options: common},
	{Name: "pgbackrest", Product: true, Options: join(common, opts(v("s3", ""), v("repo", "")))},
	{Name: "barman", Product: true, Options: join(common, opts(v("method", "rsync"), ref("source"),
		v("password", DefaultPassword), v("user", "postgres")))},
	{Name: "pgbouncer", NodeList: true, Product: true, Options: join(common, opts(v("password", DefaultPassword)))},
	{Name: "haproxy-pg", NodeList: true, Options: common},
	{Name: "haproxy-patroni", NodeList: true, Options: common},

	// MongoDB family
	{Name: "percona-server-mongodb", Aliases: []string{"psmdb"}, Product: true, Image: true,
		Options: join(common, mongoBase, opts(ref("kerberos-server"))), ImageOptions: imageDB},
	{Name: "mongodb", Aliases: []string{"mongodb-community"}, Product: true, Image: true,
		Options: join(common, mongoBase), ImageOptions: imageDB},
	{Name: "percona-backup-mongodb", Aliases: []string{"pbm"}, Product: true,
		Options: join(common, opts(v("s3", "")))},
	{Name: "percona-search-mongodb", Aliases: []string{"mongot"}, Product: true, Options: common},
	{Name: "mongos-cfg", NodeList: true, Options: common},
	{Name: "mongos-shard", NodeList: true, Options: common},

	// Other node keywords
	{Name: "clickhouse", Aliases: []string{"clickhouse-server"}, Product: true, Image: true,
		Options: join(common, opts(ref("master"), v("cluster", DefaultCluster), v("shard", "1"),
			v("user", ""), v("password", DefaultPassword))),
		ImageOptions: imageCommon},
	{Name: "valkey", Image: true,
		Options: join(common, opts(v("password", DefaultPassword), ref("master"), f("sentinel", ""),
			v("cluster", ""))),
		ImageOptions: imageCommon},
	{Name: "minio", Image: true,
		Options: join(common, opts(v("access-key", DefaultMinioAccess), v("secret-key", DefaultMinioSecret),
			v("bucket", DefaultMinioBucket))),
		ImageOptions: join(imageCommon, opts(v("admin-port", ""), v("certs", ""), v("port", "")))},
	{Name: "ldap", Options: join(common, opts(v("password", DefaultMongoPassword), v("user", DefaultMongoUser)))},
	{Name: "ldap-master", NodeList: true, Options: common},
	{Name: "kerberos", Options: join(common, opts(v("password", DefaultPassword)))},
	{Name: "nfs-server", Aliases: []string{"nfs"}, Options: common},
	{Name: "nfs-client", Options: join(common, opts(ref("server"), v("mount", "/mnt/nfs")))},
	{Name: "pmm-client", Product: true, Image: true,
		Options:      join(common, opts(v("server", ""))),
		ImageOptions: join(imageCommon, opts(ref("mysql"), v("port", "")))},

	// Image-only keywords
	{Name: "pmm-server", Aliases: []string{"pmm"}, Kind: ImageOnly, Image: true,
		Options: join(common, imageCommon, opts(v("port", ""), v("password", DefaultPassword)))},
	{Name: "coroot-server", Aliases: []string{"coroot"}, Kind: ImageOnly, Image: true,
		Options: join(common, imageCommon, opts(v("port", "")))},
	{Name: "coroot-client", Aliases: []string{"coroot-agent"}, Image: true,
		Options: join(common, opts(ref("server"), v("user", ""), v("password", ""), v("port", "")))},

	// Kubernetes
	{Name: "k3d", Kind: K8s, Options: join(common, opts(v("nodes", ""), v("storage-path", ""),
		v("host-alias", ""), v("ingress-type", ""), v("ingress", ""), v("registry-cache", ""), v("cpus", "")))},
	{Name: "cert-manager", Kind: K8s, Options: common},
	{Name: "k8s-minio", Kind: K8s, Options: join(common, opts(v("certs", "self-signed")))},
	{Name: "k8s-pmm", Kind: K8s, Options: join(common, opts(v("cpus", "")))},
	{Name: "k8s-pmm-ha", Aliases: []string{"pmm-ha"}, Kind: K8s, Options: join(common, opts(
		v("deps", "1.0.0"), v("namespace", "pmm"), v("size", "small"), v("replicas", "3"),
		v("password", "admin"), v("values", "")))},
	{Name: "percona-server-mongodb-operator", Aliases: []string{"k8s-psmdb", "k8s-mongo"}, Kind: K8s,
		Options: join(common, k8sCommon, opts(v("shards", "1")))},
	{Name: "percona-xtradb-cluster-operator", Aliases: []string{"k8s-pxc"}, Kind: K8s,
		Options: join(common, k8sCommon, opts(f("proxysql", "")))},
	{Name: "percona-server-mysql-operator", Aliases: []string{"k8s-ps", "k8s-mysql"}, Kind: K8s,
		Options: join(common, opts(v("cluster-name", DefaultCluster), v("namespace", ""), f("helm", ""), v("replicas", "")))},
	{Name: "percona-postgresql-operator", Aliases: []string{"k8s-pg"}, Kind: K8s,
		Options: join(common, k8sCommon, opts(f("standby", "")))},
	{Name: "cloudnative-pg-operator", Aliases: []string{"cnpg", "k8s-cnpg"}, Kind: K8s,
		Options: join(common, opts(v("cluster-name", DefaultCluster), v("namespace", "cnpg"), v("replicas", "3"),
			v("storage", "1Gi"), v("db-version", ""), v("memory", ""), v("sql", "")))},
	{Name: "crunchy-postgres-operator", Aliases: []string{"crunchy", "k8s-crunchy"}, Kind: K8s,
		Options: join(common, opts(v("cluster-name", DefaultCluster), v("namespace", "crunchy"), v("replicas", "3"),
			v("storage", "1Gi"), v("db-version", ""), v("memory", ""), v("sql", ""),
			v("bucket", ""), v("s3", ""), v("region", "us-east-1")))},

	// Meta
	{Name: "os", Kind: Meta},
	{Name: "provider", Kind: Meta},
}

// OptionAliases maps option aliases to option names, for every keyword.
var OptionAliases = map[string]string{"primary": "master"}

var byName = map[string]*Keyword{}

func init() {
	for _, k := range all {
		byName[k.Name] = k
	}
	for _, k := range all {
		for _, a := range k.Aliases {
			if _, dup := byName[a]; dup {
				panic("keywords: duplicate name " + a)
			}
			byName[a] = k
		}
	}
}

// Lookup resolves a keyword or alias (case-sensitive, as typed).
func Lookup(name string) (*Keyword, bool) {
	k, ok := byName[name]
	return k, ok
}

// All returns every keyword, sorted by name.
func All() []*Keyword {
	out := append([]*Keyword(nil), all...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Names returns every keyword name and alias, sorted.
func Names() []string {
	out := make([]string, 0, len(byName))
	for n := range byName {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// IsOperator reports whether the keyword deploys a Kubernetes operator.
func (k *Keyword) IsOperator() bool { return strings.HasSuffix(k.Name, "-operator") }
