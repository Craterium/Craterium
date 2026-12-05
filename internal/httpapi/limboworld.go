package httpapi

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy/limbo"
)

// The custom limbo world: a small structure (a structure block's .nbt or a
// Sponge .schem) players wait in while the server starts. Kept in the panel's
// data dir (limbo.StructurePath); the proxy reads it from there.

type limboStructureInfo struct {
	Size       [3]int    `json:"size"`
	Blocks     int       `json:"blocks"`
	Bytes      int       `json:"bytes"`
	UploadedAt time.Time `json:"uploaded_at"`
}

func structureInfo(s *limbo.Structure, size int, mod time.Time) limboStructureInfo {
	n := 0
	for _, b := range s.Blocks {
		if b != 0 {
			n++
		}
	}
	return limboStructureInfo{Size: [3]int{s.SizeX, s.SizeY, s.SizeZ}, Blocks: n, Bytes: size, UploadedAt: mod.UTC()}
}

// getLimboStructure describes the uploaded structure; 404 without one.
func (s *Server) getLimboStructure(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	path := limbo.StructurePath(s.cfg.Data.Dir, v.ID)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		problem(w, http.StatusNotFound, "No structure uploaded.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	st, err := limbo.ParseStructure(data)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, "The uploaded structure cannot be read: "+err.Error()+".")
		return
	}
	var mod time.Time
	if fi, err := os.Stat(path); err == nil {
		mod = fi.ModTime()
	}
	writeJSON(w, http.StatusOK, structureInfo(st, len(data), mod))
}

// uploadLimboStructure takes the file as the body (application/octet-stream).
func (s *Server) uploadLimboStructure(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	tooBig := "The file is larger than 2 MB. Structures are at most 48×48×48 blocks."
	if r.ContentLength > limbo.MaxStructureFile {
		problem(w, http.StatusRequestEntityTooLarge, tooBig)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limbo.MaxStructureFile))
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		problem(w, http.StatusRequestEntityTooLarge, tooBig)
		return
	} else if err != nil {
		problem(w, http.StatusBadRequest, "The upload broke off: "+err.Error()+".")
		return
	}
	st, err := limbo.ParseStructure(data)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, "That is not a structure Craterium can use: "+err.Error()+". Upload a .nbt saved by a structure block, or a Sponge .schem.")
		return
	}
	path := limbo.StructurePath(s.cfg.Data.Dir, v.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.internal(w, r, err)
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".upload-*")
	if err != nil {
		s.internal(w, r, err)
		return
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// the new file changes the limbo's cache key (size and time)
	s.proxyChanged()
	s.store.Audit(r.Context(), userFrom(r).ID, "server.limbo_structure", v.ID, "uploaded")
	writeJSON(w, http.StatusOK, structureInfo(st, len(data), time.Now()))
}

func (s *Server) deleteLimboStructure(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if err := os.Remove(limbo.StructurePath(s.cfg.Data.Dir, v.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.internal(w, r, err)
		return
	}
	s.proxyChanged()
	s.store.Audit(r.Context(), userFrom(r).ID, "server.limbo_structure", v.ID, "removed")
	w.WriteHeader(http.StatusNoContent)
}
