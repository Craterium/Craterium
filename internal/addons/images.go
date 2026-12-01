package addons

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// The browser never loads images from Modrinth or Hangar itself (the panel
// promises no third-party requests): icons and description images on their
// CDNs go through ImagePath, everything else is shown as a link.

// ImagePath is the panel endpoint that serves proxied images.
const ImagePath = "/api/v1/addons/image"

// ImageHosts are the CDNs images are proxied from.
var ImageHosts = []string{"cdn.modrinth.com", "cdn-raw.modrinth.com", "hangarcdn.papermc.io"}

const (
	maxImage      = 4 << 20
	maxImageCache = 48 << 20
	imageTTL      = 12 * time.Hour
)

// ImageURL returns the panel path that proxies raw, or "" when raw is not an
// https image on one of ImageHosts.
func ImageURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || imageAllowed(u) != nil {
		return ""
	}
	return ImagePath + "?" + url.Values{"url": {u.String()}}.Encode()
}

func imageAllowed(u *url.URL) error {
	if u.Scheme != "https" || u.User != nil || !slices.Contains(ImageHosts, strings.ToLower(u.Hostname())) {
		return errors.New("not an allowed image address")
	}
	return nil
}

// Images fetches and caches proxied images.
type Images struct {
	client *http.Client
	ua     string

	mu    sync.Mutex
	cache map[string]*cachedImage
	size  int
}

type cachedImage struct {
	body  []byte
	ctype string
	at    time.Time
}

// NewImages makes the proxy; ua is sent upstream.
func NewImages(ua string) *Images {
	im := &Images{ua: ua, cache: map[string]*cachedImage{}}
	im.client = &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return imageAllowed(r.URL)
		},
	}
	return im
}

// SetHTTPClient replaces the HTTP client (tests); redirects stay checked.
func (im *Images) SetHTTPClient(h *http.Client) {
	c := *h
	c.CheckRedirect = im.client.CheckRedirect
	im.client = &c
}

// allowedTypes are served; SVG is not (it can carry script when opened directly).
var allowedTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// Get returns an image by its original URL.
func (im *Images) Get(ctx context.Context, raw string) ([]byte, string, error) {
	u, err := url.Parse(raw)
	if err != nil || imageAllowed(u) != nil {
		return nil, "", ErrNotFound
	}
	key := u.String()
	im.mu.Lock()
	if e := im.cache[key]; e != nil && time.Since(e.at) < imageTTL {
		im.mu.Unlock()
		return e.body, e.ctype, nil
	}
	im.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", im.ua)
	req.Header.Set("Accept", strings.Join(allowedTypes, ", "))
	resp, err := im.client.Do(req)
	if err != nil {
		return nil, "", &Error{Status: http.StatusBadGateway, Message: "The image could not be loaded."}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxImage {
		return nil, "", &Error{Status: http.StatusBadGateway, Message: "The image could not be loaded."}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxImage+1))
	if err != nil || len(body) > maxImage {
		return nil, "", &Error{Status: http.StatusBadGateway, Message: "The image is too large."}
	}
	// trust the bytes, not the upstream header
	ctype := http.DetectContentType(body)
	if !slices.Contains(allowedTypes, ctype) {
		return nil, "", &Error{Status: http.StatusUnsupportedMediaType, Message: "Not a supported image."}
	}
	im.put(key, &cachedImage{body: body, ctype: ctype, at: time.Now()})
	return body, ctype, nil
}

func (im *Images) put(key string, e *cachedImage) {
	im.mu.Lock()
	defer im.mu.Unlock()
	if old := im.cache[key]; old != nil {
		im.size -= len(old.body)
	}
	im.cache[key] = e
	im.size += len(e.body)
	for im.size > maxImageCache && len(im.cache) > 1 {
		// drop the oldest entry
		var oldest string
		var at time.Time
		for k, v := range im.cache {
			if k != key && (oldest == "" || v.at.Before(at)) {
				oldest, at = k, v.at
			}
		}
		im.size -= len(im.cache[oldest].body)
		delete(im.cache, oldest)
	}
}

// ServeHTTP answers GET ?url=<original image URL>.
func (im *Images) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, ctype, err := im.Get(r.Context(), r.URL.Query().Get("url"))
	if err != nil {
		status := http.StatusBadGateway
		var e *Error
		if errors.As(err, &e) {
			status = e.Status
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "private, max-age=86400")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	w.Write(body)
}
