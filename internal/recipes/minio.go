package recipes

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// MinIO from its image (minio:docker-image), or on an OS node from
// pgsty's release binaries under systemd. Both have anydbver's keys,
// bucket and port: S3 on 9000 with TLS unless certs=none, console on 9090.
// (anydbver's OS MinIO listens on 9443 with other keys, so s3= cannot
// reach it.)
// The certificate is made by dblaunch itself, for the node name, the
// container name and localhost, so clients on other nodes trust it with
// one CA file and no extra container.
func init() {
	registerFast("minio", FastRecipe{Image: "pgsty/minio", Run: minioFastRun, Steps: minioFastSteps, Checks: minioChecks})
	register("minio", Recipe{Image: minioImage, Steps: minioOSSteps, Checks: minioChecks})
}

// minioRelease is the MinIO build on OS nodes: pgsty's maintained fork,
// the release its pgsty/minio image runs.
const minioRelease = "RELEASE.2026-08-04T00-00-00Z"

// minioImage installs the minio and mc binaries. MinIO has no OS packages.
func minioImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	stamp := strings.NewReplacer("RELEASE.", "", "-", "", "T", "", "Z", "").Replace(minioRelease) + ".0.0"
	return images.Install{Post: []string{fmt.Sprintf(`a=$(uname -m); case "$a" in x86_64) a=amd64;; aarch64) a=arm64;; esac; `+
		`curl -fsSL https://github.com/pgsty/silo/releases/download/%[1]s/minio_%[2]s_linux_$a.tar.gz | tar xz -C /usr/local/bin minio && `+
		`curl -fsSL https://github.com/pgsty/mc/releases/download/%[1]s/mcli_%[2]s_linux_$a.tar.gz | tar xz -C /usr/local/bin mcli && `+
		`mv /usr/local/bin/mcli /usr/local/bin/mc && chmod 755 /usr/local/bin/minio /usr/local/bin/mc`, minioRelease, stamp)}}, nil
}

// minioOSSteps runs MinIO under systemd with the same keys, bucket, ports
// and TLS as the image, so s3=nodeN works with either.
func minioOSSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "configure"), Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			certs := ""
			script := "if ! systemctl is-active --quiet minio; then\n"
			if minioTLS(c) {
				ca, cert, key, err := minioCert([]string{n.Name, x.Scope.Container(n.Name), "localhost", "127.0.0.1"})
				if err != nil {
					return fmt.Errorf("minio certificate: %w", err)
				}
				script += fmt.Sprintf(`mkdir -p /root/.minio/certs/CAs
printf '%%s' %s > /root/.minio/certs/public.crt
printf '%%s' %s > /root/.minio/certs/private.key
printf '%%s' %s > /root/.minio/certs/CAs/dblaunch-ca.crt
chmod 600 /root/.minio/certs/private.key
`, shellQuote(cert), shellQuote(key), shellQuote(ca))
				certs = " --certs-dir /root/.minio/certs"
			}
			script += fmt.Sprintf(`mkdir -p /var/lib/minio
printf 'MINIO_ROOT_USER=%%s\nMINIO_ROOT_PASSWORD=%%s\n' %[1]s %[2]s > /etc/dblaunch-minio.env
chmod 600 /etc/dblaunch-minio.env
cat > /etc/systemd/system/minio.service <<'DBLAUNCH_UNIT'
[Unit]
Description=MinIO (dblaunch)
After=network-online.target
[Service]
EnvironmentFile=/etc/dblaunch-minio.env
ExecStart=/usr/local/bin/minio server /var/lib/minio --address :9000 --console-address :9090%[3]s
Restart=on-failure
LimitNOFILE=65536
[Install]
WantedBy=multi-user.target
DBLAUNCH_UNIT
systemctl daemon-reload
systemctl enable --now minio >/dev/null 2>&1 || { journalctl -u minio --no-pager | tail -15; exit 1; }
fi
`, shellQuote(c.Get("access-key")), shellQuote(c.Get("secret-key")), certs)
			_, err := x.Exec(ctx, n.Name, script+minioBucketScript(c))
			return err
		},
	})
}

// minioBucketScript waits for MinIO and creates the bucket.
func minioBucketScript(c *plan.Component) string {
	return fmt.Sprintf(`ok=0
for i in $(seq 1 600); do mc --insecure alias set local %[1]s %[2]s %[3]s >/dev/null 2>&1 && { ok=1; break; }; sleep 0.1; done
[ $ok = 1 ] || { echo "MinIO did not answer on 9000"; exit 1; }
mc --insecure mb --ignore-existing local/%[4]s >/dev/null
`, minioURL(c), shellQuote(c.Get("access-key")), shellQuote(c.Get("secret-key")), c.Get("bucket"))
}

func minioTLS(c *plan.Component) bool { return c.Get("certs") != "none" }

// minioCert returns a CA, and a server certificate signed by it, as PEM.
// Keys are generated per deploy.
func minioCert(names []string) (caPEM, certPEM, keyPEM string, err error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	now := time.Now().Add(-time.Hour)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "dblaunch test CA"},
		NotBefore: now, NotAfter: now.AddDate(10, 0, 0), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return "", "", "", err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: now, NotAfter: now.AddDate(10, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			leaf.IPAddresses = append(leaf.IPAddresses, ip)
		} else {
			leaf.DNSNames = append(leaf.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		return "", "", "", err
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", "", "", err
	}
	enc := func(t string, b []byte) string { return string(pem.EncodeToMemory(&pem.Block{Type: t, Bytes: b})) }
	return enc("CERTIFICATE", caDER), enc("CERTIFICATE", der), enc("EC PRIVATE KEY", kder), nil
}

func minioFastRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	env = []string{"MINIO_ROOT_USER=" + c.Get("access-key"), "MINIO_ROOT_PASSWORD=" + c.Get("secret-key")}
	if p := c.Get("admin-port"); p != "" {
		args = append(args, "-p", p)
	}
	if p := c.Get("port"); p != "" {
		// port=19000 publishes the S3 API on that host port.
		if !strings.Contains(p, ":") {
			p += ":9000"
		}
		args = append(args, "-p", p)
	}
	server := "minio server /data --console-address :9090 --address :9000"
	script := "set -e\n"
	if minioTLS(c) {
		ca, cert, key, err := minioCert([]string{n.Name, x.Scope.Container(n.Name), "localhost", "127.0.0.1"})
		if err != nil {
			// Start without TLS: the configure step reports the cause.
			script += "echo " + shellQuote("certificate: "+err.Error()) + " > /tmp/dblaunch-cert-error\n"
		} else {
			script += fmt.Sprintf(`mkdir -p /root/.minio/certs/CAs
printf '%%s' %s > /root/.minio/certs/public.crt
printf '%%s' %s > /root/.minio/certs/private.key
printf '%%s' %s > /root/.minio/certs/CAs/dblaunch-ca.crt
`, shellQuote(cert), shellQuote(key), shellQuote(ca))
			server += " --certs-dir /root/.minio/certs"
		}
	}
	script += "exec " + server + " \"$@\"\n"
	return env, append(args, "--entrypoint", "/bin/sh"), []string{"-c", script}
}

func minioURL(c *plan.Component) string {
	if minioTLS(c) {
		return "https://127.0.0.1:9000"
	}
	return "http://127.0.0.1:9000"
}

func minioFastSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "configure"), Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			script := "[ ! -f /tmp/dblaunch-cert-error ] || { cat /tmp/dblaunch-cert-error; exit 1; }\n" + minioBucketScript(c)
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

func minioChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	return []Check{{Name: "bucket " + c.Get("bucket") + " exists", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, fmt.Sprintf("mc --insecure alias set local %s %s %s >/dev/null && mc --insecure ls local/%s >/dev/null",
			minioURL(c), shellQuote(c.Get("access-key")), shellQuote(c.Get("secret-key")), c.Get("bucket")))
		return err
	}}}
}

// minioCA returns the CA certificate of a MinIO node, for clients.
func minioCA(ctx context.Context, x *Ctx, node string) (string, error) {
	return x.Exec(ctx, node, "cat /root/.minio/certs/CAs/dblaunch-ca.crt")
}

// minioTarget is what an s3= option points at.
type minioTarget struct {
	Node, Host, Bucket, Access, Secret string
	TLS                                bool
}

// parseS3 resolves s3=nodeN[/bucket] against the plan. As in anydbver,
// the keys come from the MinIO node.
func parseS3(x *Ctx, v string) (minioTarget, error) {
	nodeName, bucket, _ := strings.Cut(v, "/")
	n := x.Node(nodeName)
	m := componentOf(n, func(kw string) bool { return kw == "minio" })
	if m == nil {
		return minioTarget{}, fmt.Errorf("s3=%s: %s runs no minio", v, nodeName)
	}
	if bucket == "" {
		bucket = m.Get("bucket")
	}
	return minioTarget{Node: nodeName, Host: nodeName, Bucket: bucket,
		Access: m.Get("access-key"), Secret: m.Get("secret-key"), TLS: minioTLS(m)}, nil
}
