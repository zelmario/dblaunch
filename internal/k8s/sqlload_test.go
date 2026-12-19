package k8s

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/zelmario/dblaunch/internal/docker"
)

func TestFetchSQL(t *testing.T) {
	ctx, s := context.Background(), docker.Scope{User: "u", Namespace: "n"}
	dir := t.TempDir()
	plain := filepath.Join(dir, "a.sql")
	if err := os.WriteFile(plain, []byte("SELECT 1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte("SELECT 2;"))
	w.Close()
	zipped := filepath.Join(dir, "b.sql.gz")
	if err := os.WriteFile(zipped, gz.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bucket/c.sql.gz" {
			rw.Write(gz.Bytes())
			return
		}
		http.NotFound(rw, r)
	}))
	defer srv.Close()
	for src, want := range map[string]string{plain: "SELECT 1;", zipped: "SELECT 2;", srv.URL + "/bucket/c.sql.gz": "SELECT 2;"} {
		got, err := fetchSQL(ctx, s, src)
		if err != nil || string(got) != want {
			t.Errorf("%s: %q, %v; want %q", src, got, err, want)
		}
	}
	for _, bad := range []string{srv.URL + "/missing.sql", filepath.Join(dir, "none.sql")} {
		if _, err := fetchSQL(ctx, s, bad); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
