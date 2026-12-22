package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func TestLocalRefusesKeysThatLeaveTheDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, k := range []string{"../x", "a/../../x", ".."} {
		if _, err := local(dir, k); err == nil {
			t.Errorf("local(%q): no error", k)
		}
	}
	key := "ledger-pg/wals/0000000100000000/000000010000000000000001"
	p, err := local(dir, key)
	if err != nil || p != filepath.Join(dir, "ledger-pg", "wals", "0000000100000000", "000000010000000000000001") {
		t.Errorf("a normal key: %q, %v", p, err)
	}
}

// TestRoundTrip needs a real S3 gateway: TEST_S3_ENDPOINT (e.g. archive-store
// on 127.0.0.1:7070 under compose) with TEST_S3_ACCESS_KEY and
// TEST_S3_SECRET_KEY. It uses a bucket of its own.
func TestRoundTrip(t *testing.T) {
	endpoint := os.Getenv("TEST_S3_ENDPOINT")
	if endpoint == "" || endpoint == "fake" {
		t.Skip("TEST_S3_ENDPOINT not set to a real gateway; skipping")
	}
	t.Setenv("S3_ACCESS_KEY", os.Getenv("TEST_S3_ACCESS_KEY"))
	t.Setenv("S3_SECRET_KEY", os.Getenv("TEST_S3_SECRET_KEY"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(os.Getenv("S3_ACCESS_KEY"), os.Getenv("S3_SECRET_KEY"), ""),
		Region: "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	bucket := fmt.Sprintf("s3mirror-test-%d", time.Now().UnixNano())
	if err := c.MakeBucket(ctx, bucket, minio.MakeBucketOptions{Region: "us-east-1"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for o := range c.ListObjects(context.Background(), bucket, minio.ListObjectsOptions{Recursive: true}) {
			_ = c.RemoveObject(context.Background(), bucket, o.Key, minio.RemoveObjectOptions{})
		}
		_ = c.RemoveBucket(context.Background(), bucket)
	})
	put := func(key, body string) {
		t.Helper()
		if _, err := c.PutObject(ctx, bucket, key, bytes.NewReader([]byte(body)), int64(len(body)), minio.PutObjectOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{
		"ledger-pg/base/20261222T000000/data.tar": "base backup",
		"ledger-pg/base/20261222T000000/backup.info": "info",
		"ledger-pg/wals/0000000100000000/000000010000000000000001": "wal one",
		"ledger-pg/wals/0000000100000000/000000010000000000000002": "",
	}
	for k, v := range want {
		put(k, v)
	}
	put("other/keep-me", "not under the prefix")

	dir := t.TempDir()
	if err := run(ctx, endpoint, bucket, "ledger-pg/", "export", dir); err != nil {
		t.Fatal(err)
	}
	for k, v := range want {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(k)))
		if err != nil || string(b) != v {
			t.Errorf("exported %s: %q, %v; want %q", k, b, err, v)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "other")); err == nil {
		t.Error("exported a key outside the prefix")
	}

	// The new cluster's own archive under the same prefix: the import replaces it.
	put("ledger-pg/base/20261223T000000/data.tar", "the new cluster's backup")
	if err := c.RemoveObject(ctx, bucket, "ledger-pg/wals/0000000100000000/000000010000000000000001", minio.RemoveObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, endpoint, bucket, "ledger-pg/", "import", dir); err != nil {
		t.Fatal(err)
	}
	got, err := list(ctx, c, bucket, "ledger-pg/")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Errorf("after the import: %v, want the %d exported keys", got, len(want))
	}
	for k, v := range want {
		o, err := c.GetObject(ctx, bucket, k, minio.GetObjectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		_, err = b.ReadFrom(o)
		if err != nil || b.String() != v {
			t.Errorf("imported %s: %q, %v; want %q", k, b.String(), err, v)
		}
	}
	if _, err := c.StatObject(ctx, bucket, "other/keep-me", minio.StatObjectOptions{}); err != nil {
		t.Errorf("the key outside the prefix: %v", err)
	}
	if err := run(ctx, endpoint, bucket, "nothing/", "export", t.TempDir()); err == nil {
		t.Error("export of an empty prefix: no error")
	}
}
