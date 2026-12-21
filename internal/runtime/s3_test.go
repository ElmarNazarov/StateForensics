package runtime

import (
	"context"
	"strings"
	"testing"
)

// s3-cas-untested: an S3 endpoint with a path (or another scheme) is refused at startup with
// a message naming the expected form, instead of failing later inside the S3 client.
func TestOpenRejectsInvalidS3Endpoint(t *testing.T) {
	t.Setenv("SF_DATABASE_URL", "")
	t.Setenv("SF_S3_ENDPOINT", "https://s3.example.test/stateforensics")
	_, err := Open(context.Background(), Options{DataDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "SF_S3_ENDPOINT must be host[:port]") {
		t.Fatalf("want an SF_S3_ENDPOINT error, got %v", err)
	}
	// A scheme-qualified host is accepted (the scheme selects TLS).
	t.Setenv("SF_S3_ENDPOINT", "https://s3.example.test")
	rt, err := Open(context.Background(), Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("https://host must be accepted: %v", err)
	}
	rt.Close()
}
