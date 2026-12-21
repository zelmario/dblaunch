package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// errNotFound means the vendor does not publish this URL (HTTP 403, 404 or 410).
// Missing OS and arch combinations are normal, so callers skip them.
var errNotFound = errors.New("not found")

// fetcher downloads vendor metadata with an on-disk cache, a limit of
// concurrent requests per host, and one download per URL at a time.
type fetcher struct {
	client  *http.Client
	dir     string        // cache directory, "" disables the cache
	maxAge  time.Duration // reuse a cached file younger than this without asking
	perHost int

	mu     sync.Mutex
	hosts  map[string]chan struct{}
	flight map[string]*flightCall

	requests, cached, notModified, bytes atomic.Int64
}

type flightCall struct {
	done chan struct{}
	body []byte
	err  error
}

type cacheMeta struct {
	URL          string    `json:"url"`
	Status       int       `json:"status"`
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	Fetched      time.Time `json:"fetched"`
}

func newFetcher(dir string, maxAge time.Duration, perHost int) *fetcher {
	return &fetcher{
		client:  &http.Client{Timeout: 10 * time.Minute},
		dir:     dir,
		maxAge:  maxAge,
		perHost: perHost,
		hosts:   map[string]chan struct{}{},
		flight:  map[string]*flightCall{},
	}
}

// get returns the body of rawURL, or errNotFound.
func (f *fetcher) get(rawURL string) ([]byte, error) {
	f.mu.Lock()
	if c, ok := f.flight[rawURL]; ok {
		f.mu.Unlock()
		<-c.done
		return c.body, c.err
	}
	c := &flightCall{done: make(chan struct{})}
	f.flight[rawURL] = c
	f.mu.Unlock()

	c.body, c.err = f.fetch(rawURL)
	close(c.done)
	f.mu.Lock()
	delete(f.flight, rawURL)
	f.mu.Unlock()
	return c.body, c.err
}

// immutable reports URLs whose answer never changes: repodata files named
// by their checksum, and archive.mariadb.org, which keeps one frozen
// directory per released version. Their cached answers, 404 included, are
// reused however old they are.
func immutable(u string) bool {
	if strings.HasPrefix(u, "https://archive.mariadb.org/mariadb-") {
		return true
	}
	return strings.Contains(u, "/repodata/") && !strings.HasSuffix(u, "/repomd.xml")
}

func (f *fetcher) fetch(rawURL string) ([]byte, error) {
	var meta cacheMeta
	var body []byte
	base := ""
	if f.dir != "" {
		sum := sha256.Sum256([]byte(rawURL))
		base = filepath.Join(f.dir, hex.EncodeToString(sum[:]))
		if b, err := os.ReadFile(base + ".meta"); err == nil && json.Unmarshal(b, &meta) == nil && meta.URL == rawURL {
			fresh := immutable(rawURL) || time.Since(meta.Fetched) < f.maxAge
			if meta.Status == http.StatusNotFound {
				if fresh {
					f.cached.Add(1)
					return nil, errNotFound
				}
			} else if b, err := os.ReadFile(base + ".body"); err == nil {
				body = b
				if fresh {
					f.cached.Add(1)
					return body, nil
				}
			}
		}
	}

	sem := f.hostSem(rawURL)
	sem <- struct{}{}
	defer func() { <-sem }()

	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*attempt) * time.Second)
		}
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "dblaunch-catalog")
		// GitHub allows 60 anonymous API requests an hour per address, and
		// CI runners share addresses. A token lifts that limit.
		if tok := os.Getenv("GITHUB_TOKEN"); tok != "" && req.URL.Host == "api.github.com" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if body != nil {
			if meta.ETag != "" {
				req.Header.Set("If-None-Match", meta.ETag)
			}
			if meta.LastModified != "" {
				req.Header.Set("If-Modified-Since", meta.LastModified)
			}
		}
		f.requests.Add(1)
		resp, err := f.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		switch {
		case resp.StatusCode == http.StatusNotModified && body != nil:
			resp.Body.Close()
			f.notModified.Add(1)
			meta.Fetched = time.Now()
			f.writeCache(base, meta, nil)
			return body, nil
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusGone:
			resp.Body.Close()
			f.writeCache(base, cacheMeta{URL: rawURL, Status: http.StatusNotFound, Fetched: time.Now()}, nil)
			return nil, errNotFound
		case resp.StatusCode != http.StatusOK:
			resp.Body.Close()
			lastErr = fmt.Errorf("GET %s: %s", rawURL, resp.Status)
			if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
				continue
			}
			return nil, lastErr
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			lastErr = fmt.Errorf("GET %s: %w", rawURL, err)
			continue
		}
		f.bytes.Add(int64(len(b)))
		f.writeCache(base, cacheMeta{
			URL:          rawURL,
			Status:       http.StatusOK,
			ETag:         resp.Header.Get("ETag"),
			LastModified: resp.Header.Get("Last-Modified"),
			Fetched:      time.Now(),
		}, b)
		return b, nil
	}
	return nil, lastErr
}

func (f *fetcher) writeCache(base string, meta cacheMeta, body []byte) {
	if base == "" {
		return
	}
	if err := os.MkdirAll(f.dir, 0o755); err != nil {
		return
	}
	if body != nil {
		if writeAtomic(base+".body", body) != nil {
			return
		}
	}
	if b, err := json.Marshal(meta); err == nil {
		writeAtomic(base+".meta", b)
	}
}

func writeAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (f *fetcher) hostSem(rawURL string) chan struct{} {
	host := rawURL
	if u, err := url.Parse(rawURL); err == nil {
		host = u.Host
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.hosts[host]
	if !ok {
		s = make(chan struct{}, f.perHost)
		f.hosts[host] = s
	}
	return s
}
