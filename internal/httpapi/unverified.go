package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/Craterium/Craterium/pkg/craterapi"
)

// codeUnverified marks a 409 answer: the Craterium API publishes no sha256
// for the server jar. The browser shows a warning and sends the request again
// with "allow_unverified": true when the admin confirms (security review L8).
const codeUnverified = "unverified_download"

// problemCode is problem with a machine-readable code the UI acts on.
func problemCode(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"title":  http.StatusText(status),
		"status": status,
		"detail": detail,
		"code":   code,
	})
}

// checkVerified refuses an artifact without a sha256 unless the admin
// confirmed it for this install. It reports whether the request may go on.
func checkVerified(w http.ResponseWriter, a *craterapi.Artifact, allow bool) bool {
	if a.SHA256() != "" || allow {
		return true
	}
	problemCode(w, http.StatusConflict, codeUnverified,
		"The Craterium API publishes no sha256 checksum for "+a.FileName+", so the download cannot be verified. Confirm to install it anyway.")
	return false
}

// unverifiedNote is added to the audit detail of an install an admin
// confirmed without a checksum.
func unverifiedNote(a *craterapi.Artifact, allow bool) string {
	if a != nil && a.SHA256() == "" && allow {
		return ", unverified download confirmed"
	}
	return ""
}
