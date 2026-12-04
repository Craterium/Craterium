package phpmyadmin

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

const (
	// Image is the official phpMyAdmin image, pinned.
	Image = "phpmyadmin:5.2.3"
	// ContainerName is the panel's phpMyAdmin container.
	ContainerName = "craterium-phpmyadmin"
	// Network is the bridge the phpMyAdmin container publishes its port from.
	// It also joins serverdb.AdminNetwork, where it reaches the databases.
	Network = "craterium-pma"

	labelPMA    = "app.craterium.phpmyadmin"
	labelConfig = "app.craterium.phpmyadmin.config"
	memoryMB    = 256

	// confPath and signonPath are where the two files are mounted. The image
	// includes every /etc/phpmyadmin/conf.d/*.php after its own config.
	confPath   = "/etc/phpmyadmin/conf.d/craterium.php"
	signonPath = "/var/www/html/craterium-signon.php"
	// SignonSession is the PHP session phpMyAdmin reads the credentials from.
	SignonSession = "CrateriumSignon"
)

// configPHP configures phpMyAdmin: one server, signon authentication only,
// no arbitrary servers, no root, short cookies. The secrets come from the
// container's environment, so the mounted files hold none.
//
//go:embed craterium.php
var configPHP []byte

// signonPHP stores the credentials the gate sends in the signon session. It
// answers only the gate (shared secret in a header); the gate never proxies
// browser requests to it.
//
//go:embed signon.php
var signonPHP []byte

// secrets are made once and kept in the panel's settings.
type secrets struct {
	Signon   string `json:"signon"`   // the X-Craterium-Signon header of the gate's signon call
	Blowfish string `json:"blowfish"` // phpMyAdmin's cookie encryption secret (32 characters)
}

// containerConfig is the phpMyAdmin container. publish: its port 80 is
// published on the host's 127.0.0.1 at a port Docker picks (the gate dials
// it there); without it the gate reaches the container on Network.
func containerConfig(hostDir, absoluteURI string, sec secrets, publish bool) dockerapi.ContainerConfig {
	cfg := dockerapi.ContainerConfig{
		Image: Image,
		Env: []string{
			"PMA_ABSOLUTE_URI=" + absoluteURI + "/",
			"CRATERIUM_SIGNON_SECRET=" + sec.Signon,
			"CRATERIUM_BLOWFISH=" + sec.Blowfish,
			"HIDE_PHP_VERSION=1",
			"UPLOAD_LIMIT=64M",
		},
		Labels: map[string]string{labelPMA: "1"},
		HostConfig: dockerapi.HostConfig{
			Binds: []string{
				filepath.Join(hostDir, "craterium.php") + ":" + confPath + ":ro",
				filepath.Join(hostDir, "signon.php") + ":" + signonPath + ":ro",
			},
			Memory:     memoryMB << 20,
			MemorySwap: memoryMB << 20,
			PidsLimit:  256,
			// Apache starts as root, binds port 80 and switches to www-data; the
			// entrypoint writes its config secret once
			CapDrop:       []string{"ALL"},
			CapAdd:        []string{"CHOWN", "SETUID", "SETGID", "NET_BIND_SERVICE", "DAC_OVERRIDE", "FOWNER"},
			SecurityOpt:   []string{"no-new-privileges:true"},
			LogConfig:     &dockerapi.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "2"}},
			RestartPolicy: &dockerapi.RestartPolicy{Name: "unless-stopped"},
			NetworkMode:   Network,
		},
		Healthcheck: &dockerapi.Healthcheck{
			Test:     []string{"CMD-SHELL", "php -r 'exit(@file_get_contents(\"http://127.0.0.1/robots.txt\") === false ? 1 : 0);'"},
			Interval: 30 * time.Second, Timeout: 5 * time.Second, StartPeriod: 20 * time.Second, Retries: 3,
		},
	}
	if publish {
		cfg.ExposedPorts = map[string]struct{}{"80/tcp": {}}
		cfg.HostConfig.PortBindings = map[string][]dockerapi.PortBinding{"80/tcp": {{HostIP: "127.0.0.1", HostPort: ""}}}
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%s|%s|%s|%t|", Image, hostDir, absoluteURI, sec.Signon, sec.Blowfish, publish)
	h.Write(configPHP)
	h.Write(signonPHP)
	cfg.Labels[labelConfig] = hex.EncodeToString(h.Sum(nil)[:8])
	return cfg
}
