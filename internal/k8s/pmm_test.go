package k8s

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The PMM majors come from the keys each operator release's
// deploy/secrets.yaml names (excerpts of the real files).
func TestPMMMajors(t *testing.T) {
	cases := []struct {
		name, yaml string
		want       []int
	}{
		{"pxc 1.11.0", "  pmmserver: admin\n", []int{2}},
		{"pxc 1.17.0", "#  pmmserverkey: my_pmm_server_key\n", []int{2}},
		{"pxc 1.20.0", "#  pmmserverkey: my_pmm_server_key\n#  pmmservertoken: my_pmm_server_token\n", []int{2, 3}},
		{"psmdb 1.23.1", "  PMM_SERVER_API_KEY: apikey\n  #PMM_SERVER_USER: admin\n  #PMM_SERVER_TOKEN: token\n", []int{2, 3}},
		{"psmdb 1.24.0", "  PMM_SERVER_TOKEN: token\n", []int{3}},
		{"pg 2.6.0", "  PMM_SERVER_KEY: key\n", []int{2}},
		{"pg 3.1.0", "stringData:\n  PMM_SERVER_TOKEN: \"\"\n", []int{3}},
		{"ps 1.2.0", "  #pmmservertoken: my_pmm_server_token\n", []int{3}},
		{"none", "  root: root_password\n", nil},
	}
	for _, c := range cases {
		if got := pmmMajors(c.yaml); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPickPMMVersion(t *testing.T) {
	both := pmmMonitored{"pxc 1.20.0", []int{2, 3}}
	only3 := pmmMonitored{"pg 3.1.0", []int{3}}
	only2 := pmmMonitored{"pxc 1.17.0", []int{2}}
	cases := []struct {
		given string
		ops   []pmmMonitored
		want  string
		err   string
	}{
		{"", nil, DefaultPMM, ""},
		{"", []pmmMonitored{both}, DefaultPMM, ""},
		{"", []pmmMonitored{both, only3}, DefaultPMM3, ""},
		{"", []pmmMonitored{only2}, DefaultPMM, ""},
		{"", []pmmMonitored{only2, only3}, "", "share no PMM version"},
		{"3.12.0", []pmmMonitored{both}, "3.12.0", ""},
		{"2.42.0", []pmmMonitored{only3}, "", "pg 3.1.0 supports PMM 3 only, not PMM Server 2.42.0: use k8s-pmm:" + DefaultPMM3},
	}
	for _, c := range cases {
		got, err := pickPMMVersion(c.given, c.ops)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q %v: got %q, %v; want error %q", c.given, c.ops, got, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q %v: got %q, %v; want %q", c.given, c.ops, got, err, c.want)
		}
	}
}

func TestPMMClientImage(t *testing.T) {
	cases := []struct{ vendor, server, want string }{
		{"percona/pmm-client:3.8.0", "3.9.1", "percona/pmm-client:3.8.0"},
		{"docker.io/percona/pmm-client:3.9.1", "3.9.1", "docker.io/percona/pmm-client:3.9.1"},
		{"percona/pmm-client:3.9.1", "3.8.0", "percona/pmm-client:3.8.0"},
		{"percona/pmm-client:3.8.0", "2.42.0", "percona/pmm-client:2.42.0"},
		{"percona/pmm-client:2.44.1-1", "2.44.1", "percona/pmm-client:2.44.1-1"},
		{"percona/pmm-client:2.44.0", "2.42.0", "percona/pmm-client:2.42.0"},
		{"", "3.9.1", "percona/pmm-client:3.9.1"},
	}
	for _, c := range cases {
		if got := pmmClientImage(c.vendor, c.server); got != c.want {
			t.Errorf("%s with server %s: got %s, want %s", c.vendor, c.server, got, c.want)
		}
	}
}

func crJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// enablePMM turns the sidecar on, points it at k8s-pmm and picks a client
// of the server's major; the secret holds the credential each operator
// reads for that major.
func TestEnablePMMAndSecret(t *testing.T) {
	cases := []struct {
		keyword, server, cr string
		wantPMM             string
		wantSecret          string
		wantData            map[string]any
	}{
		{"percona-xtradb-cluster-operator", "2.42.0",
			`{"spec":{"pmm":{"enabled":false,"image":"percona/pmm-client:3.8.0","serverHost":"monitoring-service"}}}`,
			`{"enabled":true,"image":"percona/pmm-client:2.42.0","serverHost":"` + PMMHost + `","serverUser":"admin"}`,
			"db1-secrets", map[string]any{"pmmserver": "cred"}},
		{"percona-xtradb-cluster-operator", "3.9.1",
			`{"spec":{"secretsName":"my-secrets","pmm":{"enabled":false,"image":"percona/pmm-client:3.8.0","serverHost":"monitoring-service"}}}`,
			`{"enabled":true,"image":"percona/pmm-client:3.8.0","serverHost":"` + PMMHost + `"}`,
			"my-secrets", map[string]any{"pmmservertoken": "cred"}},
		{"percona-server-mongodb-operator", "2.42.0",
			`{"spec":{"secrets":{"users":"my-cluster-name-secrets"},"pmm":{"enabled":false,"image":"percona/pmm-client:3.9.1"}}}`,
			`{"enabled":true,"image":"percona/pmm-client:2.42.0","serverHost":"` + PMMHost + `"}`,
			"my-cluster-name-secrets", map[string]any{"PMM_SERVER_USER": "admin", "PMM_SERVER_PASSWORD": "cred"}},
		{"percona-server-mongodb-operator", "3.9.1",
			`{"spec":{"secrets":{"users":"my-cluster-name-secrets"},"pmm":{"enabled":false,"image":"percona/pmm-client:3.9.1"}}}`,
			`{"enabled":true,"image":"percona/pmm-client:3.9.1","serverHost":"` + PMMHost + `"}`,
			"my-cluster-name-secrets", map[string]any{"PMM_SERVER_TOKEN": "cred"}},
		{"percona-postgresql-operator", "3.9.1",
			`{"spec":{"pmm":{"enabled":false,"image":"docker.io/percona/pmm-client:3.9.1","secret":"cluster1-pmm-secret","serverHost":"monitoring-service"}}}`,
			`{"enabled":true,"image":"docker.io/percona/pmm-client:3.9.1","secret":"db1-pmm-secret","serverHost":"` + PMMHost + `"}`,
			"db1-pmm-secret", map[string]any{"PMM_SERVER_TOKEN": "cred"}},
		{"percona-postgresql-operator", "2.42.0",
			`{"spec":{}}`,
			`{"enabled":true,"image":"percona/pmm-client:2.42.0","secret":"db1-pmm-secret","serverHost":"` + PMMHost + `"}`,
			"db1-pmm-secret", map[string]any{"PMM_SERVER_KEY": "cred"}},
		{"percona-server-mysql-operator", "3.9.1",
			`{"spec":{"secretsName":"ps-cluster1-secrets","pmm":{"enabled":false,"image":"percona/pmm-client:3.8.1"}}}`,
			`{"enabled":true,"image":"percona/pmm-client:3.8.1","serverHost":"` + PMMHost + `"}`,
			"ps-cluster1-secrets", map[string]any{"pmmservertoken": "cred"}},
	}
	for _, c := range cases {
		cr := crJSON(t, c.cr)
		enablePMM(c.keyword, "db1", cr, c.server)
		got, _ := json.Marshal(path(cr, "spec", "pmm"))
		if !reflect.DeepEqual(crJSON(t, string(got)), crJSON(t, c.wantPMM)) {
			t.Errorf("%s %s: spec.pmm = %s, want %s", c.keyword, c.server, got, c.wantPMM)
		}
		if s := pmmSecretName(c.keyword, "db1", cr); s != c.wantSecret {
			t.Errorf("%s %s: secret %s, want %s", c.keyword, c.server, s, c.wantSecret)
		}
		if d := pmmSecretData(c.keyword, majorOf(c.server), "cred"); !reflect.DeepEqual(d, c.wantData) {
			t.Errorf("%s %s: secret data %v, want %v", c.keyword, c.server, d, c.wantData)
		}
	}
}

// Credentials made through PMM's API: every PMM 3 token, and the PMM 2
// API keys of pg and ps. pxc and psmdb take the admin password on PMM 2.
func TestPMMCredentialKey(t *testing.T) {
	for _, c := range []struct {
		keyword string
		major   int
		key     string
		created bool
	}{
		{"percona-xtradb-cluster-operator", 2, "pmmserver", false},
		{"percona-server-mongodb-operator", 2, "PMM_SERVER_PASSWORD", false},
		{"percona-postgresql-operator", 2, "PMM_SERVER_KEY", true},
		{"percona-server-mysql-operator", 2, "pmmserverkey", true},
		{"percona-xtradb-cluster-operator", 3, "pmmservertoken", true},
		{"percona-server-mongodb-operator", 3, "PMM_SERVER_TOKEN", true},
		{"percona-postgresql-operator", 3, "PMM_SERVER_TOKEN", true},
		{"percona-server-mysql-operator", 3, "pmmservertoken", true},
	} {
		if k, cr := pmmCredentialKey(c.keyword, c.major); k != c.key || cr != c.created {
			t.Errorf("%s PMM %d: got %s %v, want %s %v", c.keyword, c.major, k, cr, c.key, c.created)
		}
	}
}

// Only the cluster's own services of its database type count: not a
// cluster whose name starts the same, nor one in another namespace.
func TestMatchPMMServices(t *testing.T) {
	inv := `{"mysql":[{"service_id":"1","service_name":"pxc-cluster1-pxc-0","cluster":"cluster1"},
	{"service_name":"pxc-cluster10-pxc-0","cluster":"cluster10"},
	{"service_name":"default-cluster1-mysql-0","cluster":"cluster1"}],
	"proxysql":[{"service_name":"pxc-cluster1-proxysql-0"}],
	"postgresql":[{"service_name":"pmm-server-postgresql"}],
	"mongodb":[]}`
	got, all, err := matchPMMServices(inv, "mysql", "pxc", "cluster1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"pxc-cluster1-pxc-0"}) {
		t.Errorf("got %v", got)
	}
	if len(all) != 5 {
		t.Errorf("all = %v", all)
	}
	if got, _, _ := matchPMMServices(inv, "mongodb", "psmdb", "cluster1"); len(got) != 0 {
		t.Errorf("mongodb: got %v", got)
	}
	if _, _, err := matchPMMServices("not json", "mysql", "pxc", "cluster1"); err == nil {
		t.Error("bad inventory: no error")
	}
}
