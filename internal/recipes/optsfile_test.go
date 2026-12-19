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
