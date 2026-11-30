// Command releasesign makes the signing key for Craterium releases and signs
// release.json in the release workflows.
//
//	go run ./tools/releasesign -genkey
//	    prints a new key pair: the private key goes into the GitHub Actions
//	    secret RELEASE_SIGNING_KEY (both repos, or the organization), the
//	    public key into pkg/selfupdate.TrustedKeys.
//
//	RELEASE_SIGNING_KEY=... go run ./tools/releasesign -project craterium \
//	    -version 1.2.3 -checksums dist/checksums.txt [-image ref@sha256:...] -out dist
//	    writes release.json and release.json.sig into -out.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Craterium/Craterium/pkg/selfupdate"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "releasesign:", err)
		os.Exit(1)
	}
}

func run() error {
	genkey := flag.Bool("genkey", false, "print a new key pair")
	project := flag.String("project", "", "craterium or craterium-agent")
	version := flag.String("version", "", "release version (a leading v is dropped)")
	checksums := flag.String("checksums", "", "path of checksums.txt")
	image := flag.String("image", "", "image by digest (optional)")
	out := flag.String("out", ".", "folder for release.json and release.json.sig")
	flag.Parse()

	if *genkey {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		fmt.Println("public key (pkg/selfupdate.TrustedKeys):")
		fmt.Println(" ", base64.StdEncoding.EncodeToString(pub))
		fmt.Println("private key (GitHub secret RELEASE_SIGNING_KEY; keep it nowhere else):")
		fmt.Println(" ", base64.StdEncoding.EncodeToString(priv))
		return nil
	}
	key := os.Getenv("RELEASE_SIGNING_KEY")
	if key == "" {
		return fmt.Errorf("RELEASE_SIGNING_KEY is not set")
	}
	if *project == "" || *version == "" || *checksums == "" {
		return fmt.Errorf("-project, -version and -checksums are required")
	}
	b, err := os.ReadFile(*checksums)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	m := selfupdate.Manifest{Project: *project, Version: strings.TrimPrefix(*version, "v"), ChecksumsSHA256: hex.EncodeToString(sum[:]), Image: *image}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	sig, err := selfupdate.Sign(data, key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, selfupdate.ManifestAsset), data, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(*out, selfupdate.SignatureAsset), []byte(sig+"\n"), 0o644)
}
