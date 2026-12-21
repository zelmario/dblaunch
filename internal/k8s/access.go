package k8s

import (
	"context"
	"strings"

	"github.com/zelmario/dblaunch/internal/plan"
)

// Login is one way into something running on a k3d cluster. Passwords the
// operators generate are read from their secrets, so a summary shows what
// the cluster really uses.
type Login struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Service   string `json:"service,omitempty"` // service:port inside the cluster
	User      string `json:"user,omitempty"`
	Password  string `json:"password,omitempty"`
	Client    string `json:"client,omitempty"` // run in `dblaunch shell`
}

// Access returns the logins of a Kubernetes component. A secret that
// cannot be read (the cluster is gone, the operator renamed it) leaves the
// password empty rather than failing the summary.
func Access(ctx context.Context, kc string, c *plan.Component) []Login {
	ns, name := Namespace(c), ClusterNameOf(c)
	exec := func(pod, container string, cmd ...string) string {
		return "kubectl -n " + ns + " exec -it " + pod + " -c " + container + " -- " + strings.Join(cmd, " ")
	}
	switch c.Keyword {
	case "percona-server-mongodb-operator":
		sec := secretsName(ctx, kc, c, "{.spec.secrets.users}")
		user, _ := secret(ctx, kc, ns, sec, "MONGODB_DATABASE_ADMIN_USER")
		pass, _ := secret(ctx, kc, ns, sec, "MONGODB_DATABASE_ADMIN_PASSWORD")
		pod, ctr, svc := name+"-rs0-0", "mongod", name+"-rs0:27017"
		if c.Get("shards") != "" && c.Get("shards") != "0" {
			pod, ctr, svc = name+"-mongos-0", "mongos", name+"-mongos:27017"
		}
		return []Login{{Name: "MongoDB", Namespace: ns, Service: svc, User: user, Password: pass,
			Client: exec(pod, ctr, "mongosh", "-u", shq(user), "-p", shq(pass), "--authenticationDatabase", "admin")}}
	case "percona-xtradb-cluster-operator":
		pass, _ := secret(ctx, kc, ns, secretsName(ctx, kc, c, "{.spec.secretsName}"), "root")
		proxy := name + "-haproxy:3306"
		if c.Has("proxysql") {
			proxy = name + "-proxysql:3306"
		}
		return []Login{{Name: "PXC", Namespace: ns, Service: proxy, User: "root", Password: pass,
			Client: exec(name+"-pxc-0", "pxc", "mysql", "-uroot", "-p"+shq(pass))}}
	case "percona-server-mysql-operator":
		pass, _ := secret(ctx, kc, ns, secretsName(ctx, kc, c, "{.spec.secretsName}"), "root")
		return []Login{{Name: "MySQL", Namespace: ns, Service: name + "-mysql-primary:3306", User: "root", Password: pass,
			Client: exec(name+"-mysql-0", "mysql", "mysql", "-uroot", "-p"+shq(pass))}}
	case "percona-postgresql-operator", "crunchy-postgres-operator", "cloudnative-pg-operator":
		l := Login{Name: "PostgreSQL", Namespace: ns}
		if c.Keyword == "cloudnative-pg-operator" {
			l.Service = name + "-rw:5432"
			l.User, _ = secret(ctx, kc, ns, name+"-app", "username")
			l.Password, _ = secret(ctx, kc, ns, name+"-app", "password")
		} else {
			l.Service = name + "-primary:5432"
			l.User, _ = secret(ctx, kc, ns, name+"-pguser-"+name, "user")
			l.Password, _ = secret(ctx, kc, ns, name+"-pguser-"+name, "password")
		}
		if pod, ctr, err := pgPod(ctx, kc, c); err == nil {
			l.Client = exec(pod, ctr, "psql")
		}
		return []Login{l}
	case "k8s-minio":
		svc := "https://minio-service:443"
		if !MinIOTLS(c) {
			svc = "http://minio-service:9000"
		}
		return []Login{{Name: "MinIO S3, bucket " + MinIOBucket, Namespace: "default", Service: svc,
			User: MinIOAccess, Password: MinIOSecret}}
	case "k8s-pmm":
		return []Login{{Name: "PMM", Namespace: "monitoring", Service: "monitoring-service:443", User: "admin", Password: PMMPassword}}
	}
	return nil
}

// shq quotes s for a POSIX shell. Operator passwords contain any character.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
