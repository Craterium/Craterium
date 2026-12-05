package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"

	"golang.org/x/crypto/ssh"

	"github.com/Craterium/Craterium/internal/sftpserver"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/nodeapi"
)

// SFTP per server: opt-in, with a login of its own (internal/sftpserver).
// The sftp right (store.RightSFTP) turns it on and changes the login; it
// follows files.write: admins always, operators on Docker servers only (on a
// native server a file is code execution as the panel's user). Without the
// right the answer says nothing about the login.

// SetSFTP connects the SFTP server (nil: turned off in the config).
func (s *Server) SetSFTP(svc *sftpserver.Service) {
	if svc != nil {
		// whoever holds the login reads every file, like an operator in the
		// file manager: the Floodgate key stays admin-only there too
		svc.NoRead = floodgateKeys
		// a login stops working once whoever made it loses the right
		svc.Allowed = func(ctx context.Context, u *store.User, v *store.Server) bool {
			return s.userCan(ctx, u, v, store.RightSFTP)
		}
	}
	s.sftp = svc
}

// sftpNotForOperators explains why an operator cannot turn SFTP on here.
const sftpNotForOperators = "This server runs natively, as the panel's or agent's own user: a file uploaded over SFTP could take over the panel or the node. Only admins can turn SFTP on for it. Switch it to Docker (Settings, Runtime) to let operators use SFTP."

type sftpKeyView struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment,omitempty"`
}

type sftpView struct {
	// Available: the panel's SFTP server runs.
	Available bool `json:"available"`
	// CanManage: this user may turn SFTP on and change the login.
	CanManage bool   `json:"can_manage"`
	Reason    string `json:"reason,omitempty"` // why not, for operators
	// NodeSupported: the server's node can serve SFTP (remote: its agent
	// announces nodeapi.FeatureSFTP).
	NodeSupported bool   `json:"node_supported"`
	NodeNote      string `json:"node_note,omitempty"`

	Enabled        bool          `json:"enabled"`
	Username       string        `json:"username,omitempty"`
	HasPassword    bool          `json:"has_password"`
	Host           string        `json:"host,omitempty"`
	HostSet        bool          `json:"host_set"` // from sftp.public_host, not the panel's address
	Port           int           `json:"port,omitempty"`
	Fingerprint    string        `json:"fingerprint,omitempty"`
	HostKey        string        `json:"host_key,omitempty"`
	Keys           []sftpKeyView `json:"keys"`
	AuthorizedKeys string        `json:"authorized_keys"`
	Sessions       int           `json:"sessions"`
	// Password is only set in the answer that created it.
	Password string `json:"password,omitempty"`
}

// sftpTarget loads server {id} and decides whether the user may manage its
// SFTP login. It answers the request itself when the user may not.
func (s *Server) sftpTarget(w http.ResponseWriter, r *http.Request) (*store.Server, bool) {
	v := s.loadServer(w, r)
	if v == nil {
		return nil, false
	}
	return v, s.can(r, v, store.RightSFTP)
}

func (s *Server) nodeSFTP(r *http.Request, v *store.Server) (bool, string) {
	if s.nodes.IsLocal(v.NodeID) {
		return true, ""
	}
	n, err := s.store.Node(r.Context(), v.NodeID)
	if err != nil {
		return false, "The server's node is unknown."
	}
	var info struct {
		Features []string `json:"features"`
	}
	_ = json.Unmarshal(n.Info, &info)
	if slices.Contains(info.Features, nodeapi.FeatureSFTP) {
		return true, ""
	}
	return false, "The agent on " + n.Name + " does not support SFTP yet. Update the agent (Settings, Updates) to a version with SFTP; until then SFTP works for servers on the panel's own node only."
}

func (s *Server) sftpView(r *http.Request, v *store.Server, a *store.SFTPAccount) sftpView {
	out := sftpView{Available: s.sftp != nil, CanManage: true, Keys: []sftpKeyView{}}
	out.NodeSupported, out.NodeNote = s.nodeSFTP(r, v)
	if s.sftp != nil {
		out.Port = s.sftp.Port()
		out.Fingerprint = s.sftp.Fingerprint()
		out.HostKey = s.sftp.HostKey()
		out.Sessions = s.sftp.Sessions(v.ID)
	}
	if h := s.cfg.SFTP.PublicHost; h != "" {
		out.Host, out.HostSet = h, true
	} else if u, err := url.Parse(s.publicURL(r)); err == nil {
		out.Host = u.Hostname()
	}
	if a != nil {
		out.Enabled = a.Enabled
		out.Username = a.Username
		out.HasPassword = a.PasswordHash != ""
		out.AuthorizedKeys = a.AuthorizedKeys
		for _, k := range sftpserver.ParseKeys(a.AuthorizedKeys) {
			out.Keys = append(out.Keys, sftpKeyView{Type: k.Key.Type(), Fingerprint: ssh.FingerprintSHA256(k.Key), Comment: k.Comment})
		}
	}
	return out
}

func (s *Server) getSFTP(w http.ResponseWriter, r *http.Request) {
	v, ok := s.sftpTarget(w, r)
	if v == nil {
		return
	}
	if !ok {
		out := sftpView{Available: s.sftp != nil, Keys: []sftpKeyView{}}
		if s.nativeLocked(r, v, store.RightSFTP) {
			out.Reason = sftpNotForOperators
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	var a *store.SFTPAccount
	if s.sftp != nil {
		var err error
		if a, err = s.sftp.Account(r.Context(), v.ID); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, s.sftpView(r, v, a))
}

// sftpWrite is the common start of every change.
func (s *Server) sftpWrite(w http.ResponseWriter, r *http.Request) *store.Server {
	v, ok := s.sftpTarget(w, r)
	if v == nil {
		return nil
	}
	if !ok {
		problem(w, http.StatusForbidden, sftpNotForOperators)
		return nil
	}
	if s.sftp == nil {
		problem(w, http.StatusConflict, "The panel's SFTP server is turned off ([sftp] enabled = false in the config).")
		return nil
	}
	return v
}

func (s *Server) putSFTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	v := s.sftpWrite(w, r)
	if v == nil {
		return
	}
	if in.Enabled {
		if ok, note := s.nodeSFTP(r, v); !ok {
			problem(w, http.StatusConflict, note)
			return
		}
	}
	u := userFrom(r)
	a, pw, err := s.sftp.SetEnabled(r.Context(), v, u.ID, in.Enabled)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if pw != "" {
		s.store.Audit(r.Context(), u.ID, "sftp.enabled", v.ID, a.Username)
	} else if !in.Enabled && a != nil {
		s.store.Audit(r.Context(), u.ID, "sftp.disabled", v.ID, a.Username)
	}
	out := s.sftpView(r, v, a)
	out.Password = pw
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) resetSFTPPassword(w http.ResponseWriter, r *http.Request) {
	v := s.sftpWrite(w, r)
	if v == nil {
		return
	}
	u := userFrom(r)
	a, pw, err := s.sftp.ResetPassword(r.Context(), v, u.ID)
	if errors.Is(err, sftpserver.ErrOff) {
		problem(w, http.StatusConflict, "Turn SFTP on first.")
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), u.ID, "sftp.password_reset", v.ID, a.Username)
	out := s.sftpView(r, v, a)
	out.Password = pw
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) putSFTPKeys(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AuthorizedKeys string `json:"authorized_keys"`
	}
	if !decode(w, r, &in) {
		return
	}
	v := s.sftpWrite(w, r)
	if v == nil {
		return
	}
	u := userFrom(r)
	a, err := s.sftp.SetKeys(r.Context(), v, u.ID, in.AuthorizedKeys)
	var ke *sftpserver.KeyError
	if errors.As(err, &ke) {
		problem(w, http.StatusUnprocessableEntity, ke.Error())
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), u.ID, "sftp.keys_changed", v.ID, a.Username)
	writeJSON(w, http.StatusOK, s.sftpView(r, v, a))
}
