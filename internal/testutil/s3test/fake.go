// Package s3test is an in-process stand-in for the S3 gateway the archive
// tests use (compose archive-store), for machines without one: set
// TEST_S3_ENDPOINT=fake. It speaks the part of the S3 API that
// internal/archive and its tests call, path-style, over plain HTTP:
//
//   - buckets: HEAD (exists), PUT (create, with or without Object Lock),
//     GET ?location;
//   - Object Lock: PUT and GET ?object-lock (a bucket created without it
//     has none and can't get one, as on S3);
//   - objects: PUT (Content-MD5 checked when sent; every PUT is a new
//     version), GET and HEAD (the latest version, or ?versionId), DELETE
//     (a version under COMPLIANCE retention is refused with AccessDenied,
//     governance bypass or not).
//
// It doesn't check signatures, and it isn't S3: a run against it shows the
// archiver's logic, not the behaviour of a real gateway. Run the archive
// tests against archive-store (TEST_S3_ENDPOINT=127.0.0.1:7070) for that.
package s3test

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type version struct {
	id, etag    string
	data        []byte
	contentType string
	modified    time.Time
	retainUntil time.Time // zero: not locked
}

type bucket struct {
	lockEnabled bool
	mode        string // COMPLIANCE or GOVERNANCE, "" before a rule is set
	days        int
	objects     map[string][]*version // oldest first
}

// Server is a fake S3 endpoint.
type Server struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	seq     int
	now     func() time.Time
	srv     *httptest.Server
}

// Start runs a fake on a local port until t ends and returns it.
func Start(t testing.TB) *Server {
	t.Helper()
	s := &Server{buckets: map[string]*bucket{}, now: time.Now}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

// Endpoint is host:port, as minio.New takes it.
func (s *Server) Endpoint() string { return strings.TrimPrefix(s.srv.URL, "http://") }

type errorBody struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string
	Message   string
	Resource  string
	RequestID string `xml:"RequestId"`
}

func fail(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_ = xml.NewEncoder(w).Encode(errorBody{Code: code, Message: msg, Resource: r.URL.Path, RequestID: "s3test"})
}

func writeXML(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(w, xml.Header)
	_ = xml.NewEncoder(w).Encode(v)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("x-amz-request-id", "s3test")
	path := strings.TrimPrefix(r.URL.Path, "/")
	name, key, _ := strings.Cut(path, "/")
	if name == "" {
		fail(w, r, http.StatusNotImplemented, "NotImplemented", "listing buckets isn't supported")
		return
	}
	if key == "" {
		s.serveBucket(w, r, name)
		return
	}
	b := s.buckets[name]
	if b == nil {
		fail(w, r, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
		return
	}
	s.serveObject(w, r, b, key)
}

type lockConfig struct {
	XMLName           xml.Name `xml:"ObjectLockConfiguration"`
	ObjectLockEnabled string   `xml:"ObjectLockEnabled,omitempty"`
	Rule              *struct {
		DefaultRetention struct {
			Mode  string `xml:"Mode"`
			Days  int    `xml:"Days,omitempty"`
			Years int    `xml:"Years,omitempty"`
		} `xml:"DefaultRetention"`
	} `xml:"Rule,omitempty"`
}

func (s *Server) serveBucket(w http.ResponseWriter, r *http.Request, name string) {
	b := s.buckets[name]
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodHead:
		if b == nil {
			fail(w, r, http.StatusNotFound, "NoSuchBucket", "")
			return
		}
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodGet && q.Has("location"):
		if b == nil {
			fail(w, r, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
			return
		}
		writeXML(w, struct {
			XMLName xml.Name `xml:"LocationConstraint"`
			Region  string   `xml:",chardata"`
		}{Region: "us-east-1"})
	case r.Method == http.MethodPut && q.Has("object-lock"):
		if b == nil {
			fail(w, r, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
			return
		}
		if !b.lockEnabled {
			fail(w, r, http.StatusConflict, "InvalidBucketState", "Object Lock configuration cannot be enabled on existing buckets")
			return
		}
		var c lockConfig
		if err := xml.NewDecoder(r.Body).Decode(&c); err != nil || c.Rule == nil {
			fail(w, r, http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed")
			return
		}
		days := c.Rule.DefaultRetention.Days + 365*c.Rule.DefaultRetention.Years
		if m := c.Rule.DefaultRetention.Mode; (m != "COMPLIANCE" && m != "GOVERNANCE") || days <= 0 {
			fail(w, r, http.StatusBadRequest, "InvalidArgument", "a default retention needs a mode and a period")
			return
		}
		b.mode, b.days = c.Rule.DefaultRetention.Mode, days
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodGet && q.Has("object-lock"):
		if b == nil {
			fail(w, r, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
			return
		}
		if !b.lockEnabled {
			fail(w, r, http.StatusNotFound, "ObjectLockConfigurationNotFoundError", "Object Lock configuration does not exist for this bucket")
			return
		}
		c := lockConfig{ObjectLockEnabled: "Enabled"}
		if b.mode != "" {
			c.Rule = &struct {
				DefaultRetention struct {
					Mode  string `xml:"Mode"`
					Days  int    `xml:"Days,omitempty"`
					Years int    `xml:"Years,omitempty"`
				} `xml:"DefaultRetention"`
			}{}
			c.Rule.DefaultRetention.Mode, c.Rule.DefaultRetention.Days = b.mode, b.days
		}
		writeXML(w, c)
	case r.Method == http.MethodPut && len(q) == 0:
		if b != nil {
			fail(w, r, http.StatusConflict, "BucketAlreadyOwnedByYou", "Your previous request to create the named bucket succeeded")
			return
		}
		_, _ = io.Copy(io.Discard, r.Body) // CreateBucketConfiguration: one region here
		s.buckets[name] = &bucket{lockEnabled: strings.EqualFold(r.Header.Get("x-amz-bucket-object-lock-enabled"), "true"),
			objects: map[string][]*version{}}
		w.Header().Set("Location", "/"+name)
		w.WriteHeader(http.StatusOK)
	default:
		fail(w, r, http.StatusNotImplemented, "NotImplemented", "s3test doesn't support "+r.Method+" "+r.URL.String())
	}
}

func (s *Server) serveObject(w http.ResponseWriter, r *http.Request, b *bucket, key string) {
	q := r.URL.Query()
	switch r.Method {
	case http.MethodPut:
		if len(q) != 0 || r.Header.Get("x-amz-copy-source") != "" {
			fail(w, r, http.StatusNotImplemented, "NotImplemented", "s3test only stores plain PUTs")
			return
		}
		data, err := readPayload(r)
		if err != nil {
			fail(w, r, http.StatusBadRequest, "IncompleteBody", err.Error())
			return
		}
		sum := md5.Sum(data)
		if want := r.Header.Get("Content-MD5"); want != "" && want != base64.StdEncoding.EncodeToString(sum[:]) {
			fail(w, r, http.StatusBadRequest, "BadDigest", "The Content-MD5 you specified did not match what we received")
			return
		}
		if b.lockEnabled && r.Header.Get("Content-MD5") == "" && r.Header.Get("x-amz-checksum-crc32c") == "" &&
			r.Header.Get("x-amz-checksum-sha256") == "" && r.Header.Get("x-amz-checksum-crc32") == "" {
			fail(w, r, http.StatusBadRequest, "InvalidRequest", "Content-MD5 or a checksum is required for Object Lock buckets")
			return
		}
		s.seq++
		v := &version{id: fmt.Sprintf("v%08d", s.seq), etag: `"` + hex.EncodeToString(sum[:]) + `"`, data: data,
			contentType: r.Header.Get("Content-Type"), modified: s.now().UTC().Truncate(time.Second)}
		if b.mode != "" {
			v.retainUntil = s.now().Add(time.Duration(b.days) * 24 * time.Hour)
		}
		b.objects[key] = append(b.objects[key], v)
		w.Header().Set("ETag", v.etag)
		w.Header().Set("x-amz-version-id", v.id)
		w.WriteHeader(http.StatusOK)
	case http.MethodGet, http.MethodHead:
		v := find(b, key, q.Get("versionId"))
		if v == nil {
			fail(w, r, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
			return
		}
		h := w.Header()
		h.Set("ETag", v.etag)
		h.Set("x-amz-version-id", v.id)
		h.Set("Last-Modified", v.modified.Format(http.TimeFormat))
		h.Set("Accept-Ranges", "bytes")
		if v.contentType != "" {
			h.Set("Content-Type", v.contentType)
		}
		if !v.retainUntil.IsZero() {
			h.Set("x-amz-object-lock-mode", b.mode)
			h.Set("x-amz-object-lock-retain-until-date", v.retainUntil.UTC().Format(time.RFC3339))
		}
		body, status := v.data, http.StatusOK
		if rg := r.Header.Get("Range"); rg != "" && r.Method == http.MethodGet {
			from, to, ok := byteRange(rg, len(v.data))
			if !ok {
				fail(w, r, http.StatusRequestedRangeNotSatisfiable, "InvalidRange", "The requested range is not satisfiable")
				return
			}
			body, status = v.data[from:to+1], http.StatusPartialContent
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, to, len(v.data)))
		}
		h.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		if r.Method == http.MethodGet {
			_, _ = w.Write(body)
		}
	case http.MethodDelete:
		id := q.Get("versionId")
		if id == "" { // a delete marker on S3; here the key just goes
			delete(b.objects, key)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		vs := b.objects[key]
		for i, v := range vs {
			if v.id != id {
				continue
			}
			bypass := strings.EqualFold(r.Header.Get("x-amz-bypass-governance-retention"), "true")
			if v.retainUntil.After(s.now()) && (b.mode == "COMPLIANCE" || !bypass) {
				fail(w, r, http.StatusForbidden, "AccessDenied", "Access Denied because object protected by object lock.")
				return
			}
			b.objects[key] = append(vs[:i:i], vs[i+1:]...)
			w.Header().Set("x-amz-version-id", id)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNoContent) // S3 answers 204 for a missing version too
	default:
		fail(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource.")
	}
}

func find(b *bucket, key, id string) *version {
	vs := b.objects[key]
	if len(vs) == 0 {
		return nil
	}
	if id == "" {
		return vs[len(vs)-1]
	}
	for _, v := range vs {
		if v.id == id {
			return v
		}
	}
	return nil
}

// byteRange parses "bytes=a-b", "bytes=a-" or "bytes=-n".
func byteRange(h string, size int) (from, to int, ok bool) {
	spec, found := strings.CutPrefix(h, "bytes=")
	a, z, dash := strings.Cut(spec, "-")
	if !found || !dash || strings.Contains(spec, ",") {
		return 0, 0, false
	}
	var err error
	switch {
	case a == "":
		n, e := strconv.Atoi(z)
		from, to, err = size-n, size-1, e
	case z == "":
		from, err = strconv.Atoi(a)
		to = size - 1
	default:
		if from, err = strconv.Atoi(a); err == nil {
			to, err = strconv.Atoi(z)
		}
	}
	if to >= size {
		to = size - 1
	}
	return from, to, err == nil && from >= 0 && from <= to
}

// readPayload returns the body, decoding aws-chunked uploads (streaming
// SigV4), whose chunk signatures aren't checked.
func readPayload(r *http.Request) ([]byte, error) {
	if !strings.HasPrefix(r.Header.Get("x-amz-content-sha256"), "STREAMING-") {
		return io.ReadAll(r.Body)
	}
	var out bytes.Buffer
	br := bufio.NewReader(r.Body)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("chunk header: %w", err)
		}
		sizeHex, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		n, err := strconv.ParseInt(sizeHex, 16, 64)
		if err != nil {
			return nil, fmt.Errorf("chunk size %q: %w", sizeHex, err)
		}
		if n == 0 {
			return out.Bytes(), nil
		}
		if _, err := io.CopyN(&out, br, n); err != nil {
			return nil, fmt.Errorf("chunk body: %w", err)
		}
		if _, err := br.Discard(2); err != nil { // \r\n
			return nil, fmt.Errorf("chunk end: %w", err)
		}
	}
}
