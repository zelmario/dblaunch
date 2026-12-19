package k8s

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/s3"
)

// sql= on a PostgreSQL operator loads a SQL file into the cluster's
// primary once it answers, as on OS nodes. The value is a local file or
// a URL: https://KEY:SECRET@host:port/bucket/file.sql for S3 or MinIO, or
// a plain http(s) URL. dbLaunch downloads it on this machine (pods have
// no client to fetch it with) and pipes it into psql in the pod. A host
// written as a node name (node0) is that node's container. A .gz file is
// uncompressed.

// LoadSQL loads c's sql= into its cluster. It does nothing without sql=.
func LoadSQL(ctx context.Context, kc string, s docker.Scope, c *plan.Component) error {
	raw := c.Get("sql")
	if raw == "" {
		return nil
	}
	if c.Has("standby") {
		return fmt.Errorf("sql=: a standby is read-only, load the file on its primary")
	}
	data, err := fetchSQL(ctx, s, raw)
	if err != nil {
		return fmt.Errorf("sql=%s: %w", s3.Redact(raw), err)
	}
	pod, container, err := pgPod(ctx, kc, c)
	if err != nil {
		return err
	}
	if _, err := KubectlIn(ctx, kc, string(data), "-n", Namespace(c), "exec", "-i", pod, "-c", container, "--",
		"psql", "-X", "-q", "-v", "ON_ERROR_STOP=1"); err != nil {
		return fmt.Errorf("sql=%s: %w", s3.Redact(raw), err)
	}
	return nil
}

var nodeHost = regexp.MustCompile(`^node[0-9]+$`)

func fetchSQL(ctx context.Context, s docker.Scope, raw string) ([]byte, error) {
	var data []byte
	if fi, err := os.Stat(raw); err == nil && !fi.IsDir() {
		if data, err = os.ReadFile(raw); err != nil {
			return nil, err
		}
		return gunzipIf(raw, data)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("want a local file or an http(s) URL")
	}
	if h := u.Hostname(); nodeHost.MatchString(h) {
		ip, err := docker.Run(ctx, "inspect", "-f",
			`{{(index .NetworkSettings.Networks "`+s.Network()+`").IPAddress}}`, s.Container(h))
		if err != nil || strings.TrimSpace(ip) == "" {
			return nil, fmt.Errorf("%s is not a running node of this namespace", h)
		}
		u.Host = net.JoinHostPort(strings.TrimSpace(ip), portOf(u))
	}
	signed, err := s3.Presign("GET", u.String(), "us-east-1", time.Now(), time.Hour)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", signed, nil)
	if err != nil {
		return nil, err
	}
	// MinIO nodes serve a self-signed certificate, as on OS nodes (curl -k).
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, Proxy: http.ProxyFromEnvironment}}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download: %s", resp.Status)
	}
	if data, err = io.ReadAll(resp.Body); err != nil {
		return nil, err
	}
	return gunzipIf(u.Path, data)
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func gunzipIf(name string, data []byte) ([]byte, error) {
	if !strings.HasSuffix(name, ".gz") {
		return data, nil
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}
