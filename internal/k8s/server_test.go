package k8s

import (
	"net"
	"strings"
	"testing"
)

// An API address that does not answer is replaced by 127.0.0.1 when the
// port answers there; a working address is kept.
func TestReachableServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())

	// 192.0.2.1 is TEST-NET-1: nothing answers there.
	kc := "clusters:\n- cluster:\n    server: https://192.0.2.1:" + port + "\n  name: k3d-x\n"
	from, to := reachableServer(kc)
	if from != "https://192.0.2.1:"+port || to != "https://127.0.0.1:"+port {
		t.Fatalf("got %q -> %q", from, to)
	}
	if _, to := reachableServer(strings.ReplaceAll(kc, "192.0.2.1", "127.0.0.1")); to != "" {
		t.Fatalf("127.0.0.1 rewritten to %q", to)
	}
}
