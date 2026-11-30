// Package selfupdate updates the panel and the agent from their GitHub
// releases. A release is trusted only if its release.json is signed with one
// of the project's ed25519 release keys (TrustedKeys); release.json names the
// sha256 of checksums.txt, which names the sha256 of every archive, and the
// digest of the container image. Anything that does not check out is refused.
package selfupdate

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// TrustedKeys are the base64 ed25519 public keys release.json may be signed
// with. Empty: this build cannot update itself (it says so).
var TrustedKeys = []string{
	"CInGns0jOIgdanzHdFTJoGa7lkZ0Y0cgpw/329v5TU4=", // Craterium release key, 2026-11-30
}

// Manifest is release.json.
type Manifest struct {
	Project         string `json:"project"` // craterium, craterium-agent
	Version         string `json:"version"` // without the leading v
	ChecksumsSHA256 string `json:"checksums_sha256"`
	// Image is the multi-arch image by digest, e.g. ghcr.io/craterium/craterium@sha256:...
	Image string `json:"image,omitempty"`
}

// Asset names in a release.
const (
	ManifestAsset  = "release.json"
	SignatureAsset = "release.json.sig" // base64 ed25519 signature of release.json
	ChecksumsAsset = "checksums.txt"
)

var (
	ErrNoKeys       = errors.New("this build has no release key, so it cannot update itself; update it by hand")
	ErrBadSignature = errors.New("release.json is not signed by a Craterium release key")
)

// VerifyManifest checks the signature of release.json and decodes it.
func VerifyManifest(data, sig []byte, keys []string) (*Manifest, error) {
	if len(keys) == 0 {
		return nil, ErrNoKeys
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return nil, ErrBadSignature
	}
	ok := false
	for _, k := range keys {
		pub, err := base64.StdEncoding.DecodeString(k)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			continue
		}
		if ed25519.Verify(ed25519.PublicKey(pub), data, raw) {
			ok = true
			break
		}
	}
	if !ok {
		return nil, ErrBadSignature
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("release.json: %w", err)
	}
	if m.Project == "" || m.Version == "" || len(m.ChecksumsSHA256) != 64 {
		return nil, errors.New("release.json is incomplete")
	}
	return &m, nil
}

// Sign signs release.json with a base64 private key (see tools/releasesign).
func Sign(data []byte, privateKey string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(privateKey))
	if err != nil || len(raw) != ed25519.PrivateKeySize {
		return "", errors.New("the private key is not a base64 ed25519 key")
	}
	return base64.StdEncoding.EncodeToString(ed25519.Sign(ed25519.PrivateKey(raw), data)), nil
}
