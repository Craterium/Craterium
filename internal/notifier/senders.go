package notifier

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
)

// Message is an event made ready to send.
type Message struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	Severity   notify.Severity `json:"severity"`
	Title      string          `json:"title"`
	Body       string          `json:"message"`
	ServerID   string          `json:"server_id,omitempty"`
	ServerName string          `json:"server_name,omitempty"`
	NodeID     string          `json:"node_id,omitempty"`
	NodeName   string          `json:"node_name,omitempty"`
	Subject    string          `json:"subject,omitempty"`
	Link       string          `json:"link,omitempty"`
	// Count is how many events this message stands for (coalesced).
	Count    int       `json:"count"`
	At       time.Time `json:"at"`
	Instance string    `json:"instance"`
}

// sendError says whether a failed delivery is worth retrying.
type sendError struct {
	err        error
	permanent  bool
	retryAfter time.Duration
}

func (e *sendError) Error() string { return e.err.Error() }
func (e *sendError) Unwrap() error { return e.err }

func permanent(err error) error { return &sendError{err: err, permanent: true} }

// postJSON sends body and classifies the answer. It never puts the URL in an
// error: webhook URLs carry their token.
func postJSON(ctx context.Context, c *http.Client, target string, body []byte, header http.Header) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return permanent(errors.New("invalid URL"))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Craterium-Notifier/1")
	for k, v := range header {
		req.Header[k] = v
	}
	host := req.URL.Host
	res, err := c.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if errors.Is(err, ErrBlocked) {
			return permanent(fmt.Errorf("%s: %w", host, err))
		}
		return fmt.Errorf("%s: %v", host, err)
	}
	defer res.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(res.Body, 512))
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	msg := fmt.Errorf("%s answered %s%s", host, res.Status, describeBody(snippet))
	switch {
	case res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusRequestTimeout || res.StatusCode >= 500:
		e := &sendError{err: msg}
		if s, err := strconv.ParseFloat(res.Header.Get("Retry-After"), 64); err == nil && s > 0 {
			e.retryAfter = time.Duration(s * float64(time.Second))
		}
		return e
	default:
		return permanent(msg)
	}
}

func describeBody(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if s == "" {
		return ""
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return ": " + s
}

// ---- Discord ----

var severityColor = map[notify.Severity]int{
	notify.Info: 0x74AEE0, notify.Success: 0x4CC3A5, notify.Warning: 0xE8C547, notify.Error: 0xF0674F,
}

func discordPayload(c *store.NotifyChannel, m Message) []byte {
	type field struct {
		Name   string `json:"name"`
		Value  string `json:"value"`
		Inline bool   `json:"inline"`
	}
	embed := map[string]any{
		"title":       clip(m.Title, 256),
		"description": clip(m.Body, 3000),
		"color":       severityColor[m.Severity],
		"timestamp":   m.At.UTC().Format(time.RFC3339),
		"footer":      map[string]string{"text": clip(m.Instance, 200)},
	}
	if strings.HasPrefix(m.Link, "https://") || strings.HasPrefix(m.Link, "http://") {
		embed["url"] = m.Link
	}
	var fields []field
	if m.ServerName != "" {
		fields = append(fields, field{"Server", clip(m.ServerName, 200), true})
	}
	if m.NodeName != "" {
		fields = append(fields, field{"Node", clip(m.NodeName, 200), true})
	}
	if m.Count > 1 {
		fields = append(fields, field{"Times", strconv.Itoa(m.Count), true})
	}
	if len(fields) > 0 {
		embed["fields"] = fields
	}
	name := c.Config["username"]
	if name == "" {
		name = "Craterium"
	}
	b, _ := json.Marshal(map[string]any{
		"username": clip(name, 80),
		"embeds":   []any{embed},
		// never ping @everyone or roles from event text
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	return b
}

func (s *Service) sendDiscord(ctx context.Context, c *store.NotifyChannel, m Message) error {
	return postJSON(ctx, s.client(c.AllowPrivate), c.Secrets["url"], discordPayload(c, m), nil)
}

// ---- ntfy ----

var ntfyPriority = map[notify.Severity]int{notify.Info: 3, notify.Success: 3, notify.Warning: 4, notify.Error: 5}
var ntfyTag = map[notify.Severity]string{notify.Info: "information_source", notify.Success: "white_check_mark", notify.Warning: "warning", notify.Error: "rotating_light"}

func ntfyServer(c *store.NotifyChannel) string {
	if v := strings.TrimRight(strings.TrimSpace(c.Config["server"]), "/"); v != "" {
		return v
	}
	return "https://ntfy.sh"
}

func (s *Service) sendNtfy(ctx context.Context, c *store.NotifyChannel, m Message) error {
	// a coalesced summary says how often in its body already
	body := m.Body
	if body == "" {
		body = m.Title
	}
	p := map[string]any{
		"topic":    c.Secrets["topic"],
		"title":    clip(m.Title, 250),
		"message":  clip(body, 3500),
		"priority": ntfyPriority[m.Severity],
		"tags":     []string{ntfyTag[m.Severity]},
	}
	if strings.HasPrefix(m.Link, "https://") || strings.HasPrefix(m.Link, "http://") {
		p["click"] = m.Link
	}
	b, _ := json.Marshal(p)
	h := http.Header{}
	if t := c.Secrets["token"]; t != "" {
		h.Set("Authorization", "Bearer "+t)
	}
	// JSON publishing goes to the server's root URL
	return postJSON(ctx, s.client(c.AllowPrivate), ntfyServer(c)+"/", b, h)
}

// ---- Pushover ----

// pushoverAPI is Pushover's message endpoint (a variable for the tests).
var pushoverAPI = "https://api.pushover.net/1/messages.json"

// Pushover priorities: -1 quiet, 0 normal, 1 high (bypasses quiet hours).
// Emergency (2) needs acknowledging and is never used.
var pushoverPriority = map[notify.Severity]int{notify.Info: -1, notify.Success: -1, notify.Warning: 0, notify.Error: 1}

func (s *Service) sendPushover(ctx context.Context, c *store.NotifyChannel, m Message) error {
	body := m.Body
	if body == "" {
		body = m.Title
	}
	p := map[string]any{
		"token":     c.Secrets["token"],
		"user":      c.Secrets["user"],
		"title":     clip(m.Title, 250),
		"message":   clip(body, 1024),
		"priority":  pushoverPriority[m.Severity],
		"timestamp": m.At.Unix(),
	}
	if d := strings.TrimSpace(c.Config["device"]); d != "" {
		p["device"] = d
	}
	if (strings.HasPrefix(m.Link, "https://") || strings.HasPrefix(m.Link, "http://")) && len(m.Link) <= 512 {
		p["url"], p["url_title"] = m.Link, "Open in Craterium"
	}
	b, _ := json.Marshal(p)
	// Pushover is one fixed host; private targets only matter for the tests
	return postJSON(ctx, s.client(c.AllowPrivate), pushoverAPI, b, nil)
}

// ---- generic webhook ----

// WebhookPayload is the body of a generic webhook (version 1).
type WebhookPayload struct {
	Version int `json:"version"`
	Message
}

// Sign computes the X-Craterium-Signature value for a body sent at ts (unix
// seconds): "sha256=" + hex(HMAC-SHA256(secret, ts + "." + body)).
func Sign(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (s *Service) sendWebhook(ctx context.Context, c *store.NotifyChannel, m Message) error {
	b, _ := json.Marshal(WebhookPayload{Version: 1, Message: m})
	ts := s.now().Unix()
	h := http.Header{}
	h.Set("X-Craterium-Event", m.Type)
	h.Set("X-Craterium-Delivery", m.ID)
	h.Set("X-Craterium-Timestamp", strconv.FormatInt(ts, 10))
	if sec := c.Secrets["hmac"]; sec != "" {
		h.Set("X-Craterium-Signature", Sign(sec, ts, b))
	}
	return postJSON(ctx, s.client(c.AllowPrivate), c.Secrets["url"], b, h)
}

// ---- email ----

// SMTP security modes.
const (
	SMTPStartTLS = "starttls"
	SMTPTLS      = "tls"
	SMTPNone     = "none"
)

func emailBody(m Message) string {
	var b strings.Builder
	if m.Body != "" {
		b.WriteString(m.Body + "\n\n")
	}
	if m.ServerName != "" {
		b.WriteString("Server: " + m.ServerName + "\n")
	}
	if m.NodeName != "" {
		b.WriteString("Node: " + m.NodeName + "\n")
	}
	b.WriteString("When: " + m.At.UTC().Format("2006-01-02 15:04:05 MST") + "\n")
	if m.Link != "" {
		b.WriteString("Open: " + m.Link + "\n")
	}
	b.WriteString("\n-- \n" + m.Instance + " (Craterium)\n")
	return b.String()
}

func recipients(c *store.NotifyChannel) ([]*mail.Address, error) {
	list, err := mail.ParseAddressList(c.Config["to"])
	if err != nil || len(list) == 0 {
		return nil, errors.New("no valid recipient address")
	}
	return list, nil
}

func buildEmail(from *mail.Address, to []*mail.Address, m Message, id string) []byte {
	var hdr bytes.Buffer
	tos := make([]string, len(to))
	for i, a := range to {
		tos[i] = a.String()
	}
	subject := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}
		return r
	}, "["+m.Instance+"] "+m.Title)
	domain := "craterium.local"
	if i := strings.LastIndex(from.Address, "@"); i >= 0 {
		domain = from.Address[i+1:]
	}
	fmt.Fprintf(&hdr, "From: %s\r\n", from.String())
	fmt.Fprintf(&hdr, "To: %s\r\n", strings.Join(tos, ", "))
	fmt.Fprintf(&hdr, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subject))
	fmt.Fprintf(&hdr, "Date: %s\r\n", m.At.Format(time.RFC1123Z))
	fmt.Fprintf(&hdr, "Message-ID: <%s@%s>\r\n", id, domain)
	hdr.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n")
	fmt.Fprintf(&hdr, "X-Craterium-Event: %s\r\n\r\n", m.Type)
	qp := quotedprintable.NewWriter(&hdr)
	qp.Write([]byte(strings.ReplaceAll(emailBody(m), "\n", "\r\n")))
	qp.Close()
	return hdr.Bytes()
}

func (s *Service) sendEmail(ctx context.Context, c *store.NotifyChannel, m Message) error {
	host := strings.TrimSpace(c.Config["host"])
	port := c.Config["port"]
	mode := c.Config["security"]
	from, err := mail.ParseAddress(c.Config["from"])
	if err != nil {
		return permanent(errors.New("the sender address is not valid"))
	}
	to, err := recipients(c)
	if err != nil {
		return permanent(err)
	}
	g := s.guardFor(c.AllowPrivate)
	if err := checkHost(host, c.AllowPrivate); err != nil {
		return permanent(err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	conn, err := g.dialContext(ctx, net.JoinHostPort(host, port))
	if err != nil {
		if errors.Is(err, ErrBlocked) {
			return permanent(err)
		}
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	if mode == SMTPTLS {
		tc := tls.Client(conn, g.tlsConfig(host))
		if err := tc.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("TLS: %w", err)
		}
		conn = tc
	}
	cl, err := smtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("SMTP greeting: %w", err)
	}
	defer cl.Close()
	if err := cl.Hello("craterium"); err != nil {
		return fmt.Errorf("EHLO: %w", err)
	}
	if mode == SMTPStartTLS {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return permanent(errors.New("the mail server does not offer STARTTLS"))
		}
		if err := cl.StartTLS(g.tlsConfig(host)); err != nil {
			return fmt.Errorf("STARTTLS: %w", err)
		}
	}
	if user := c.Config["username"]; user != "" {
		// net/smtp refuses PLAIN without TLS except to localhost
		if err := cl.Auth(smtp.PlainAuth("", user, c.Secrets["password"], host)); err != nil {
			return permanent(fmt.Errorf("sign-in: %w", err))
		}
	}
	if err := cl.Mail(from.Address); err != nil {
		return smtpErr("MAIL FROM", err)
	}
	for _, a := range to {
		if err := cl.Rcpt(a.Address); err != nil {
			return smtpErr("RCPT TO", err)
		}
	}
	w, err := cl.Data()
	if err != nil {
		return smtpErr("DATA", err)
	}
	if _, err := w.Write(buildEmail(from, to, m, m.ID)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return smtpErr("DATA", err)
	}
	_ = cl.Quit()
	return nil
}

// smtpErr: 5xx answers are permanent, 4xx are worth a retry.
func smtpErr(step string, err error) error {
	e := fmt.Errorf("%s: %w", step, err)
	if strings.HasPrefix(err.Error(), "5") {
		return permanent(e)
	}
	return e
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - 1
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

func newID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}
