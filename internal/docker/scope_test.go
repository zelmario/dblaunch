package docker

import "testing"

// Names follow anydbver's: the default namespace is left out.
func TestScopeNames(t *testing.T) {
	for _, c := range []struct {
		ns, container, network string
	}{
		{"", "zelmar-node1", "zelmar-dblaunch"},
		{"default", "zelmar-node1", "zelmar-dblaunch"},
		{"devpxc", "devpxc-zelmar-node1", "devpxc-zelmar-dblaunch"},
	} {
		s := NewScope("zelmar", c.ns)
		if got := s.Container("node1"); got != c.container {
			t.Errorf("namespace %q: container %q, want %q", c.ns, got, c.container)
		}
		if got := s.Network(); got != c.network {
			t.Errorf("namespace %q: network %q, want %q", c.ns, got, c.network)
		}
	}
}
