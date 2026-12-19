// Package s3 signs S3 requests with AWS Signature Version 4, so a node can
// fetch an object with curl alone.
package s3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Presign turns rawURL, written as anydbver's sql= takes it
// (https://KEY:SECRET@host:port/bucket/object), into a presigned URL
// without credentials, valid for expires from now. Path-style addressing,
// as MinIO and S3 both accept. A URL without credentials is returned as
// it is.
func Presign(method, rawURL, region string, now time.Time, expires time.Duration) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("%s: want an http or https URL", redact(u))
	}
	if u.User == nil {
		return rawURL, nil
	}
	key := u.User.Username()
	secret, _ := u.User.Password()
	if key == "" || secret == "" {
		return "", fmt.Errorf("%s: want KEY:SECRET@ before the host", redact(u))
	}
	now = now.UTC()
	amzDate, day := now.Format("20060102T150405Z"), now.Format("20060102")
	scope := day + "/" + region + "/s3/aws4_request"
	q := url.Values{}
	q.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	q.Set("X-Amz-Credential", key+"/"+scope)
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", fmt.Sprint(int(expires.Seconds())))
	q.Set("X-Amz-SignedHeaders", "host")
	path := encodePath(u.Path)
	canonical := strings.Join([]string{method, path, canonicalQuery(q), "host:" + u.Host + "\n", "host", "UNSIGNED-PAYLOAD"}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	toSign := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, hex.EncodeToString(sum[:])}, "\n")
	k := []byte("AWS4" + secret)
	for _, part := range []string{day, region, "s3", "aws4_request"} {
		k = hmacSHA256(k, part)
	}
	q.Set("X-Amz-Signature", hex.EncodeToString(hmacSHA256(k, toSign)))
	return u.Scheme + "://" + u.Host + path + "?" + canonicalQuery(q), nil
}

func hmacSHA256(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

// encodePath encodes each path segment as SigV4 wants: RFC 3986
// unreserved characters stay, everything else is %XX.
func encodePath(p string) string {
	if p == "" {
		return "/"
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = uriEncode(s)
	}
	return strings.Join(segs, "/")
}

func uriEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, uriEncode(k)+"="+uriEncode(q.Get(k)))
	}
	return strings.Join(parts, "&")
}

// redact drops the credentials from a URL, for messages.
func redact(u *url.URL) string {
	c := *u
	c.User = nil
	return c.String()
}

// Redact returns rawURL without its credentials, for messages and logs.
func Redact(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "(unparsable URL)"
	}
	return redact(u)
}
