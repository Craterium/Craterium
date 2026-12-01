package players

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Heads renders the 8x8 face of a player's skin on the panel, so the browser
// never talks to Mojang or a skin service: the panel asks Mojang's session
// server for the profile, downloads the skin from textures.minecraft.net and
// crops the face and hat layer. Results are cached in memory.
type Heads struct {
	// Session is the profile endpoint; tests point it at a fake.
	Session string
	// TextureHosts are the hosts skins may be downloaded from.
	TextureHosts []string
	Client       *http.Client

	mu    sync.Mutex
	cache map[string]headHit
}

type headHit struct {
	png []byte // nil: no skin (default skin, unknown profile)
	at  time.Time
}

const (
	headTTL     = 6 * time.Hour
	headMissTTL = 30 * time.Minute
	maxHeads    = 4096
	maxSkin     = 1 << 20
)

// ErrNoSkin: the profile has no custom skin, does not exist, or is an
// offline-mode UUID. The browser draws a placeholder instead.
var ErrNoSkin = errors.New("no skin")

func NewHeads() *Heads {
	return &Heads{
		Session:      "https://sessionserver.mojang.com/session/minecraft/profile/",
		TextureHosts: []string{"textures.minecraft.net"},
		Client:       &http.Client{Timeout: 8 * time.Second},
		cache:        map[string]headHit{},
	}
}

// Head returns the PNG of the face of uuid (dashed or not).
func (h *Heads) Head(ctx context.Context, uuid string) ([]byte, error) {
	id := NormalizeUUID(uuid)
	// only Mojang accounts (version 4) have skins; offline-mode UUIDs are version 3
	if id == "" || id[14] != '4' {
		return nil, ErrNoSkin
	}
	h.mu.Lock()
	if hit, ok := h.cache[id]; ok && (time.Since(hit.at) < headTTL && hit.png != nil || time.Since(hit.at) < headMissTTL) {
		h.mu.Unlock()
		if hit.png == nil {
			return nil, ErrNoSkin
		}
		return hit.png, nil
	}
	h.mu.Unlock()

	img, err := h.fetch(ctx, strings.ReplaceAll(id, "-", ""))
	if err != nil && !errors.Is(err, ErrNoSkin) {
		return nil, err // network trouble: not cached
	}
	h.mu.Lock()
	if len(h.cache) >= maxHeads {
		clear(h.cache)
	}
	h.cache[id] = headHit{png: img, at: time.Now()}
	h.mu.Unlock()
	if img == nil {
		return nil, ErrNoSkin
	}
	return img, nil
}

func (h *Heads) get(ctx context.Context, u string, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	res, err := h.Client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, limit))
	return b, res.StatusCode, err
}

func (h *Heads) fetch(ctx context.Context, id string) ([]byte, error) {
	body, status, err := h.get(ctx, h.Session+id, 64<<10)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent || status == http.StatusNotFound {
		return nil, ErrNoSkin
	}
	if status != http.StatusOK {
		return nil, errors.New("session server answered " + http.StatusText(status))
	}
	var prof struct {
		Properties []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &prof); err != nil {
		return nil, err
	}
	skinURL := ""
	for _, p := range prof.Properties {
		if p.Name != "textures" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(p.Value)
		if err != nil {
			return nil, err
		}
		var tex struct {
			Textures struct {
				Skin struct {
					URL string `json:"url"`
				} `json:"SKIN"`
			} `json:"textures"`
		}
		if err := json.Unmarshal(raw, &tex); err != nil {
			return nil, err
		}
		skinURL = tex.Textures.Skin.URL
	}
	if skinURL == "" {
		return nil, ErrNoSkin // the default Steve/Alex skin
	}
	u, err := url.Parse(skinURL)
	if err != nil {
		return nil, err
	}
	allowed := false
	for _, host := range h.TextureHosts {
		allowed = allowed || strings.EqualFold(u.Host, host)
	}
	if !allowed {
		return nil, errors.New("skin is not on " + strings.Join(h.TextureHosts, ", "))
	}
	if strings.EqualFold(u.Host, "textures.minecraft.net") {
		u.Scheme = "https" // the profile says http
	}
	skin, status, err := h.get(ctx, u.String(), maxSkin)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New("skin download answered " + http.StatusText(status))
	}
	return Face(skin)
}

// Face crops the 8x8 face of a skin PNG (64x64 or legacy 64x32) and lays the
// hat layer over it.
func Face(skin []byte) ([]byte, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(skin))
	if err != nil {
		return nil, err
	}
	if cfg.Width != 64 || (cfg.Height != 64 && cfg.Height != 32) {
		return nil, errors.New("not a skin")
	}
	src, err := png.Decode(bytes.NewReader(skin))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	face := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	draw.Draw(face, face.Bounds(), src, b.Min.Add(image.Pt(8, 8)), draw.Src)
	for y := range 8 {
		for x := range 8 {
			face.Set(x, y, opaque(face.At(x, y)))
		}
	}
	if hasTransparency(src, image.Rect(32, 0, 64, 32).Add(b.Min)) {
		draw.Draw(face, face.Bounds(), src, b.Min.Add(image.Pt(40, 8)), draw.Over)
	}
	var out bytes.Buffer
	if err := png.Encode(&out, face); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// hasTransparency is Minecraft's "Notch hack": old skins fill the unused hat
// area with an opaque color, and the game ignores a hat layer without any
// transparent pixel.
func hasTransparency(img image.Image, r image.Rectangle) bool {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a < 0x8000 {
				return true
			}
		}
	}
	return false
}

func opaque(c color.Color) color.Color {
	n := color.NRGBAModel.Convert(c).(color.NRGBA)
	n.A = 255
	return n
}
