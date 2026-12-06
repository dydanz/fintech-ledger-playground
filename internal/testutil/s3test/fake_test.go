package s3test_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"fintech-ledger-playground/internal/archive"
	"fintech-ledger-playground/internal/testutil/s3test"
)

func clients(t *testing.T, bucket string) (*archive.S3, *minio.Client) {
	t.Helper()
	srv := s3test.Start(t)
	s, err := archive.NewS3(archive.S3Config{BucketURI: "s3://" + bucket + "/pfx", Endpoint: srv.Endpoint(), AccessKey: "k", SecretKey: "s",
		Region: "us-east-1", RetentionDays: 1, CreateBucket: true})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := minio.New(srv.Endpoint(), &minio.Options{Creds: credentials.NewStaticV4("k", "s", ""), Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	return s, raw
}

// The archiver's client creates a COMPLIANCE bucket on the fake, writes and
// reads back, and the fake keeps every version locked.
func TestFakeIsWORM(t *testing.T) {
	ctx := context.Background()
	s, raw := clients(t, "worm")
	if err := s.CheckWORM(ctx); err != nil {
		t.Fatalf("CheckWORM on a new bucket: %v", err)
	}
	if err := s.CheckWORM(ctx); err != nil {
		t.Fatalf("CheckWORM again: %v", err)
	}
	if _, _, err := s.Put(ctx, "a/manifest.json", []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Put(ctx, "a/manifest.json", []byte(`{"v":2}`)); err != nil {
		t.Fatal(err)
	}
	if b, err := s.Get(ctx, "a/manifest.json"); err != nil || string(b) != `{"v":2}` {
		t.Fatalf("get = %q, %v; want the latest version", b, err)
	}
	info, err := raw.StatObject(ctx, "worm", "pfx/a/manifest.json", minio.StatObjectOptions{})
	if err != nil || info.VersionID == "" || info.Size != 7 {
		t.Fatalf("stat = %+v, %v", info, err)
	}
	err = raw.RemoveObject(ctx, "worm", "pfx/a/manifest.json", minio.RemoveObjectOptions{VersionID: info.VersionID, GovernanceBypass: true})
	if minio.ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("deleting a locked version: %v, want AccessDenied", err)
	}
	if _, err := s.Get(ctx, "a/missing.json"); minio.ToErrorResponse(errors.Unwrap(err)).Code != "NoSuchKey" {
		t.Fatalf("get missing: %v", err)
	}
	// A range read, as minio's reader may do.
	o, err := raw.GetObject(ctx, "worm", "pfx/a/manifest.json", minio.GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	part := make([]byte, 3)
	if _, err := o.ReadAt(part, 2); err != nil || string(part) != `v":` {
		t.Fatalf("ReadAt = %q, %v", part, err)
	}
}

// A bucket made without Object Lock is refused by CheckWORM, and can't be
// given a retention rule afterwards.
func TestFakePlainBucketIsNotWORM(t *testing.T) {
	ctx := context.Background()
	s, raw := clients(t, "plain")
	if err := raw.MakeBucket(ctx, "plain", minio.MakeBucketOptions{Region: "us-east-1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckWORM(ctx); !errors.Is(err, archive.ErrNotWORM) {
		t.Fatalf("CheckWORM = %v, want ErrNotWORM", err)
	}
	mode, days, unit := minio.Compliance, uint(1), minio.Days
	if err := raw.SetObjectLockConfig(ctx, "plain", &mode, &days, &unit); err == nil {
		t.Fatal("set a retention rule on a bucket without Object Lock")
	}
	// Without lock, a version can be deleted.
	if _, err := raw.PutObject(ctx, "plain", "k", bytes.NewReader([]byte("x")), 1, minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := raw.StatObject(ctx, "plain", "k", minio.StatObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.RemoveObject(ctx, "plain", "k", minio.RemoveObjectOptions{VersionID: info.VersionID}); err != nil {
		t.Fatalf("delete unlocked version: %v", err)
	}
}

// A PUT to a locked bucket needs a checksum, and a Content-MD5 that
// doesn't match the body is refused, as on S3.
func TestFakeChecksContentMD5(t *testing.T) {
	ctx := context.Background()
	srv := s3test.Start(t)
	raw, err := minio.New(srv.Endpoint(), &minio.Options{Creds: credentials.NewStaticV4("k", "s", ""), Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.MakeBucket(ctx, "md5", minio.MakeBucketOptions{ObjectLocking: true}); err != nil {
		t.Fatal(err)
	}
	put := func(md5 string) int {
		req, _ := http.NewRequest(http.MethodPut, "http://"+srv.Endpoint()+"/md5/k", strings.NewReader("abc"))
		if md5 != "" {
			req.Header.Set("Content-MD5", md5)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if s := put(""); s != http.StatusBadRequest {
		t.Errorf("no checksum: %d, want 400", s)
	}
	if s := put("AAAAAAAAAAAAAAAAAAAAAA=="); s != http.StatusBadRequest {
		t.Errorf("wrong Content-MD5: %d, want 400", s)
	}
	if s := put("kAFQmDzST7DWlj99KOF/cg=="); s != http.StatusOK { // md5("abc")
		t.Errorf("right Content-MD5: %d, want 200", s)
	}
}
