package notifier

import (
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/store"
)

// fields lists the settings of each channel type: config keys are shown
// again, secret keys are write-only.
var fields = map[string]struct{ config, secrets []string }{
	store.ChannelPanel:    {config: []string{"audience"}},
	store.ChannelDiscord:  {config: []string{"username"}, secrets: []string{"url"}},
	store.ChannelNtfy:     {config: []string{"server"}, secrets: []string{"topic", "token"}},
	store.ChannelWebhook:  {secrets: []string{"url", "hmac"}},
	store.ChannelEmail:    {config: []string{"host", "port", "security", "username", "from", "to"}, secrets: []string{"password"}},
	store.ChannelPushover: {config: []string{"device"}, secrets: []string{"token", "user"}},
}

// ChannelInput is a create or an edit from the API. Nil and missing fields
// keep their value; a secret that is missing or empty keeps the stored one,
// ClearSecrets removes them.
type ChannelInput struct {
	Name         *string           `json:"name"`
	Type         string            `json:"type"`
	Enabled      *bool             `json:"enabled"`
	Events       []string          `json:"events"`
	Servers      []string          `json:"servers"`
	AllowPrivate *bool             `json:"allow_private"`
	Config       map[string]string `json:"config"`
	Secrets      map[string]string `json:"secrets"`
	ClearSecrets []string          `json:"clear_secrets"`
}

var ntfyTopicRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Pushover keys (application token, user or group key) are 30 letters and
// digits; device names up to 25 of letters, digits, _ and -, comma separated.
var (
	pushoverKeyRe    = regexp.MustCompile(`^[A-Za-z0-9]{30}$`)
	pushoverDeviceRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,25}(,[A-Za-z0-9_-]{1,25})*$`)
)

// Apply merges in into c (a new channel when c.ID is empty) and validates it.
func Apply(c *store.NotifyChannel, in ChannelInput) error {
	if c.ID == "" {
		if _, ok := fields[in.Type]; !ok {
			return errors.New("unknown channel type")
		}
		c.Type, c.Enabled = in.Type, true
		c.Events, c.Servers = DefaultEvents(), []string{}
		c.Config, c.Secrets = map[string]string{}, map[string]string{}
	} else if in.Type != "" && in.Type != c.Type {
		return errors.New("the type of a channel cannot be changed")
	}
	f := fields[c.Type]
	if in.Name != nil {
		c.Name = strings.TrimSpace(*in.Name)
	}
	if in.Enabled != nil {
		c.Enabled = *in.Enabled
	}
	if in.AllowPrivate != nil {
		c.AllowPrivate = *in.AllowPrivate && c.Type != store.ChannelPanel
	}
	if in.Events != nil {
		ev := []string{}
		for _, t := range in.Events {
			if _, ok := Info(t); !ok || t == "test" {
				return fmt.Errorf("unknown event type %q", t)
			}
			if !slices.Contains(ev, t) {
				ev = append(ev, t)
			}
		}
		c.Events = ev
	}
	if in.Servers != nil {
		if len(in.Servers) > 1000 {
			return errors.New("too many servers")
		}
		c.Servers = slices.Compact(slices.Sorted(slices.Values(in.Servers)))
	}
	for k, v := range in.Config {
		if !slices.Contains(f.config, k) {
			return fmt.Errorf("unknown setting %q", k)
		}
		c.Config[k] = strings.TrimSpace(v)
	}
	for _, k := range in.ClearSecrets {
		delete(c.Secrets, k)
	}
	for k, v := range in.Secrets {
		if !slices.Contains(f.secrets, k) {
			return fmt.Errorf("unknown secret %q", k)
		}
		if v = strings.TrimSpace(v); v != "" {
			c.Secrets[k] = v
		}
	}
	return validate(c)
}

func validate(c *store.NotifyChannel) error {
	if c.Name == "" || len(c.Name) > 64 {
		return errors.New("give the channel a name (up to 64 characters)")
	}
	for k, v := range c.Config {
		if len(v) > 2000 || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%s: too long or more than one line", k)
		}
	}
	for k, v := range c.Secrets {
		if len(v) > 2000 || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%s: too long or more than one line", k)
		}
	}
	switch c.Type {
	case store.ChannelPanel:
		switch c.Config["audience"] {
		case "":
			c.Config["audience"] = "all"
		case "all", "admins":
		default:
			return errors.New("audience must be all or admins")
		}
	case store.ChannelDiscord:
		if c.Secrets["url"] == "" {
			return errors.New("enter the Discord webhook URL")
		}
		if err := CheckURL(c.Secrets["url"], c.AllowPrivate); err != nil {
			return fmt.Errorf("webhook URL: %w", err)
		}
	case store.ChannelWebhook:
		if c.Secrets["url"] == "" {
			return errors.New("enter the webhook URL")
		}
		if err := CheckURL(c.Secrets["url"], c.AllowPrivate); err != nil {
			return fmt.Errorf("webhook URL: %w", err)
		}
		if h := c.Secrets["hmac"]; h != "" && len(h) < 16 {
			return errors.New("the signing secret must have at least 16 characters")
		}
	case store.ChannelNtfy:
		if err := CheckURL(ntfyServer(c), c.AllowPrivate); err != nil {
			return fmt.Errorf("ntfy server: %w", err)
		}
		if !ntfyTopicRe.MatchString(c.Secrets["topic"]) {
			return errors.New("enter the ntfy topic (letters, digits, - and _)")
		}
	case store.ChannelPushover:
		if !pushoverKeyRe.MatchString(c.Secrets["token"]) {
			return errors.New("enter the API token of your Pushover application (30 letters and digits)")
		}
		if !pushoverKeyRe.MatchString(c.Secrets["user"]) {
			return errors.New("enter your Pushover user or group key (30 letters and digits)")
		}
		if d := strings.TrimSpace(c.Config["device"]); d != "" && !pushoverDeviceRe.MatchString(d) {
			return errors.New("device names are letters, digits, _ and -, separated by commas")
		}
	case store.ChannelEmail:
		host := c.Config["host"]
		if host == "" {
			return errors.New("enter the SMTP server")
		}
		if strings.ContainsAny(host, "/:@ ") && !strings.HasPrefix(host, "[") {
			return errors.New("the SMTP server is a host name or address, without port or scheme")
		}
		if err := checkHost(host, c.AllowPrivate); err != nil {
			return fmt.Errorf("SMTP server: %w", err)
		}
		switch c.Config["security"] {
		case "":
			c.Config["security"] = SMTPStartTLS
		case SMTPStartTLS, SMTPTLS:
		case SMTPNone:
			if !c.AllowPrivate {
				return errors.New("unencrypted SMTP only to private network targets: allow them, or use STARTTLS or TLS")
			}
		default:
			return errors.New("security must be starttls, tls or none")
		}
		if c.Config["port"] == "" {
			c.Config["port"] = map[string]string{SMTPStartTLS: "587", SMTPTLS: "465", SMTPNone: "25"}[c.Config["security"]]
		}
		if p, err := strconv.Atoi(c.Config["port"]); err != nil || p < 1 || p > 65535 {
			return errors.New("the SMTP port must be a number from 1 to 65535")
		}
		if _, err := mail.ParseAddress(c.Config["from"]); err != nil {
			return errors.New("enter a valid sender address")
		}
		to, err := recipients(c)
		if err != nil {
			return errors.New("enter at least one valid recipient (comma separated)")
		}
		if len(to) > 20 {
			return errors.New("at most 20 recipients")
		}
	}
	return nil
}

// ---- what the API shows ----

// SecretView says whether a secret is stored, never its value.
type SecretView struct {
	Set  bool   `json:"set"`
	Hint string `json:"hint,omitempty"`
}

// ChannelView is a channel as admins see it.
type ChannelView struct {
	ID           string                `json:"id"`
	Name         string                `json:"name"`
	Type         string                `json:"type"`
	Enabled      bool                  `json:"enabled"`
	Events       []string              `json:"events"`
	Servers      []string              `json:"servers"`
	AllowPrivate bool                  `json:"allow_private"`
	Config       map[string]string     `json:"config"`
	Secrets      map[string]SecretView `json:"secrets"`

	LastAttemptAt *time.Time `json:"last_attempt_at"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastError     string     `json:"last_error"`
	LastErrorAt   *time.Time `json:"last_error_at"`
	Sent          int        `json:"sent"`
	Failed        int        `json:"failed"`
	// Queued: deliveries waiting or being retried right now.
	Queued int `json:"queued"`
}

// View masks the secrets of c.
func View(c *store.NotifyChannel) ChannelView {
	v := ChannelView{
		ID: c.ID, Name: c.Name, Type: c.Type, Enabled: c.Enabled, Events: c.Events, Servers: c.Servers,
		AllowPrivate: c.AllowPrivate, Config: map[string]string{}, Secrets: map[string]SecretView{},
		LastAttemptAt: c.LastAttemptAt, LastSuccessAt: c.LastSuccessAt, LastError: c.LastError, LastErrorAt: c.LastErrorAt,
		Sent: c.Sent, Failed: c.Failed,
	}
	f := fields[c.Type]
	for _, k := range f.config {
		v.Config[k] = c.Config[k]
	}
	if c.Type == store.ChannelNtfy && v.Config["server"] == "" {
		v.Config["server"] = "https://ntfy.sh"
	}
	for _, k := range f.secrets {
		sv := SecretView{Set: c.Secrets[k] != ""}
		if sv.Set && k == "url" {
			if u, err := url.Parse(c.Secrets[k]); err == nil {
				sv.Hint = u.Scheme + "://" + u.Host + "/…"
			}
		}
		v.Secrets[k] = sv
	}
	return v
}
