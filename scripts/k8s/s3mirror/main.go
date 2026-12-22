// Command s3mirror copies the objects under a prefix of an S3 bucket to a
// directory on this machine, and back. The upgrade drill (plan K5.6,
// scripts/k8s/upgrade-drill.sh) uses it to carry ledger-pg's backups
// (bucket pg-backups in archive-store) from a kind cluster to its
// replacement: a new node image means a new cluster, and archive-store's
// volume goes with the old one.
//
//	s3mirror -bucket pg-backups -prefix ledger-pg/ export DIR   # every object under the prefix into DIR/<key>
//	s3mirror -bucket pg-backups -prefix ledger-pg/ import DIR   # the prefix emptied, then DIR/<key> uploaded
//
// The keys are S3_ACCESS_KEY and S3_SECRET_KEY in the environment; they are
// never printed. Each command prints one summary line: objects and bytes.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func main() {
	endpoint := flag.String("endpoint", "127.0.0.1:17070", "S3 endpoint, host:port (plain HTTP)")
	bucket := flag.String("bucket", "pg-backups", "bucket")
	prefix := flag.String("prefix", "", "key prefix, e.g. ledger-pg/ (required)")
	timeout := flag.Duration("timeout", 10*time.Minute, "give up after this long")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	err := run(ctx, *endpoint, *bucket, *prefix, flag.Arg(0), flag.Arg(1))
	if err != nil {
		fmt.Fprintln(os.Stderr, "s3mirror:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, endpoint, bucket, prefix, cmd, dir string) error {
	if prefix == "" || dir == "" || (cmd != "export" && cmd != "import") {
		return errors.New("usage: s3mirror [-endpoint E] [-bucket B] -prefix P export|import DIR")
	}
	c, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(os.Getenv("S3_ACCESS_KEY"), os.Getenv("S3_SECRET_KEY"), ""),
		Region: "us-east-1",
	})
	if err != nil {
		return err
	}
	var n int
	var size int64
	if cmd == "export" {
		n, size, err = export(ctx, c, bucket, prefix, dir)
	} else {
		n, size, err = importDir(ctx, c, bucket, prefix, dir)
	}
	if err != nil {
		return err
	}
	fmt.Printf("%s: %d objects, %d bytes, s3://%s/%s <-> %s\n", cmd, n, size, bucket, prefix, dir)
	return nil
}

// list returns every key under prefix with its size, sorted.
func list(ctx context.Context, c *minio.Client, bucket, prefix string) (map[string]int64, error) {
	keys := map[string]int64{}
	for o := range c.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, fmt.Errorf("list s3://%s/%s: %w", bucket, prefix, o.Err)
		}
		keys[o.Key] = o.Size
	}
	return keys, nil
}

// local turns a key into a path under dir, refusing one that would leave it.
func local(dir, key string) (string, error) {
	p := filepath.Join(dir, filepath.FromSlash(key))
	if rel, err := filepath.Rel(dir, p); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("key %q leaves %s", key, dir)
	}
	return p, nil
}

func export(ctx context.Context, c *minio.Client, bucket, prefix, dir string) (int, int64, error) {
	keys, err := list(ctx, c, bucket, prefix)
	if err != nil {
		return 0, 0, err
	}
	if len(keys) == 0 {
		return 0, 0, fmt.Errorf("nothing under s3://%s/%s", bucket, prefix)
	}
	var total int64
	for _, k := range sorted(keys) {
		p, err := local(dir, k)
		if err != nil {
			return 0, 0, err
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return 0, 0, err
		}
		if err := c.FGetObject(ctx, bucket, k, p, minio.GetObjectOptions{}); err != nil {
			return 0, 0, fmt.Errorf("get %s: %w", k, err)
		}
		st, err := os.Stat(p)
		if err != nil {
			return 0, 0, err
		}
		if st.Size() != keys[k] {
			return 0, 0, fmt.Errorf("get %s: %d bytes, listed %d", k, st.Size(), keys[k])
		}
		total += st.Size()
	}
	return len(keys), total, nil
}

func importDir(ctx context.Context, c *minio.Client, bucket, prefix, dir string) (int, int64, error) {
	files := map[string]int64{}
	root := filepath.Join(dir, filepath.FromSlash(prefix))
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = st.Size()
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	if len(files) == 0 {
		return 0, 0, fmt.Errorf("no files under %s", root)
	}
	old, err := list(ctx, c, bucket, prefix)
	if err != nil {
		return 0, 0, err
	}
	for _, k := range sorted(old) {
		if err := c.RemoveObject(ctx, bucket, k, minio.RemoveObjectOptions{}); err != nil {
			return 0, 0, fmt.Errorf("remove %s: %w", k, err)
		}
	}
	var total int64
	for _, k := range sorted(files) {
		if _, err := c.FPutObject(ctx, bucket, k, filepath.Join(dir, filepath.FromSlash(k)), minio.PutObjectOptions{}); err != nil {
			return 0, 0, fmt.Errorf("put %s: %w", k, err)
		}
		total += files[k]
	}
	got, err := list(ctx, c, bucket, prefix)
	if err != nil {
		return 0, 0, err
	}
	if len(got) != len(files) {
		return 0, 0, fmt.Errorf("s3://%s/%s has %d objects after the import, want %d", bucket, prefix, len(got), len(files))
	}
	for k, n := range files {
		if got[k] != n {
			return 0, 0, fmt.Errorf("%s: %d bytes in the bucket, %d here", k, got[k], n)
		}
	}
	return len(files), total, nil
}

func sorted(m map[string]int64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
