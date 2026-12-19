package builtin

import "testing"

func TestLoad(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Products) < 10 || c.Generated.IsZero() {
		t.Fatalf("embedded catalogue looks empty: %d products, generated %v", len(c.Products), c.Generated)
	}
	if _, err := c.Resolve("percona-server", "8.4", "el8", "x86_64"); err != nil {
		t.Fatal(err)
	}
}
