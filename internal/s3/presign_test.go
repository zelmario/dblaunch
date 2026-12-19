package s3

import (
	"strings"
	"testing"
	"time"
)

// The presigned URL example of the AWS Signature Version 4 documentation
// ("Authenticating Requests: Using Query Parameters").
func TestPresignAWSExample(t *testing.T) {
	now := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	got, err := Presign("GET", "https://AKIAIOSFODNN7EXAMPLE:wJalrXUtnFEMI%2FK7MDENG%2FbPxRfiCYEXAMPLEKEY@examplebucket.s3.amazonaws.com/test.txt",
		"us-east-1", now, 86400*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const sig = "X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if !strings.Contains(got, sig) || strings.Contains(got, "@") {
		t.Errorf("got %s", got)
	}
}

func TestPresignPlainURL(t *testing.T) {
	u := "https://example.com/dump.sql"
	if got, err := Presign("GET", u, "us-east-1", time.Now(), time.Hour); err != nil || got != u {
		t.Errorf("got %s, %v", got, err)
	}
	if _, err := Presign("GET", "ftp://k:s@h/x", "us-east-1", time.Now(), time.Hour); err == nil {
		t.Error("ftp accepted")
	}
	if r := Redact("https://k:s@h:9000/b/o.sql"); r != "https://h:9000/b/o.sql" {
		t.Errorf("Redact = %s", r)
	}
}
