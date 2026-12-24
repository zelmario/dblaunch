package recipes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/plan"
	"gopkg.in/yaml.v3"
)

func TestWithOptsFileCnf(t *testing.T) {
	f := filepath.Join(t.TempDir(), "x.cnf")
	if err := os.WriteFile(f, []byte("max_connections=333"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &plan.Component{Keyword: "percona-server", Options: map[string]string{"opts-file": f}}
	script := "cat > \"$f\" <<'DBLAUNCH_CNF'\n[mysqld]\nserver_id=1\nDBLAUNCH_CNF\nsystemctl start mysqld\n"
	got, err := withOptsFileCnf(script, c)
	if err != nil {
		t.Fatal(err)
	}
	want := "[mysqld]\nserver_id=1\n# opts-file " + f + "\nmax_connections=333\nDBLAUNCH_CNF\nsystemctl start mysqld\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("got\n%s", got)
	}
	none := &plan.Component{Keyword: "percona-server", Options: map[string]string{}}
	if got, _ := withOptsFileCnf(script, none); got != script {
		t.Error("script changed without opts-file")
	}
}

func TestMergeMongoYAML(t *testing.T) {
	base := "net:\n  port: 27017\n  bindIp: 0.0.0.0\nstorage:\n  dbPath: /x\n"
	extra := "net:\n  maxIncomingConnections: 100\noperationProfiling:\n  slowOpThresholdMs: 5\nstorage:\n  dbPath: /y\n"
	out, err := mergeMongoYAML(base, extra)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]map[string]any
	if err := yaml.Unmarshal([]byte(out), &m); err != nil {
		t.Fatal(err)
	}
	if m["net"]["port"] != 27017 || m["net"]["maxIncomingConnections"] != 100 || m["storage"]["dbPath"] != "/y" ||
		m["operationProfiling"]["slowOpThresholdMs"] != 5 {
		t.Errorf("merged:\n%s", out)
	}
	if _, err := mergeMongoYAML(base, "net: [unclosed"); err == nil {
		t.Error("bad YAML accepted")
	}
}

func TestPgTDESetupRestart(t *testing.T) {
	c := &plan.Component{Keyword: "percona-postgresql", Spec: "17", Options: map[string]string{"tde": "", "tde-wal": "true"}}
	s := pgTDESetup(c, "RESTART-HERE")
	sqlEnd := strings.LastIndex(s, "DBLAUNCH_SQL\n")
	if i := strings.Index(s, "RESTART-HERE"); i < sqlEnd {
		t.Errorf("the restart runs inside the SQL:\n%s", s)
	}
}

func TestPgOptsParameters(t *testing.T) {
	f := filepath.Join(t.TempDir(), "pg.conf")
	conf := "# tuning\nmax_connections = 333\nwork_mem='64MB' # per sort\nlog_line_prefix = '%m [%p] '\nshared_buffers 256MB\nmax_connections = 444\n"
	if err := os.WriteFile(f, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &plan.Component{Keyword: "postgresql", Options: map[string]string{"opts-file": f}}
	params, order, err := pgOptsParameters(c)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"max_connections": "444", "work_mem": "64MB", "log_line_prefix": "%m [%p] ", "shared_buffers": "256MB"}
	for k, v := range want {
		if params[k] != v {
			t.Errorf("%s = %q, want %q", k, params[k], v)
		}
	}
	if strings.Join(order, ",") != "max_connections,work_mem,log_line_prefix,shared_buffers" {
		t.Errorf("order %v", order)
	}
	script, err := pgOptsFileScript(c)
	if err != nil || !strings.Contains(script, "max_connections = 444") || !strings.Contains(script, pgOptsPath) {
		t.Errorf("script %q, %v", script, err)
	}
	bad := filepath.Join(t.TempDir(), "bad.conf")
	os.WriteFile(bad, []byte("justaword\n"), 0o644)
	if _, _, err := pgOptsParameters(&plan.Component{Keyword: "postgresql", Options: map[string]string{"opts-file": bad}}); err == nil {
		t.Error("a line without a value was accepted")
	}
}

// Every PostgreSQL configure script includes the opts-file last, so a
// replica on EL, whose postgresql.conf is its source's, still reads its own.
func TestPgConfIncludesOptsFile(t *testing.T) {
	c := &plan.Component{Keyword: "postgresql", Spec: "17", Options: map[string]string{}}
	s := pgConfigureScript(c, "postgres", "secret", true, true)
	i, j := strings.Index(s, "wal_level = logical"), strings.Index(s, "include_if_exists = '"+pgOptsPath+"'")
	if i < 0 || j < i {
		t.Errorf("include not after dbLaunch's settings:\n%s", s)
	}
}
