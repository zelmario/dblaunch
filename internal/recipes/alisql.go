package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// AliSQL, Alibaba's MySQL 8.0 branch, with its DuckDB storage engine.
// AliSQL publishes no package repository, only generic Linux tarballs as
// GitHub release assets, built for EL7, so the image unpacks one under /opt/alisql and
// adds a mysqld.service. From there it is configured like MySQL: the same
// my.cnf drop-in, root user, replication and checks. duckdb turns the
// engine on and makes new tables DuckDB tables; with master= the node is
// an analytical replica of an InnoDB source, set up as AliSQL's guide
// describes (wiki/duckdb/how-to-setup-duckdb-node-en.md).
func init() {
	register("alisql", Recipe{Image: alisqlImage, Steps: mysqlSteps, Checks: alisqlChecks})
}

const (
	alisqlHome = "/opt/alisql"
	duckdbTmp  = "/var/lib/mysql-duckdb-tmp"
)

func alisqlImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil || r.Repo.Kind != "tarball" || len(r.Packages) == 0 {
		return images.Install{}, fmt.Errorf("alisql: no tarball release resolved")
	}
	// Libraries the build links: OpenSSL 1.0 and ncurses 5, which EL7
	// ships and EL8 keeps in compat packages (the catalogue offers AliSQL
	// on those two only).
	pkgs := []string{"libaio", "numactl-libs"}
	if o.Name == "el7" {
		pkgs = append(pkgs, "openssl-libs", "ncurses-libs")
	} else {
		pkgs = append(pkgs, "compat-openssl10", "ncurses-compat-libs")
	}
	stage, err := alisqlStage(r.Version, r.Arch, r.Repo.BaseURL)
	if err != nil {
		return images.Install{}, err
	}
	post := []string{
		"ln -sf " + alisqlHome + "/bin/* /usr/local/bin/",
		"getent group mysql >/dev/null || groupadd -r mysql; " +
			"id mysql >/dev/null 2>&1 || useradd -r -g mysql -d /var/lib/mysql -s /bin/false mysql; " +
			"mkdir -p /etc/my.cnf.d /var/lib/mysql " + duckdbTmp + " && touch /var/log/mysqld.log && " +
			"chown mysql:mysql /var/lib/mysql /var/log/mysqld.log " + duckdbTmp,
		printfLine(alisqlBaseCnf, "/etc/my.cnf"),
		printfLine(alisqlUnit, "/etc/systemd/system/mysqld.service"),
		// Initialize the data directory in the image, as for MySQL, so a
		// deploy only starts the server; each node gets its own UUID.
		"mysqld --initialize-insecure --user=mysql && rm -f /var/lib/mysql/auto.cnf",
	}
	return images.Install{Packages: pkgs, Post: post, Stages: []images.Stage{stage}}, nil
}

// alisqlStage downloads and unpacks one release in its own image, built
// once per version and arch: node images on any OS and with any other
// component copy /opt/alisql from it. The debug symbols are stripped
// (bin is 3.1 GB unstripped), and the tests and static libraries dropped.
func alisqlStage(version, arch, url string) (images.Stage, error) {
	el8, ok := images.LookupOS("el8")
	if !ok {
		return images.Stage{}, fmt.Errorf("alisql: no el8 image to unpack the tarball")
	}
	df := fmt.Sprintf(`FROM %[1]s
RUN dnf -y -q install xz tar binutils && dnf clean all
RUN mkdir -p %[3]s && curl -fsSL --retry 3 %[2]s | xz -d | tar -x -C %[3]s --strip-components=1 && \
    rm -rf %[3]s/mysql-test %[3]s/lib/*.a %[3]s/lib/mysqlrouter && \
    (strip --strip-debug %[3]s/bin/* %[3]s/lib/*.so* %[3]s/lib/plugin/*.so 2>/dev/null || true)
FROM scratch
COPY --from=0 %[3]s %[3]s
`, el8.From, url, alisqlHome)
	return images.Stage{Tag: images.Tag("alisql", version+"-"+arch, df), Dockerfile: df, Paths: []string{alisqlHome}}, nil
}

// printfLine writes a file with one shell command on one line, as a
// Dockerfile RUN line needs. The text must hold no quote or percent sign.
func printfLine(text, path string) string {
	return "printf '" + strings.ReplaceAll(text, "\n", `\n`) + "' > " + path
}

// The socket is the build's default, so clients find it with --no-defaults.
const alisqlBaseCnf = `[mysqld]
basedir=/opt/alisql
datadir=/var/lib/mysql
socket=/tmp/mysql.sock
pid-file=/var/lib/mysql/mysqld.pid
log-error=/var/log/mysqld.log
user=mysql

[client]
socket=/tmp/mysql.sock

!includedir /etc/my.cnf.d
`

const alisqlUnit = `[Unit]
Description=AliSQL server
After=network.target

[Service]
User=mysql
Group=mysql
ExecStart=/opt/alisql/bin/mysqld --defaults-file=/etc/my.cnf
LimitNOFILE=65535
TimeoutStartSec=300
Restart=on-failure

[Install]
WantedBy=multi-user.target
`

// alisqlConfig adds the DuckDB settings to the MySQL configuration.
func alisqlConfig(c *plan.Component) string {
	if !c.Has("duckdb") {
		return ""
	}
	var b strings.Builder
	b.WriteString("duckdb_mode=ON\nforce_innodb_to_duckdb=ON\n")
	b.WriteString("duckdb_memory_limit=1073741824\nduckdb_temp_directory=" + duckdbTmp + "\n")
	if c.Get("master") != "" {
		// A DuckDB replica applies the source's transactions in batches,
		// which needs the single-threaded applier.
		b.WriteString("replica_parallel_workers=0\nduckdb_dml_in_batch=ON\n" +
			"duckdb_update_modified_column_only=ON\nduckdb_multi_trx_in_batch=ON\n" +
			"duckdb_multi_trx_timeout=5000\nduckdb_multi_trx_max_batch_length=268435456\n")
	}
	return b.String()
}

func alisqlChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	checks := mysqlChecks(x, n, c)
	if !c.Has("duckdb") || c.Get("start-db") == "0" {
		return checks
	}
	checks = append(checks, Check{Name: "the DuckDB engine is available", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "mysql -N -e \"SELECT 1 FROM information_schema.ENGINES WHERE ENGINE='DuckDB' AND SUPPORT IN ('YES','DEFAULT')\" | grep -q 1")
		return err
	}})
	if src := c.Get("master"); src != "" {
		checks = append(checks, Check{Name: "an InnoDB table on " + src + " is a DuckDB table on " + n.Name,
			Run: func(ctx context.Context) error { return duckdbVerifyReplica(ctx, x, src, n.Name) }})
	}
	return checks
}

// duckdbVerifyReplica writes rows to an InnoDB table on the source and
// reads them back on the replica, where the table must be a DuckDB table.
func duckdbVerifyReplica(ctx context.Context, x *Ctx, src, replica string) error {
	db := "dblaunch_duckdb_" + replica
	setup := fmt.Sprintf("mysql <<'DBLAUNCH_SQL'\nCREATE DATABASE IF NOT EXISTS %[1]s;\n"+
		"CREATE TABLE IF NOT EXISTS %[1]s.t (id INT PRIMARY KEY, v VARCHAR(20)) ENGINE=InnoDB;\n"+
		"REPLACE INTO %[1]s.t VALUES (1,'one'),(2,'two'),(3,'three');\nDBLAUNCH_SQL\n", db)
	if _, err := x.Exec(ctx, src, setup); err != nil {
		return err
	}
	q := fmt.Sprintf("mysql -N -e \"SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA='%[1]s' AND TABLE_NAME='t'; SELECT COUNT(*) FROM %[1]s.t\" 2>&1 || true", db)
	err := waitFor(ctx, 60*time.Second, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, q)
		if err != nil {
			return false, "", err
		}
		f := strings.Fields(out)
		return len(f) == 2 && strings.EqualFold(f[0], "DuckDB") && f[1] == "3", "replica answers " + strings.TrimSpace(out), nil
	})
	if _, derr := x.Exec(ctx, src, fmt.Sprintf("mysql -e 'DROP DATABASE IF EXISTS %s'", db)); err == nil {
		err = derr
	}
	return err
}
