package dsl

import (
	"reflect"
	"testing"
)

func nodeList(s string) bool {
	switch s {
	case "os", "provider", "haproxy-pg", "mongos-shard", "pgbouncer", "ldap-master":
		return true
	}
	return false
}

func TestParseToken(t *testing.T) {
	cases := []struct {
		in      string
		kw, ver string
		rest    string
		opts    []Option
	}{
		{"pg", "pg", "", "", nil},
		{"pg:", "pg", "", "", nil},
		{"pg:17.5,wal=logical,primary=node0", "pg", "17.5", "",
			[]Option{{"wal", "logical", true}, {"primary", "node0", true}}},
		{"pg,wal=logical,master=node0", "pg", "", "",
			[]Option{{"wal", "logical", true}, {"master", "node0", true}}},
		{"k3d,cpus=2", "k3d", "", "", []Option{{"cpus", "2", true}}},
		{"pmm-client:3.7.0-7,server=node0:8443", "pmm-client", "3.7.0-7", "",
			[]Option{{"server", "node0:8443", true}}},
		{"pg:latest", "pg", "latest", "", nil},
		{"k3d:v1.25.16-k3s4", "k3d", "v1.25.16-k3s4", "", nil},
		{"haproxy-pg:node1,node2,node3", "haproxy-pg", "", "node1,node2,node3", nil},
		{"mongos-shard:rs0/node0,node1,rs1/node3", "mongos-shard", "", "rs0/node0,node1,rs1/node3", nil},
		{"os:el9", "os", "", "el9", nil},
		{"pmm:docker-image=perconalab/pmm-server:dev-latest,port=12443", "pmm", "", "",
			[]Option{{"docker-image", "perconalab/pmm-server:dev-latest", true}, {"port", "12443", true}}},
		{"ps:8.0,group-replication", "ps", "8.0", "", []Option{{"group-replication", "", false}}},
		{"pg:17,,x", "pg", "17", "", []Option{{"x", "", false}}},
	}
	for _, c := range cases {
		tok, err := ParseToken(c.in, nil, nodeList)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if tok.Keyword != c.kw || tok.Version != c.ver || tok.Rest != c.rest || !reflect.DeepEqual(tok.Options, c.opts) {
			t.Errorf("%q: got kw=%q ver=%q rest=%q opts=%v", c.in, tok.Keyword, tok.Version, tok.Rest, tok.Options)
		}
	}
}

func TestParseNodes(t *testing.T) {
	nodes, errs := Parse([]string{"pg", "node2", "pg", "node1", "ps", "node2", "pbm", "default", "os:el9"}, nil, nodeList)
	if errs != nil {
		t.Fatal(errs)
	}
	var got []string
	for _, n := range nodes {
		got = append(got, n.Name)
	}
	if !reflect.DeepEqual(got, []string{"node0", "node1", "node2"}) {
		t.Fatalf("nodes = %v", got)
	}
	if len(nodes[0].Tokens) != 2 || len(nodes[2].Tokens) != 2 {
		t.Errorf("tokens not merged: %+v", nodes)
	}
	if _, errs := Parse([]string{"node01", "ps"}, nil, nodeList); len(errs) != 1 {
		t.Errorf("node01 accepted")
	}
	nodes, _ = Parse(nil, nil, nodeList)
	if len(nodes) != 1 || nodes[0].Name != "node0" {
		t.Errorf("empty deploy = %+v", nodes)
	}
}
