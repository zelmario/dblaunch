package recipes

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/s3"
)

// sql=URL loads a SQL file into the server once it runs, as anydbver's
// sql= does: https://KEY:SECRET@host:port/bucket/file.sql for S3 or MinIO,
// or a plain http(s) URL. dbLaunch signs the S3 request on this machine
// (a presigned URL, valid for an hour), so the node fetches it with curl
// alone and the keys never reach the node. A .gz file is uncompressed.
// The load runs once: a playbook does not load the file again.

// sqlLoadSteps adds the load after the steps in deps.
func sqlLoadSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component, deps []string) {
	raw := c.Get("sql")
	if raw == "" {
		return
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "sql"), Node: n.Name, Deps: deps, Timeout: 30 * time.Minute,
		Run: func(ctx context.Context) error {
			u, err := s3.Presign("GET", raw, "us-east-1", time.Now(), time.Hour)
			if err != nil {
				return fmt.Errorf("sql=: %w", err)
			}
			_, err = x.Exec(ctx, n.Name, sqlLoadScript(c, u, raw))
			return err
		},
	})
}

func sqlLoadScript(c *plan.Component, signed, raw string) string {
	h := sha256.Sum256([]byte(raw))
	marker := fmt.Sprintf("/root/.dblaunch-sql-%x", h[:6])
	shown := s3.Redact(raw)
	load := "mysql < \"$f\""
	if isPostgres(c.Keyword) {
		load = pgEnv(pgMajor(c)) + "chmod 644 \"$f\"\npg $BIN/psql -X -q -v ON_ERROR_STOP=1 -h /var/run/postgresql -f \"$f\" >/dev/null"
	}
	unzip := ""
	if strings.HasSuffix(path.Base(shown), ".gz") {
		unzip = "gunzip -c \"$f\" > \"$f.sql\" && mv \"$f.sql\" \"$f\"\n"
	}
	return fmt.Sprintf(`[ -f %[1]s ] && exit 0
f=/tmp/dblaunch-sql-load
curl -fsSkL --retry 3 -o "$f" %[2]s || { echo "could not download %[3]s"; exit 1; }
%[4]s%[5]s
rm -f "$f"
touch %[1]s
`, marker, shellQuote(signed), shown, unzip, load)
}
