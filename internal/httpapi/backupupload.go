package httpapi

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// backupUploadLimits bound what an uploaded backup may unpack to (tests lower them).
var backupUploadLimits = backupfs.DefaultImportLimits

// backupUploadsDir stages uploaded backups on the panel's data disk. Each
// upload's file is removed when its request ends; leftovers of a crash go
// with the next upload.
func (s *Server) backupUploadsDir() string { return filepath.Join(s.cfg.Data.Dir, "backup-uploads") }

func (s *Server) cleanOldBackupUploads() {
	list, _ := os.ReadDir(s.backupUploadsDir())
	for _, e := range list {
		if fi, err := e.Info(); err == nil && !e.IsDir() && time.Since(fi.ModTime()) > 24*time.Hour {
			_ = os.Remove(filepath.Join(s.backupUploadsDir(), e.Name()))
		}
	}
}

// uploadName is the uploaded file's name as shown in the list: its base
// name, one line, at most 120 characters.
func uploadName(raw string) string {
	n := path.Base(strings.ReplaceAll(raw, "\\", "/"))
	n = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, n)
	n = strings.TrimSpace(n)
	if n == "" || n == "." || n == "/" {
		n = "backup"
	}
	if utf8.RuneCountInString(n) > 120 {
		n = string([]rune(n)[:120])
	}
	return n
}

// POST /servers/{id}/backups/upload?name=&note=: the archive as the raw body
// (application/octet-stream), like file uploads. It is staged on the panel,
// checked (backupfs.ScanImport) and stored as a manual backup in the backup
// format; the server's files do not change until it is restored. Uploading
// files the server will run needs files.write besides backups (on native
// servers only admins have it); a database dump in the archive is kept only
// for users with the database right.
func (s *Server) uploadBackup(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	if !s.can(r, v, store.RightFilesWrite) {
		s.deny(w, r, v, store.RightFilesWrite)
		return
	}
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/octet-stream" {
		problem(w, http.StatusUnsupportedMediaType, "Send the archive as application/octet-stream.")
		return
	}
	if r.ContentLength > fileops.MaxUpload {
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Uploads are limited to %d GB.", fileops.MaxUpload>>30))
		return
	}
	name := uploadName(r.URL.Query().Get("name"))
	note := r.URL.Query().Get("note")
	if strings.TrimSpace(note) == "" {
		note = "Uploaded: " + name
		if utf8.RuneCountInString(note) > maxBackupNote {
			note = string([]rune(note)[:maxBackupNote])
		}
	}
	note, ok := checkBackupNote(w, note)
	if !ok {
		return
	}
	// refuse before the bytes arrive when there is nowhere to store them
	if err := s.bk.CanStoreUpload(r.Context(), v.NodeID); err != nil {
		s.backupError(w, r, err)
		return
	}
	// the upload, then the converted archive (in S3's case on the panel, else
	// in the backups folder of the local node, on the same disk)
	if free, err := freeSpaceOf(s.cfg.Data.Dir); err == nil && r.ContentLength > 0 {
		if err := backupfs.CheckSpace("the upload", "the panel host", 2*r.ContentLength, free,
			"the archive is "+backupfs.HumanBytes(r.ContentLength)+" and is converted next to itself"); err != nil {
			problem(w, http.StatusInsufficientStorage, capitalize(err.Error())+".")
			return
		}
	}
	s.cleanOldBackupUploads()
	if err := os.MkdirAll(s.backupUploadsDir(), 0o700); err != nil {
		s.internal(w, r, err)
		return
	}
	f, err := os.CreateTemp(s.backupUploadsDir(), "upload-*")
	if err != nil {
		s.internal(w, r, err)
		return
	}
	defer os.Remove(f.Name())
	defer f.Close()
	n, err := io.Copy(f, http.MaxBytesReader(w, r.Body, fileops.MaxUpload))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Uploads are limited to %d GB.", fileops.MaxUpload>>30))
		return
	} else if err != nil {
		problem(w, http.StatusBadRequest, "The upload did not finish: "+err.Error())
		return
	}
	plan, err := backupfs.ScanImport(f, n, backupUploadLimits)
	if errors.Is(err, backupfs.ErrImport) {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	plan.SkipDatabase = plan.Database && !s.can(r, v, store.RightDatabase)
	b, err := s.bk.Import(r.Context(), backup.Upload{Server: v, Plan: plan, Size: n, Name: name, Note: note,
		TempDir: s.backupUploadsDir(), CreatedBy: userFrom(r).ID})
	if errors.Is(err, backupfs.ErrImport) {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	} else if err != nil {
		s.backupError(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "backup.uploaded", v.ID, fmt.Sprintf("%s (%s, %d bytes)", b.ID, name, n))
	writeJSON(w, http.StatusCreated, viewBackup(b))
}
