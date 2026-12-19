package cli

import "testing"

func TestChaosPair(t *testing.T) {
	if a, b, err := chaosPair("default", "node1"); err != nil || a != "node0" || b != "node1" {
		t.Errorf("default node1: %s %s %v", a, b, err)
	}
	if _, _, err := chaosPair("node1", "node1"); err == nil {
		t.Error("same node accepted")
	}
	if _, _, err := chaosPair("db1", "node1"); err == nil {
		t.Error("bad node name accepted")
	}
}

func TestChaosArgs(t *testing.T) {
	g := &globals{provider: "docker"}
	c := chaosCmd(g)
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"link", "node0"}, false},
		{[]string{"partition", "node0", "node1", "node2"}, false},
		{[]string{"measure", "node0"}, false},
		{[]string{"pause"}, false},
		{[]string{"clear", "x"}, false},
	} {
		sub, rest, err := c.Find(tc.args)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if err := sub.Args(sub, rest); (err == nil) != tc.ok {
			t.Errorf("%v: args error %v", tc.args, err)
		}
	}
}

func TestParseNodeMap(t *testing.T) {
	m, err := parseNodeMap("node0=el9, node2=jammy,default=el8")
	if err != nil || m["node0"] != "el8" || m["node2"] != "jammy" || len(m) != 2 {
		t.Fatalf("got %v %v", m, err)
	}
	if m, _ := parseNodeMap("el9"); m["node0"] != "el9" {
		t.Fatalf("bare value: %v", m)
	}
	if _, err := parseNodeMap("db1=el9"); err == nil {
		t.Fatal("db1 accepted")
	}
}
