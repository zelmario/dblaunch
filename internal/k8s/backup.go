package k8s

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/plan"
)

// MinIO on Kubernetes keeps anydbver's keys and default bucket, so backup
// settings users copied from anydbver work unchanged.
const (
	MinIOAccess  = "REPLACE-WITH-AWS-ACCESS-KEY"
	MinIOSecret  = "REPLACE-WITH-AWS-SECRET-KEY"
	MinIOBucket  = "operator-testing"
	minioService = "minio-service.default.svc.cluster.local"
)

// S3Target is where an operator sends its backups: the k8s-minio of the
// node, or an external S3 URL given with s3=.
type S3Target struct {
	Scheme   string // https or http
	Host     string // host name, no port
	Port     int
	Access   string
	Secret   string
	Bucket   string
	Region   string
	MinIO    bool   // the in-cluster MinIO: dbLaunch creates the bucket
	RepoPath string // pgBackRest repo1-path; empty for the default
}

// Endpoint is the URL operators take: scheme://host:port.
func (t S3Target) Endpoint() string {
	return fmt.Sprintf("%s://%s:%d", t.Scheme, t.Host, t.Port)
}

// StorageName is the name of the backup storage in PXC and PSMDB CRs, the
// same as anydbver's.
func (t S3Target) StorageName() string {
	if t.MinIO {
		return "minio"
	}
	return "s3"
}

// MinIOTLS reports whether k8s-minio serves TLS: unless certs=none, as in
// anydbver (self-signed is the default).
func MinIOTLS(minio *plan.Component) bool {
	return minio != nil && minio.Get("certs") != "none"
}

// TargetFor returns the backup target of an operator component: s3=URL
// first, else the node's k8s-minio, else nil. bucket= overrides the
// bucket of either.
func TargetFor(c, minio *plan.Component) (*S3Target, error) {
	var t S3Target
	switch {
	case c.Get("s3") != "":
		u, err := url.Parse(c.Get("s3"))
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, fmt.Errorf("s3=%s: want https://KEY:SECRET@host[:port]/bucket", c.Get("s3"))
		}
		t.Scheme, t.Host = u.Scheme, u.Hostname()
		t.Port = 443
		if u.Scheme == "http" {
			t.Port = 80
		}
		if p := u.Port(); p != "" {
			t.Port, _ = strconv.Atoi(p)
		}
		t.Access = u.User.Username()
		t.Secret, _ = u.User.Password()
		t.Bucket = strings.Trim(u.Path, "/")
		if t.Access == "" || t.Secret == "" || t.Bucket == "" {
			return nil, fmt.Errorf("s3=%s: want https://KEY:SECRET@host[:port]/bucket", c.Get("s3"))
		}
	case minio != nil:
		t = S3Target{Scheme: "http", Host: minioService, Port: 9000, Access: MinIOAccess, Secret: MinIOSecret,
			Bucket: MinIOBucket, MinIO: true}
		if MinIOTLS(minio) {
			t.Scheme, t.Port = "https", 443
		}
	default:
		if c.Get("bucket") != "" {
			return nil, fmt.Errorf("bucket=%s needs k8s-minio on the node or s3=", c.Get("bucket"))
		}
		return nil, nil
	}
	if b := c.Get("bucket"); b != "" {
		t.Bucket = b
	}
	t.Region = c.Get("region")
	if t.Region == "" {
		t.Region = "us-east-1"
	}
	return &t, nil
}

// pgRepoPath is the pgBackRest repository path of a PostgreSQL cluster in
// a shared bucket. A standby reads its primary's path.
func PGRepoPath(ns, cluster string) string { return "/pgbackrest/" + ns + "/" + cluster + "/repo1" }

// s3Secret is the Secret of AWS keys PXC and PSMDB read.
func s3Secret(name string, t *S3Target) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata":   map[string]any{"name": name},
		"stringData": map[string]any{"AWS_ACCESS_KEY_ID": t.Access, "AWS_SECRET_ACCESS_KEY": t.Secret}}
}

// pgbackrestSecret is the Secret of s3.conf the PostgreSQL operators read.
func pgbackrestSecret(name string, t *S3Target) map[string]any {
	conf := fmt.Sprintf("[global]\nrepo1-s3-key=%s\nrepo1-s3-key-secret=%s\n", t.Access, t.Secret)
	return map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{"name": name}, "stringData": map[string]any{"s3.conf": conf}}
}

// pgS3Repo returns the repo1 entry, the global settings and the secret of
// a pgBackRest repository on t.
func pgS3Repo(cluster string, t *S3Target) (repo map[string]any, global map[string]any, sec map[string]any, err error) {
	if t.Scheme != "https" {
		return nil, nil, nil, fmt.Errorf("pgBackRest talks to S3 over https only: %s", t.Endpoint())
	}
	repo = map[string]any{"name": "repo1", "s3": map[string]any{"bucket": t.Bucket, "endpoint": t.Host, "region": t.Region}}
	// start-fast: the first full backup (and a standby that waits for it)
	// does not wait up to checkpoint_timeout for a checkpoint.
	global = map[string]any{"repo1-storage-verify-tls": "n", "repo1-s3-uri-style": "path", "start-fast": "y"}
	if t.Port != 443 {
		global["repo1-storage-port"] = strconv.Itoa(t.Port)
	}
	if t.RepoPath != "" {
		global["repo1-path"] = t.RepoPath
	}
	return repo, global, pgbackrestSecret(cluster+"-pgbackrest-secrets", t), nil
}

// applyPGBackups points a pgBackRest spec (Percona or Crunchy) at t.
func applyPGBackups(cluster string, pgbr map[string]any, t *S3Target) (map[string]any, error) {
	repo, global, sec, err := pgS3Repo(cluster, t)
	if err != nil {
		return nil, err
	}
	if repos, ok := pgbr["repos"].([]any); ok && len(repos) > 0 {
		if old, ok := repos[0].(map[string]any); ok {
			if s, ok := old["schedules"]; ok {
				repo["schedules"] = s
			}
		}
	}
	pgbr["repos"] = []any{repo}
	g := path(pgbr, "global")
	for k, v := range global {
		g[k] = v
	}
	pgbr["configuration"] = []any{map[string]any{"secret": map[string]any{"name": cluster + "-pgbackrest-secrets"}}}
	return sec, nil
}

// applyBackups wires a Percona CR to t and returns the extra objects to
// apply with it.
func applyBackups(c *plan.Component, cr map[string]any, t *S3Target) ([]map[string]any, error) {
	if t == nil {
		return nil, nil
	}
	name := ClusterNameOf(c)
	spec := path(cr, "spec")
	switch c.Keyword {
	case "percona-postgresql-operator":
		sec, err := applyPGBackups(name, path(spec, "backups", "pgbackrest"), t)
		if err != nil {
			return nil, err
		}
		return []map[string]any{sec}, nil
	case "percona-xtradb-cluster-operator":
		secName := name + "-backup-s3"
		path(spec, "backup", "storages")[t.StorageName()] = map[string]any{
			"type": "s3", "verifyTLS": false,
			"s3": map[string]any{"bucket": t.Bucket, "region": t.Region, "credentialsSecret": secName, "endpointUrl": t.Endpoint()},
		}
		return []map[string]any{s3Secret(secName, t)}, nil
	case "percona-server-mongodb-operator":
		secName := name + "-backup-s3"
		b := path(spec, "backup")
		b["enabled"] = true
		path(b, "storages")[t.StorageName()] = map[string]any{
			"type": "s3",
			"s3": map[string]any{"bucket": t.Bucket, "region": t.Region, "credentialsSecret": secName, "endpointUrl": t.Endpoint(),
				"insecureSkipTLSVerify": true, "prefix": "psmdb-" + Namespace(c) + "-" + name},
		}
		path(b, "pitr")["enabled"] = true
		return []map[string]any{s3Secret(secName, t)}, nil
	case "percona-server-mysql-operator":
		return nil, fmt.Errorf("k8s-ps: backups to S3 are not wired by the operator bundle; drop s3= and bucket=")
	}
	return nil, nil
}

// applyObjects applies objects in a namespace.
func applyObjects(ctx context.Context, kc, ns string, objs []map[string]any) error {
	for _, o := range objs {
		b, _ := json.Marshal(o)
		if _, err := KubectlIn(ctx, kc, string(b), "apply", "-n", ns, "-f", "-"); err != nil {
			return err
		}
	}
	return nil
}

// mc runs a MinIO client command in the MinIO pod against the local
// server.
func mc(ctx context.Context, kc string, tls bool, cmd string) (string, error) {
	pod, err := podBy(ctx, kc, "default", "app=minio")
	if err != nil {
		return "", err
	}
	scheme, flag := "http", ""
	if tls {
		scheme, flag = "https", " --insecure"
	}
	return Kubectl(ctx, kc, "-n", "default", "exec", pod, "--", "sh", "-c",
		"mc"+flag+" alias set local "+scheme+"://127.0.0.1:9000 \"$MINIO_ROOT_USER\" \"$MINIO_ROOT_PASSWORD\" >/dev/null && mc"+flag+" "+cmd)
}

func minioTLSInPod(ctx context.Context, kc string) bool {
	out, err := Kubectl(ctx, kc, "-n", "default", "get", "deployment", "minio", "-o", "jsonpath={.metadata.annotations.dblaunch/tls}")
	return err == nil && strings.TrimSpace(out) == "true"
}

// ensureBucket creates t's bucket on the in-cluster MinIO.
func ensureBucket(ctx context.Context, kc string, t *S3Target) error {
	if t == nil || !t.MinIO {
		return nil
	}
	_, err := mc(ctx, kc, t.Scheme == "https", "mb --ignore-existing local/"+t.Bucket+" >/dev/null")
	return err
}

// MinIOObjects counts the objects under bucket/prefix on the in-cluster
// MinIO.
func MinIOObjects(ctx context.Context, kc string, t *S3Target, prefix string) (int, error) {
	out, err := mc(ctx, kc, t.Scheme == "https", "ls --recursive local/"+t.Bucket+"/"+strings.TrimPrefix(prefix, "/")+" | wc -l")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(lastLine(out)))
}

// minioCert makes a self-signed certificate for the MinIO service.
func minioCert() (certPEM, keyPEM string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "minio-service", Organization: []string{"dbLaunch"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(5, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:         true, BasicConstraintsValid: true,
		DNSNames:    []string{"minio-service", "minio-service.default", "minio-service.default.svc", minioService, "localhost"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return "", "", err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})), nil
}

// BackupCheck takes a backup through the operator and, on the in-cluster
// MinIO, finds its files in the bucket.
func BackupCheck(ctx context.Context, kc string, c *plan.Component, t *S3Target) error {
	ns, name := Namespace(c), ClusterNameOf(c)
	bname := fmt.Sprintf("dblaunch-verify-%d", time.Now().Unix())
	var obj map[string]any
	var resource, okState, prefix string
	switch c.Keyword {
	case "percona-xtradb-cluster-operator":
		obj = map[string]any{"apiVersion": "pxc.percona.com/v1", "kind": "PerconaXtraDBClusterBackup",
			"metadata": map[string]any{"name": bname}, "spec": map[string]any{"pxcCluster": name, "storageName": t.StorageName()}}
		resource, okState, prefix = "perconaxtradbclusterbackup", "Succeeded", ""
	case "percona-server-mongodb-operator":
		obj = map[string]any{"apiVersion": "psmdb.percona.com/v1", "kind": "PerconaServerMongoDBBackup",
			"metadata": map[string]any{"name": bname}, "spec": map[string]any{"clusterName": name, "storageName": t.StorageName()}}
		resource, okState, prefix = "perconaservermongodbbackup", "ready", "psmdb-"+ns+"-"+name
	case "percona-postgresql-operator":
		obj = map[string]any{"apiVersion": "pgv2.percona.com/v2", "kind": "PerconaPGBackup",
			"metadata": map[string]any{"name": bname}, "spec": map[string]any{"pgCluster": name, "repoName": "repo1"}}
		resource, okState, prefix = "perconapgbackup", "Succeeded", strings.TrimPrefix(t.RepoPath, "/")+"/backup"
	case "crunchy-postgres-operator":
		// Crunchy takes a full backup when the repository is created.
		if err := WaitInitialBackup(ctx, kc, c, 10*time.Minute); err != nil {
			return err
		}
		return objectsIn(ctx, kc, t, strings.TrimPrefix(t.RepoPath, "/")+"/backup")
	default:
		return nil
	}
	b, _ := json.Marshal(obj)
	if _, err := KubectlIn(ctx, kc, string(b), "apply", "-n", ns, "-f", "-"); err != nil {
		return err
	}
	// The first backup pulls the backup image: 5m53s for
	// percona-xtrabackup on a loaded laptop, and the backup ended at 599 s.
	if err := waitUntil(ctx, 25*time.Minute, 3*time.Second, func(ctx context.Context) (bool, string, error) {
		out, err := Kubectl(ctx, kc, "-n", ns, "get", resource, bname, "-o", "jsonpath={.status.state}")
		if err != nil {
			return false, "", err
		}
		st := strings.TrimSpace(out)
		switch strings.ToLower(st) {
		case strings.ToLower(okState):
			return true, "", nil
		case "failed", "error":
			return false, "", stop(fmt.Errorf("backup %s in %s: %s", bname, ns, st))
		}
		return false, fmt.Sprintf("backup %s: %q", bname, st), nil
	}); err != nil {
		return err
	}
	return objectsIn(ctx, kc, t, prefix)
}

func objectsIn(ctx context.Context, kc string, t *S3Target, prefix string) error {
	if !t.MinIO {
		return nil
	}
	n, err := MinIOObjects(ctx, kc, t, prefix)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no files under %s/%s on MinIO", t.Bucket, prefix)
	}
	return nil
}

// WaitInitialBackup waits for the full backup the PostgreSQL operators
// take when a cluster's repository is created. A standby restores from it.
func WaitInitialBackup(ctx context.Context, kc string, c *plan.Component, timeout time.Duration) error {
	ns, name := Namespace(c), ClusterNameOf(c)
	sel := "postgres-operator.crunchydata.com/cluster=" + name + ",postgres-operator.crunchydata.com/pgbackrest-backup=replica-create"
	return waitUntil(ctx, timeout, 3*time.Second, func(ctx context.Context) (bool, string, error) {
		out, err := Kubectl(ctx, kc, "-n", ns, "get", "job", "-l", sel, "-o", "jsonpath={.items[*].status.succeeded}")
		if err != nil {
			return false, "", err
		}
		if strings.Contains(out, "1") {
			return true, "", nil
		}
		if a := Activity(ctx, kc, ns); a != "" {
			engine.Report(ctx, "initial backup: "+a)
		}
		return false, "the initial backup of " + name + " in " + ns + " has not finished", nil
	})
}

// psql runs SQL as postgres in a pod of a PostgreSQL operator cluster.
func pgExec(ctx context.Context, kc, ns, pod, sql string) (string, error) {
	return Kubectl(ctx, kc, "-n", ns, "exec", pod, "-c", "database", "--", "psql", "-tAc", sql)
}

// StandbyCheck proves a standby replays its primary's WAL from the shared
// repository: a row written on the primary shows up on the standby.
func StandbyCheck(ctx context.Context, kc string, primary, standby *plan.Component) error {
	pns, pname := Namespace(primary), ClusterNameOf(primary)
	sns, sname := Namespace(standby), ClusterNameOf(standby)
	ppod, err := podBy(ctx, kc, pns, "postgres-operator.crunchydata.com/cluster="+pname+",postgres-operator.crunchydata.com/role in (master,primary)")
	if err != nil {
		return err
	}
	token := strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := pgExec(ctx, kc, pns, ppod, "CREATE TABLE IF NOT EXISTS dblaunch_standby (v text); INSERT INTO dblaunch_standby VALUES ('"+token+"'); SELECT pg_switch_wal();"); err != nil {
		return err
	}
	spod, err := podBy(ctx, kc, sns, "postgres-operator.crunchydata.com/cluster="+sname+",postgres-operator.crunchydata.com/data=postgres")
	if err != nil {
		return err
	}
	return waitUntil(ctx, 3*time.Minute, 3*time.Second, func(ctx context.Context) (bool, string, error) {
		out, err := pgExec(ctx, kc, sns, spod, "SELECT pg_is_in_recovery()::text || ':' || count(*) FROM dblaunch_standby WHERE v = '"+token+"'")
		if err != nil {
			return false, "", err
		}
		got := strings.TrimSpace(lastLine(out))
		if got == "true:1" {
			return true, "", nil
		}
		return false, fmt.Sprintf("standby %s in %s answered %q", sname, sns, got), nil
	})
}
