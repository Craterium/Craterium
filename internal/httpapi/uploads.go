package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// Chunked uploads. A reverse proxy in front of the panel often limits the size
// of one request (Cloudflare: 100 MB) or its duration, so the browser sends a
// file in parts of uploadChunk bytes, several at once, and retries a part that
// failed. The panel puts them together in <data>/uploads; the upload endpoints
// (files, resource pack, import) then take ?upload=<id> instead of a body.
//
//	POST   /uploads             {"size": n}    -> {"id", "chunk_size", "chunks"}
//	PUT    /uploads/{id}?chunk=i  part i (raw bytes; a part sent twice counts once)
//	DELETE /uploads/{id}                        drop it
//	POST   <upload endpoint>?upload=<id>        use it as the request body
//
// Staged uploads belong to the user who started them and live in memory: one
// left idle for an hour, or from before a restart, is removed.

const (
	uploadChunk     = 10 << 20 // 10 MiB
	uploadIdle      = time.Hour
	maxUserUploads  = 16 // staged at once, per user
	uploadQueryName = "upload"
)

type stagedUpload struct {
	id, user string
	path     string
	size     int64
	got      []bool // received parts
	left     int
	touched  time.Time
	taken    bool // a finishing request is reading it
}

type uploadStore struct {
	mu   sync.Mutex
	dir  string
	m    map[string]*stagedUpload
	once sync.Once
}

func newUploadStore(dataDir string) *uploadStore {
	return &uploadStore{dir: filepath.Join(dataDir, "uploads"), m: map[string]*stagedUpload{}}
}

// prepare removes what an earlier panel process left (its sessions are gone)
// and creates the folder.
func (u *uploadStore) prepare() error {
	u.once.Do(func() { _ = os.RemoveAll(u.dir) })
	return os.MkdirAll(u.dir, 0o700)
}

// prune drops idle uploads; under mu.
func (u *uploadStore) prune(now time.Time) {
	for id, x := range u.m {
		if !x.taken && now.Sub(x.touched) > uploadIdle {
			_ = os.Remove(x.path)
			delete(u.m, id)
		}
	}
}

func (u *uploadStore) get(id, user string) *stagedUpload {
	x := u.m[id]
	if x == nil || x.user != user {
		return nil
	}
	return x
}

func (u *uploadStore) remove(x *stagedUpload) {
	u.mu.Lock()
	delete(u.m, x.id)
	u.mu.Unlock()
	_ = os.Remove(x.path)
}

func (s *Server) startUpload(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Size int64 `json:"size"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Size < 0 {
		problem(w, http.StatusUnprocessableEntity, "The size must not be negative.")
		return
	}
	if in.Size > fileops.MaxUpload {
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Uploads are limited to %d GB.", fileops.MaxUpload>>30))
		return
	}
	u := s.uploads
	if err := u.prepare(); err != nil {
		s.internal(w, r, err)
		return
	}
	user := userFrom(r).ID
	u.mu.Lock()
	u.prune(time.Now())
	n, staged := 0, int64(0)
	for _, x := range u.m {
		if x.user == user {
			n++
			staged += x.size
		}
	}
	u.mu.Unlock()
	if n >= maxUserUploads {
		problem(w, http.StatusTooManyRequests, "Too many uploads at once; wait for one to finish.")
		return
	}
	if staged+in.Size > fileops.MaxUpload {
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Your uploads in progress are limited to %d GB together.", fileops.MaxUpload>>30))
		return
	}
	if free, err := freeSpaceOf(u.dir); err == nil {
		if err := backupfs.CheckSpace("the upload", "the panel host", in.Size, free, "the file is "+backupfs.HumanBytes(in.Size)); err != nil {
			problem(w, http.StatusInsufficientStorage, capitalize(err.Error())+".")
			return
		}
	}

	b := make([]byte, 16)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	x := &stagedUpload{id: id, user: user, path: filepath.Join(u.dir, id), size: in.Size, touched: time.Now()}
	x.left = int((in.Size + uploadChunk - 1) / uploadChunk)
	x.got = make([]bool, x.left)
	f, err := os.OpenFile(x.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		err = f.Truncate(in.Size) // sparse: parts arrive in any order
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		_ = os.Remove(x.path)
		s.internal(w, r, err)
		return
	}
	u.mu.Lock()
	u.m[id] = x
	u.mu.Unlock()
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "chunk_size": uploadChunk, "chunks": len(x.got)})
}

func (s *Server) putUploadChunk(w http.ResponseWriter, r *http.Request) {
	u := s.uploads
	i, err := strconv.Atoi(r.URL.Query().Get("chunk"))
	u.mu.Lock()
	x := u.get(chi.URLParam(r, "id"), userFrom(r).ID)
	if x == nil || x.taken {
		u.mu.Unlock()
		problem(w, http.StatusNotFound, "This upload does not exist (any more); start it again.")
		return
	}
	if err != nil || i < 0 || i >= len(x.got) {
		u.mu.Unlock()
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("Part numbers are 0 to %d.", len(x.got)-1))
		return
	}
	x.touched = time.Now()
	done := x.got[i]
	u.mu.Unlock()
	off := int64(i) * uploadChunk
	want := min(uploadChunk, x.size-off)
	if done {
		// a retry of a part that did arrive: nothing to write
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, want))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.ContentLength >= 0 && r.ContentLength != want {
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("Part %d must be %d bytes.", i, want))
		return
	}
	buf := make([]byte, want)
	if _, err := io.ReadFull(http.MaxBytesReader(w, r.Body, want), buf); err != nil {
		problem(w, http.StatusBadRequest, fmt.Sprintf("Part %d did not arrive whole: %v.", i, err))
		return
	}
	f, err := os.OpenFile(x.path, os.O_WRONLY, 0)
	if err == nil {
		_, err = f.WriteAt(buf, off)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			problem(w, http.StatusNotFound, "This upload was cancelled.")
			return
		}
		s.internal(w, r, err)
		return
	}
	u.mu.Lock()
	if !x.got[i] {
		x.got[i] = true
		x.left--
	}
	x.touched = time.Now()
	u.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteUpload(w http.ResponseWriter, r *http.Request) {
	u := s.uploads
	u.mu.Lock()
	x := u.get(chi.URLParam(r, "id"), userFrom(r).ID)
	if x != nil && x.taken {
		x = nil // in use; it is removed when that request ends
	}
	u.mu.Unlock()
	if x != nil {
		u.remove(x)
	}
	w.WriteHeader(http.StatusNoContent)
}

// stagedBody lets an upload endpoint take a finished chunked upload
// (?upload=<id>) as its request body; it is removed afterwards. Requests
// without the parameter pass through unchanged.
func (s *Server) stagedBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get(uploadQueryName)
		if id == "" {
			next.ServeHTTP(w, r)
			return
		}
		u := s.uploads
		u.mu.Lock()
		x := u.get(id, userFrom(r).ID)
		switch {
		case x == nil:
			u.mu.Unlock()
			problem(w, http.StatusNotFound, "This upload does not exist (any more); upload the file again.")
			return
		case x.taken:
			u.mu.Unlock()
			problem(w, http.StatusConflict, "This upload is already being used.")
			return
		case x.left > 0:
			left := x.left
			u.mu.Unlock()
			problem(w, http.StatusConflict, fmt.Sprintf("%d of %d parts of this upload are missing.", left, len(x.got)))
			return
		}
		x.taken = true
		u.mu.Unlock()
		defer u.remove(x)

		f, err := os.Open(x.path)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		defer f.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		r.Body.Close()
		r.Body, r.ContentLength = f, x.size
		r.Header.Set("Content-Type", "application/octet-stream")
		next.ServeHTTP(w, r)
	})
}
