package s3

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The "GET Object" example from the AWS Signature Version 4 documentation.
func TestSignatureV4KnownAnswer(t *testing.T) {
	c, err := New(Config{Endpoint: "https://s3.amazonaws.com", Bucket: "examplebucket",
		AccessKey: "AKIAIOSFODNN7EXAMPLE", SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) }
	req, _ := http.NewRequest("GET", c.objectURL("test.txt").String(), nil)
	req.Header.Set("Range", "bytes=0-9")
	c.sign(req, emptySHA256)
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, " +
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := req.Header.Get("Authorization"); got != want {
		t.Errorf("Authorization\n got %s\nwant %s", got, want)
	}
	if req.URL.Host != "examplebucket.s3.amazonaws.com" {
		t.Errorf("virtual-hosted URL: %s", req.URL)
	}
}

func TestConfigChecks(t *testing.T) {
	ok := Config{Endpoint: "http://minio:9000", Bucket: "backups", AccessKey: "a", SecretKey: "b", PathStyle: true}
	if _, err := New(ok); err != nil {
		t.Fatal(err)
	}
	for _, mut := range []func(*Config){
		func(c *Config) { c.Endpoint = "ftp://x" },
		func(c *Config) { c.Endpoint = "http://u:p@x" },
		func(c *Config) { c.Bucket = "Upper" },
		func(c *Config) { c.Bucket = "ab" },
		func(c *Config) { c.SecretKey = "" },
		func(c *Config) { c.Endpoint, c.Bucket, c.PathStyle = "https://s3.example.com", "with.dots", false },
	} {
		c := ok
		mut(&c)
		if _, err := New(c); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func TestPathStyleURL(t *testing.T) {
	c, _ := New(Config{Endpoint: "http://garage.lan:3900/", Bucket: "mcb", AccessKey: "a", SecretKey: "b", PathStyle: true})
	if got := c.objectURL("p/srv 1/a+b.tar.zst").String(); got != "http://garage.lan:3900/mcb/p/srv%201/a%2Bb.tar.zst" {
		t.Errorf("got %s", got)
	}
}

// fakeS3 keeps objects in memory, implements multipart uploads and checks that
// every request is signed and the payload hash matches the body.
type fakeS3 struct {
	mu       sync.Mutex
	objects  map[string][]byte
	uploads  map[string]map[int][]byte
	aborted  int
	failPart int
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=key/") {
		w.WriteHeader(403)
		return
	}
	body, _ := io.ReadAll(r.Body)
	if r.Header.Get("X-Amz-Content-Sha256") != sha(body) {
		w.WriteHeader(400)
		io.WriteString(w, "<Error><Code>XAmzContentSHA256Mismatch</Code></Error>")
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	q := r.URL.Query()
	switch {
	case r.Method == "POST" && q.Has("uploads"):
		id := "up" + strconv.Itoa(len(f.uploads))
		f.uploads[id] = map[int][]byte{}
		io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>"+id+"</UploadId></InitiateMultipartUploadResult>")
	case r.Method == "PUT" && q.Has("uploadId"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		if n == f.failPart {
			w.WriteHeader(403)
			io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>no</Message></Error>")
			return
		}
		f.uploads[q.Get("uploadId")][n] = body
		w.Header().Set("ETag", `"etag`+strconv.Itoa(n)+`"`)
	case r.Method == "POST" && q.Has("uploadId"):
		var done struct {
			Parts []struct {
				PartNumber int
				ETag       string
			} `xml:"Part"`
		}
		xml.Unmarshal(body, &done)
		parts := f.uploads[q.Get("uploadId")]
		var all []byte
		var nums []int
		for n := range parts {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		if len(nums) != len(done.Parts) {
			io.WriteString(w, "<Error><Code>InvalidPart</Code></Error>")
			return
		}
		for _, n := range nums {
			all = append(all, parts[n]...)
		}
		f.objects[key] = all
		delete(f.uploads, q.Get("uploadId"))
	case r.Method == "DELETE" && q.Has("uploadId"):
		delete(f.uploads, q.Get("uploadId"))
		f.aborted++
		w.WriteHeader(204)
	case r.Method == "PUT":
		f.objects[key] = body
	case r.Method == "GET":
		b, ok := f.objects[key]
		if !ok {
			w.WriteHeader(404)
			io.WriteString(w, "<Error><Code>NoSuchKey</Code></Error>")
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Write(b)
	case r.Method == "DELETE":
		delete(f.objects, key)
		w.WriteHeader(204)
	}
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func newFake(t *testing.T) (*fakeS3, *Client) {
	f := &fakeS3{objects: map[string][]byte{}, uploads: map[string]map[int][]byte{}}
	ts := httptest.NewServer(f)
	t.Cleanup(ts.Close)
	c, err := New(Config{Endpoint: ts.URL, Bucket: "bucket", AccessKey: "key", SecretKey: "secret", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func TestPutGetDeleteMultipart(t *testing.T) {
	old := minPartSize
	minPartSize = 1 << 10
	t.Cleanup(func() { minPartSize = old })
	f, c := newFake(t)
	ctx := context.Background()

	data := make([]byte, 5<<10+123)
	rand.Read(data)
	if err := c.Put(ctx, "srv/a.tar.zst", bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.objects["srv/a.tar.zst"], data) {
		t.Fatal("multipart object differs")
	}
	body, n, err := c.Get(ctx, "srv/a.tar.zst")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(body)
	body.Close()
	if n != int64(len(data)) || !bytes.Equal(got, data) {
		t.Fatalf("get differs: n=%d len=%d got=%d", n, len(data), len(got))
	}
	if err := c.Delete(ctx, "srv/a.tar.zst"); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, "srv/a.tar.zst"); err != nil {
		t.Errorf("deleting a missing key: %v", err)
	}
	if _, _, err := c.Get(ctx, "srv/a.tar.zst"); !IsNotFound(err) {
		t.Errorf("get after delete: %v", err)
	}

	// a failing part aborts the upload
	f.failPart = 3
	err = c.Put(ctx, "srv/b.tar.zst", bytes.NewReader(data), int64(len(data)))
	if err == nil || !strings.Contains(err.Error(), "AccessDenied") || f.aborted != 1 || len(f.uploads) != 0 {
		t.Errorf("failed part: err %v, aborted %d, open uploads %d", err, f.aborted, len(f.uploads))
	}
	f.failPart = 0

	if err := c.Test(ctx, "/backups/"); err != nil {
		t.Fatal(err)
	}
	if len(f.objects) != 0 {
		t.Errorf("Test left objects: %v", f.objects)
	}
}

func TestPartSize(t *testing.T) {
	if partSize(1<<30) != 64<<20 {
		t.Error("small file")
	}
	big := int64(2) << 40 // 2 TB
	p := partSize(big)
	if p%(1<<20) != 0 || (big+p-1)/p > maxParts {
		t.Errorf("part size %d for 2 TB", p)
	}
}
