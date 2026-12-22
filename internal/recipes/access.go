package recipes

import (
	"strings"

	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Endpoint is one way into a deployed component: where it listens inside
// its node, the login, and the command that opens a client on the node.
// The deploy summary and `dblaunch info` print them.
type Endpoint struct {
	Name     string `json:"name"`
	Port     int    `json:"port,omitempty"`
	Scheme   string `json:"scheme,omitempty"` // http or https: the endpoint is a URL
	Path     string `json:"path,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
	Client   string `json:"client,omitempty"` // run inside the node: dblaunch exec nodeN -- <client>
	Note     string `json:"note,omitempty"`
}

// Access returns the endpoints of a component of node n. Components with
// nothing to connect to (pbm, xtrabackup, sysbench) return a note or nil.
// Kubernetes operators are not listed here: their credentials live in the
// cluster (see the k8s package).
func Access(n *plan.Node, c *plan.Component) []Endpoint {
	kw := c.Keyword
	user, pass := c.Get("user"), c.Get("password")
	switch {
	case isMySQLFamily(kw) || isMariaDB(kw) || isPXC(kw):
		e := []Endpoint{{Name: "MySQL", Port: 3306, User: user, Password: pass, Client: "mysql"}}
		if c.Has("mysql-router") {
			e = append(e, Endpoint{Name: "MySQL Router read-write", Port: 6446, User: user, Password: pass},
				Endpoint{Name: "MySQL Router read-only", Port: 6447, User: user, Password: pass})
		}
		return e
	case isPostgres(kw):
		return []Endpoint{{Name: "PostgreSQL", Port: 5432, User: user, Password: pass, Client: "psql"}}
	case isMongo(kw):
		name := "MongoDB"
		if isMongosNode(n) {
			name = "mongos"
		}
		client := "mongosh"
		if c.Release != nil && !atLeast(c.Release.Version, "6.0") && c.Image == "" {
			client = "mongo" // the legacy shell, which servers before 6.0 ship
		}
		return []Endpoint{{Name: name, Port: 27017, User: user, Password: pass, Client: client,
			Note: "authentication database admin"}}
	case kw == "clickhouse":
		return []Endpoint{
			{Name: "ClickHouse native", Port: 9000, User: "default", Password: pass, Client: "clickhouse-client"},
			{Name: "ClickHouse HTTP", Port: 8123, Scheme: "http", User: "default", Password: pass},
		}
	case kw == "valkey":
		e := []Endpoint{{Name: "Valkey", Port: 6379, Password: pass, Client: "valkey-cli"}}
		if c.Has("sentinel") {
			e = append(e, Endpoint{Name: "Valkey Sentinel", Port: 26379, Note: `master name "mymaster"`})
		}
		return e
	case kw == "minio":
		scheme := "https"
		if c.Get("certs") == "none" {
			scheme = "http"
		}
		return []Endpoint{
			{Name: "MinIO S3", Port: 9000, Scheme: scheme, User: c.Get("access-key"), Password: c.Get("secret-key"),
				Note: "bucket " + c.Get("bucket")},
			{Name: "MinIO console", Port: 9090, Scheme: "http", User: c.Get("access-key"), Password: c.Get("secret-key")},
		}
	case kw == "pmm-server":
		port := 443
		if pmmServerPort(c) == "8443" {
			port = 8443
		}
		return []Endpoint{{Name: "PMM web UI", Port: port, Scheme: "https", User: "admin", Password: pass}}
	case kw == "pmm-client":
		return []Endpoint{{Name: "PMM client", Client: "pmm-admin list", Note: "registered with " + c.Get("server")}}
	case kw == "percona-proxysql":
		return []Endpoint{
			{Name: "ProxySQL traffic", Port: 6033, User: user, Password: pass},
			{Name: "ProxySQL admin", Port: 6032, User: "admin", Password: keywords.DefaultPassword,
				Client: "mysql -uadmin -p" + keywords.DefaultPassword + " -h127.0.0.1 -P6032"},
		}
	case kw == "percona-orchestrator":
		return []Endpoint{{Name: "Orchestrator", Port: 3000, Scheme: "http"}}
	case kw == "haproxy-galera":
		return []Endpoint{
			{Name: "HAProxy to Galera", Port: 3306, Note: "logins of the Galera nodes"},
			{Name: "HAProxy stats", Port: 8404, Scheme: "http", Path: "/stats"},
		}
	case kw == "haproxy-pg" || kw == "haproxy-patroni":
		return []Endpoint{
			{Name: "HAProxy to the primary", Port: 5432, Note: "logins of the PostgreSQL nodes"},
			{Name: "HAProxy to the replicas", Port: 5433, Note: "logins of the PostgreSQL nodes"},
		}
	case kw == "pgbouncer":
		return []Endpoint{{Name: "PgBouncer", Port: 6432, User: "postgres", Password: pass}}
	case kw == "patroni":
		return []Endpoint{{Name: "Patroni REST API", Port: 8008, Scheme: "http", Client: "patronictl list"}}
	case kw == "coroot-server":
		return []Endpoint{{Name: "Coroot web UI", Port: 8080, Scheme: "http", User: "admin", Password: corootPassword}}
	case kw == "ldap":
		return []Endpoint{{Name: "LDAP", Port: 389, User: "cn=ldapadm," + ldapBase, Password: pass,
			Note: "users dba, perconaro and postgres with the same password"}}
	case kw == "ldap-master":
		// PSMDB takes LDAP logins in $external through saslauthd (PLAIN);
		// dba stays a local SCRAM user. The password is the ldap server's.
		for _, o := range n.Components {
			if isMongo(o.Keyword) && c.Has("native") {
				return []Endpoint{{Name: "MongoDB with LDAP", Port: 27017, User: "dba", Password: keywords.DefaultMongoPassword,
					Client: "mongosh -u dba -p " + keywords.DefaultMongoPassword + " --authenticationDatabase '$external' --authenticationMechanism PLAIN",
					Note:   "native LDAP, roles from LDAP groups: dbas (dba) is root, developers (perconaro) reads database percona"}}
			}
			if isMongo(o.Keyword) {
				return []Endpoint{{Name: "MongoDB with LDAP", Port: 27017, User: "perconaro", Password: keywords.DefaultMongoPassword,
					Client: "mongosh -u perconaro -p " + keywords.DefaultMongoPassword + " --authenticationDatabase '$external' --authenticationMechanism PLAIN",
					Note:   "read on database percona, checked against the LDAP server by saslauthd"}}
			}
		}
		return nil
	case kw == "kerberos":
		return []Endpoint{{Name: "Kerberos KDC", Port: 88, User: "Administrator", Password: pass,
			Note: "realm EXAMPLE.NET; users dbauser01..03 and devuser01..03, password " + keywords.DefaultPassword + ""}}
	case kw == "nfs-server":
		return []Endpoint{{Name: "NFS", Port: 2049, Note: "export /srv/nfs"}}
	case kw == "percona-backup-mongodb":
		return []Endpoint{{Name: "PBM", Client: "pbm status", Note: storageNote(c)}}
	case kw == "pgbackrest":
		return []Endpoint{{Name: "pgBackRest", Client: "runuser -u postgres -- pgbackrest --stanza=db info", Note: storageNote(c)}}
	case kw == "barman":
		return []Endpoint{{Name: "Barman", Client: "runuser -u barman -- barman list-backups all"}}
	case kw == "repmgr":
		// PGDG installs repmgr next to PostgreSQL on EL, on the PATH on Debian.
		bin, conf := "repmgr", "/etc/repmgr.conf"
		if pg := componentOf(n, isPostgres); pg != nil && strings.HasPrefix(n.OS, "el") {
			bin, conf = "/usr/pgsql-"+pgMajor(pg)+"/bin/repmgr", "/etc/repmgr/"+pgMajor(pg)+"/repmgr.conf"
		}
		return []Endpoint{{Name: "repmgr", Client: "runuser -u postgres -- " + bin + " -f " + conf + " cluster show",
			User: "repmgr", Password: pgPassword(nil)}}
	}
	return nil
}

func storageNote(c *plan.Component) string {
	if s := c.Get("s3"); s != "" {
		node, bucket, _ := strings.Cut(s, "/")
		if bucket == "" {
			return "MinIO on " + node + ", its default bucket"
		}
		return "MinIO bucket " + bucket + " on " + node
	}
	if r := c.Get("repo"); r != "" {
		return "repository " + r
	}
	return ""
}
