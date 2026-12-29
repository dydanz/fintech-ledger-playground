package archive_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fintech-ledger-playground/internal/archive"
	"fintech-ledger-playground/internal/testutil/s3test"
)

// recordingS3 is the fake S3 behind a proxy that keeps how the last request
// was signed.
func recordingS3(t *testing.T) (endpoint string, signedWith func() (accessKey, sessionToken string)) {
	t.Helper()
	var mu sync.Mutex
	var key, session string
	fake := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: s3test.Start(t).Endpoint()})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, credential, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
		mu.Lock()
		key, _, _ = strings.Cut(credential, "/")
		session = r.Header.Get("X-Amz-Security-Token")
		mu.Unlock()
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), func() (string, string) {
		mu.Lock()
		defer mu.Unlock()
		return key, session
	}
}

// podIdentity stands in for the EKS Pod Identity Agent: it answers a request
// carrying the token now in the pod's token file with what creds returns.
func podIdentity(t *testing.T, creds func() (accessKey, sessionToken string, expires time.Time)) (tokenFile string) {
	t.Helper()
	tokenFile = filepath.Join(t.TempDir(), "eks-pod-identity-token")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, err := os.ReadFile(tokenFile)
		if err != nil || r.Header.Get("Authorization") != string(token) {
			http.Error(w, "bad token", http.StatusForbidden)
			return
		}
		key, session, expires := creds()
		_ = json.NewEncoder(w).Encode(map[string]any{"AccessKeyId": key, "SecretAccessKey": "secret-of-" + key,
			"Token": session, "Expiration": expires})
	}))
	t.Cleanup(srv.Close)
	writeToken(t, tokenFile, "pod-token-1")
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", srv.URL+"/v1/credentials")
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", tokenFile)
	return tokenFile
}

func writeToken(t *testing.T, path, token string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newS3(t *testing.T, endpoint, access, secret string) *archive.S3 {
	t.Helper()
	s, err := archive.NewS3(archive.S3Config{BucketURI: "s3://bucket/pfx", Endpoint: endpoint, AccessKey: access, SecretKey: secret,
		Region: "us-east-1", RetentionDays: 1, CreateBucket: true})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Without an access key the store signs with the pod's cloud identity, and
// fetches new credentials, with the pod's current token, once they expire.
func TestS3SignsWithThePodIdentity(t *testing.T) {
	ctx := context.Background()
	endpoint, signedWith := recordingS3(t)
	var mu sync.Mutex
	key, session, expires := "ROLEKEY1", "session-1", time.Now().Add(time.Hour)
	fetches := 0
	tokenFile := podIdentity(t, func() (string, string, time.Time) {
		mu.Lock()
		defer mu.Unlock()
		fetches++
		return key, session, expires
	})
	s := newS3(t, endpoint, "", "")
	check := func(wantKey, wantSession string, wantFetches int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if k, st := signedWith(); k != wantKey || st != wantSession || fetches != wantFetches {
			t.Fatalf("signed with %q / %q after %d fetches, want %q / %q after %d", k, st, fetches, wantKey, wantSession, wantFetches)
		}
	}

	if err := s.CheckWORM(ctx); err != nil {
		t.Fatalf("CheckWORM: %v", err)
	}
	if _, _, err := s.Put(ctx, "manifest.json", []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	check("ROLEKEY1", "session-1", 1) // one fetch serves every request until it expires

	// A second store, whose first credentials are already past their time.
	mu.Lock()
	expires, fetches = time.Now().Add(-time.Minute), 0
	mu.Unlock()
	s = newS3(t, endpoint, "", "")
	if _, err := s.Get(ctx, "manifest.json"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	key, session, expires, fetches = "ROLEKEY2", "session-2", time.Now().Add(time.Hour), 0
	mu.Unlock()
	writeToken(t, tokenFile, "pod-token-2") // EKS rotates it too
	if b, err := s.Get(ctx, "manifest.json"); err != nil || string(b) != `{"v":1}` {
		t.Fatalf("get after the expiry = %q, %v", b, err)
	}
	check("ROLEKEY2", "session-2", 1)
}

// An access key is used as before, also on a pod that has an identity.
func TestS3SignsWithTheAccessKeyWhenThereIsOne(t *testing.T) {
	endpoint, signedWith := recordingS3(t)
	podIdentity(t, func() (string, string, time.Time) {
		t.Error("asked for the pod's identity although there is an access key")
		return "ROLEKEY", "session", time.Now().Add(time.Hour)
	})
	if err := newS3(t, endpoint, "archive-dev", "s").CheckWORM(context.Background()); err != nil {
		t.Fatal(err)
	}
	if k, st := signedWith(); k != "archive-dev" || st != "" {
		t.Fatalf("signed with %q / %q, want the access key and no session", k, st)
	}
}

// No credentials is an unreachable bucket, not one without a lock, and the
// error doesn't show the pod's token.
func TestS3WithoutCredentialsFromThePodIdentity(t *testing.T) {
	endpoint, signedWith := recordingS3(t)
	tokenFile := podIdentity(t, func() (string, string, time.Time) { return "ROLEKEY", "session", time.Now().Add(time.Hour) })
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no role for "+r.Header.Get("Authorization"), http.StatusForbidden)
	}))
	t.Cleanup(agent.Close)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", agent.URL)
	writeToken(t, tokenFile, "pod-token-refused")
	err := newS3(t, endpoint, "", "").CheckWORM(context.Background())
	if err == nil || errors.Is(err, archive.ErrNotWORM) || strings.Contains(err.Error(), "pod-token") {
		t.Fatalf("err = %v, want a failure other than ErrNotWORM, without the token", err)
	}
	if k, _ := signedWith(); k != "" {
		t.Fatalf("a request went out signed with %q", k)
	}
}
