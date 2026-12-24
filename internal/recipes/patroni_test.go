package recipes

import (
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/plan"
	"gopkg.in/yaml.v3"
)

// wal=logical and opts-file reach patroni.yml: 0.3.8 ignored both.
func TestPatroniConfigLogicalAndOpts(t *testing.T) {
	n := &plan.Node{Name: "node0"}
	pg := &plan.Component{Keyword: "postgresql", Spec: "17", Options: map[string]string{"password": "secret"}}
	c := &plan.Component{Keyword: "patroni", Options: map[string]string{"cluster": "cluster1"}}
	conf := patroniConfig(n, pg, c, "cluster1", []string{"node0"}, "true", true, []string{`max_connections: "333"`}, nil)
	conf = strings.NewReplacer("DBLAUNCH_DATA", "/d", "DBLAUNCH_BIN", "/b").Replace(conf)
	var y struct {
		Bootstrap struct {
			DCS struct {
				PostgreSQL struct {
					Parameters map[string]any `yaml:"parameters"`
				} `yaml:"postgresql"`
			} `yaml:"dcs"`
		} `yaml:"bootstrap"`
		PostgreSQL struct {
			Parameters map[string]any `yaml:"parameters"`
		} `yaml:"postgresql"`
	}
	if err := yaml.Unmarshal([]byte(conf), &y); err != nil {
		t.Fatalf("%v\n%s", err, conf)
	}
	dcs := y.Bootstrap.DCS.PostgreSQL.Parameters
	if dcs["wal_level"] != "logical" || dcs["max_connections"] != "333" {
		t.Errorf("dcs parameters %v", dcs)
	}
	if y.PostgreSQL.Parameters["max_connections"] != "333" {
		t.Errorf("local parameters %v", y.PostgreSQL.Parameters)
	}
	conf = patroniConfig(n, pg, c, "cluster1", []string{"node0"}, "true", false, nil, nil)
	if !strings.Contains(conf, "wal_level: replica") {
		t.Error("wal_level is not replica without wal=logical")
	}
}
