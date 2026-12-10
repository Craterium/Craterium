// Package s3 is a small client for S3-compatible object storage (AWS S3, MinIO,
// Garage, SeaweedFS, Backblaze B2, Cloudflare R2, ...): put (multipart for large
// files), get and delete, signed with AWS Signature Version 4. It covers what
// backups need and nothing else; see docs/decisions.md for why it is not minio-go.
package s3

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/progress"
)

// Config is an S3-compatible target.
type Config struct {
	// Endpoint is the service URL, e.g. https://s3.eu-central-1.amazonaws.com or
	// http://minio.lan:9000. Empty means AWS for Region.
	Endpoint  string
	Region    string // "us-east-1" when empty; most self-hosted servers accept any value
	Bucket    string
	AccessKey string
	SecretKey string
	// PathStyle puts the bucket in the path (endpoint/bucket/key) instead of the
	// host name (bucket.endpoint/key). Self-hosted servers usually need it.
	PathStyle bool
}

const (
	emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	maxParts    = 10000
	retries     = 3
)

// minPartSize is the multipart part size for files up to 640 GB (a variable for tests).
var minPartSize int64 = 64 << 20

// Client talks to one bucket.
type Client struct {
	cfg  Config
	base *url.URL
	hc   *http.Client
	now  func() time.Time
}

// Error is an error response from the server.
type Error struct {
	Status  int
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func (e *Error) Error() string {
	switch {
	case e.Code != "" && e.Message != "":
		return fmt.Sprintf("S3 %s: %s", e.Code, e.Message)
	case e.Code != "":
		return "S3 " + e.Code
	}
	return fmt.Sprintf("S3 returned HTTP %d", e.Status)
}

// IsNotFound reports whether err means the object does not exist.
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Code == "NoSuchKey")
}

// New checks the config and returns a client.
func New(cfg Config) (*Client, error) {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = "https://s3." + cfg.Region + ".amazonaws.com"
	}
	u, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.User != nil {
		return nil, errors.New("the endpoint must be an http or https URL such as https://s3.example.com")
	}
	if !validBucket(cfg.Bucket) {
		return nil, errors.New("the bucket name must be 3 to 63 lowercase letters, digits, dots or hyphens")
	}
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("the access key and the secret key are required")
	}
	if !cfg.PathStyle && strings.Contains(cfg.Bucket, ".") && u.Scheme == "https" {
		// bucket.with.dots.s3.example.com does not match a wildcard certificate
		return nil, errors.New("bucket names with dots need path-style addressing over HTTPS")
	}
	return &Client{cfg: cfg, base: u, hc: &http.Client{Timeout: 0}, now: time.Now}, nil
}

func validBucket(b string) bool {
	if len(b) < 3 || len(b) > 63 {
		return false
	}
	for _, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// objectURL is the URL of key (without query).
func (c *Client) objectURL(key string) *url.URL {
	u := *c.base
	p := strings.TrimRight(u.Path, "/")
	if c.cfg.PathStyle {
		p += "/" + c.cfg.Bucket
	} else {
		u.Host = c.cfg.Bucket + "." + u.Host
	}
	p += "/" + key
	u.Path = p
	u.RawPath = encodePath(p)
	return &u
}

// ---- operations ----

// Put uploads size bytes from r as key. Files larger than one part are sent as a
// multipart upload, which is aborted on failure. Every part is signed with its
// SHA-256, so the server rejects corrupted transfers.
func (c *Client) Put(ctx context.Context, key string, r io.ReaderAt, size int64) error {
	// the bytes sent go to the context's progress reporter, if any
	m := progress.FromContext(ctx, "Uploading to S3", progress.Bytes, size)
	sent := func(base int64) context.Context {
		if !m.Active() {
			return ctx
		}
		return context.WithValue(ctx, sentKey{}, func(n int64) { m.Set(base + n) })
	}
	part := partSize(size)
	if size <= part {
		m.Flush()
		_, err := c.do(sent(0), http.MethodPut, key, nil, nil, io.NewSectionReader(r, 0, size))
		if err == nil {
			m.Finish()
		}
		return err
	}
	res, err := c.do(ctx, http.MethodPost, key, url.Values{"uploads": {""}}, nil, nil)
	if err != nil {
		return err
	}
	var init struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(res, &init); err != nil || init.UploadID == "" {
		return fmt.Errorf("S3: could not start a multipart upload: %v", err)
	}
	type completedPart struct {
		PartNumber int    `xml:"PartNumber"`
		ETag       string `xml:"ETag"`
	}
	var parts []completedPart
	abort := func(err error) error {
		actx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = c.do(actx, http.MethodDelete, key, url.Values{"uploadId": {init.UploadID}}, nil, nil)
		return err
	}
	for n, off := 1, int64(0); off < size; n, off = n+1, off+part {
		q := url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {init.UploadID}}
		etag, err := c.doETag(sent(off), key, q, io.NewSectionReader(r, off, min(part, size-off)))
		if err != nil {
			return abort(fmt.Errorf("upload part %d: %w", n, err))
		}
		parts = append(parts, completedPart{n, etag})
	}
	body, _ := xml.Marshal(struct {
		XMLName xml.Name        `xml:"CompleteMultipartUpload"`
		Parts   []completedPart `xml:"Part"`
	}{Parts: parts})
	res, err = c.do(ctx, http.MethodPost, key, url.Values{"uploadId": {init.UploadID}}, nil, io.NewSectionReader(bytes.NewReader(body), 0, int64(len(body))))
	if err != nil {
		return abort(err)
	}
	// a 200 response can still carry an error
	if e := parseError(http.StatusOK, res); e != nil {
		return abort(e)
	}
	m.Finish()
	return nil
}

// sentKey carries a func(bytes sent of this request's body) for Put's progress.
type sentKey struct{}

// countBody counts what the HTTP client reads of a request body.
type countBody struct {
	r    io.Reader
	n    int64
	sent func(int64)
}

func (b *countBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += int64(n)
	if n > 0 {
		b.sent(b.n)
	}
	return n, err
}

func (b *countBody) Close() error { return nil }

func partSize(size int64) int64 {
	p := minPartSize
	if size > p*maxParts {
		p = (size/maxParts + 1<<20) &^ (1<<20 - 1)
	}
	return p
}

// Get opens key for reading. The caller closes the body.
func (c *Client) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	res, err := c.send(ctx, http.MethodGet, key, nil, nil, nil)
	if err != nil {
		return nil, 0, err
	}
	return res.Body, res.ContentLength, nil
}

// GetRange returns the object from byte off to its end (a Range request), so
// a reader can start in the middle of a large object. A server that ignores
// the range sends the whole object; the bytes before off are then skipped
// here.
func (c *Client) GetRange(ctx context.Context, key string, off int64) (io.ReadCloser, error) {
	if off <= 0 {
		r, _, err := c.Get(ctx, key)
		return r, err
	}
	res, err := c.send(ctx, http.MethodGet, key, nil, http.Header{"Range": {fmt.Sprintf("bytes=%d-", off)}}, nil)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusPartialContent {
		if _, err := io.CopyN(io.Discard, res.Body, off); err != nil {
			res.Body.Close()
			return nil, err
		}
	}
	return res.Body, nil
}

// Delete removes key. Deleting a missing key is not an error.
func (c *Client) Delete(ctx context.Context, key string) error {
	_, err := c.do(ctx, http.MethodDelete, key, nil, nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// Test writes, reads back and deletes a small object under prefix, which shows
// that the endpoint, the credentials and the bucket permissions work.
func (c *Client) Test(ctx context.Context, prefix string) error {
	key := strings.TrimLeft(strings.TrimRight(prefix, "/")+"/.craterium-test", "/")
	data := []byte("craterium " + c.now().UTC().Format(time.RFC3339Nano))
	if err := c.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	body, _, err := c.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	got, err := io.ReadAll(io.LimitReader(body, 1<<10))
	body.Close()
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	if !bytes.Equal(got, data) {
		return errors.New("read: the object came back different")
	}
	if err := c.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	return nil
}

// ---- transport ----

// do sends a request and returns the (small) response body.
func (c *Client) do(ctx context.Context, method, key string, q url.Values, hdr http.Header, body *io.SectionReader) ([]byte, error) {
	res, err := c.send(ctx, method, key, q, hdr, body)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return io.ReadAll(io.LimitReader(res.Body, 1<<20))
}

func (c *Client) doETag(ctx context.Context, key string, q url.Values, body *io.SectionReader) (string, error) {
	res, err := c.send(ctx, http.MethodPut, key, q, nil, body)
	if err != nil {
		return "", err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	res.Body.Close()
	etag := res.Header.Get("ETag")
	if etag == "" {
		return "", errors.New("S3: no ETag in the response")
	}
	return etag, nil
}

// send signs and sends a request, retrying network errors and 5xx responses. A
// body must be re-readable (a SectionReader), since it is hashed first and may be
// sent more than once. Non-2xx responses become *Error.
func (c *Client) send(ctx context.Context, method, key string, q url.Values, hdr http.Header, body *io.SectionReader) (*http.Response, error) {
	payload := emptySHA256
	if body != nil {
		h := sha256.New()
		if _, err := io.Copy(h, io.NewSectionReader(body, 0, body.Size())); err != nil {
			return nil, err
		}
		payload = hex.EncodeToString(h.Sum(nil))
	}
	var lastErr error
	for attempt := range retries {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * time.Second):
			}
		}
		u := c.objectURL(key)
		u.RawQuery = canonicalQuery(q)
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, err
		}
		if body != nil {
			newBody := func() io.ReadCloser { return io.NopCloser(io.NewSectionReader(body, 0, body.Size())) }
			if sent, ok := ctx.Value(sentKey{}).(func(int64)); ok {
				// a retry starts the count again
				newBody = func() io.ReadCloser { return &countBody{r: io.NewSectionReader(body, 0, body.Size()), sent: sent} }
			}
			req.Body = newBody()
			req.ContentLength = body.Size()
			req.GetBody = func() (io.ReadCloser, error) { return newBody(), nil }
		}
		for k, v := range hdr {
			req.Header[k] = v
		}
		c.sign(req, payload)
		res, err := c.hc.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			continue
		}
		if res.StatusCode/100 == 2 {
			return res, nil
		}
		b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		res.Body.Close()
		lastErr = parseError(res.StatusCode, b)
		if res.StatusCode < 500 {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

func parseError(status int, body []byte) error {
	var e Error
	if xml.Unmarshal(body, &e) != nil || e.Code == "" {
		if status/100 == 2 {
			return nil
		}
		return &Error{Status: status}
	}
	e.Status = status
	return &e
}

// ---- Signature Version 4 ----

func (c *Client) sign(req *http.Request, payloadHash string) {
	t := c.now().UTC()
	amzDate := t.Format("20060102T150405Z")
	date := t.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	names := []string{"host"}
	headers := map[string]string{"host": req.URL.Host}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		if lk == "authorization" || lk == "user-agent" {
			continue
		}
		names = append(names, lk)
		headers[lk] = strings.Join(strings.Fields(strings.Join(v, ",")), " ")
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, n := range names {
		ch.WriteString(n + ":" + headers[n] + "\n")
	}
	signed := strings.Join(names, ";")

	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := strings.Join([]string{req.Method, path, req.URL.RawQuery, ch.String(), signed, payloadHash}, "\n")
	scope := date + "/" + c.cfg.Region + "/s3/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])

	k := hmacSHA256([]byte("AWS4"+c.cfg.SecretKey), date)
	k = hmacSHA256(k, c.cfg.Region)
	k = hmacSHA256(k, "s3")
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.cfg.AccessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func hmacSHA256(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

// uriEncode escapes everything but the unreserved characters, as SigV4 requires.
func uriEncode(s string, keepSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' || (keepSlash && c == '/') {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func encodePath(p string) string { return uriEncode(p, true) }

// canonicalQuery is sorted by key with both sides escaped; it is used as the
// request's query too, so the signed and the sent query are byte for byte equal.
func canonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, false)+"="+uriEncode(v, false))
		}
	}
	return strings.Join(parts, "&")
}
