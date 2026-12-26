// SPDX-License-Identifier: GPL-3.0-or-later
package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

func respond(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, code int, msg string) {
	respond(w, code, map[string]string{"error": msg})
}
func internal(w http.ResponseWriter, err error) { log.Print(err); fail(w, 500, "Server storage error") }
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		fail(w, 400, "Invalid or oversized JSON")
		return false
	}
	return true
}
func (s *Server) Handler(token string) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/v1/info", func(w http.ResponseWriter, r *http.Request) { respond(w, 200, map[string]string{"version": "1"}) })
	m.HandleFunc("POST /api/v1/missing", s.missing)
	m.HandleFunc("PUT /api/v1/blobs/{hash}", s.upload)
	m.HandleFunc("POST /api/v1/jobs", s.submit)
	m.HandleFunc("GET /api/v1/jobs", s.list)
	m.HandleFunc("GET /api/v1/jobs/{id}", s.status)
	m.HandleFunc("POST /api/v1/jobs/{id}/cancel", s.status)
	m.HandleFunc("GET /api/v1/jobs/{id}/preview", s.preview)
	m.HandleFunc("GET /api/v1/jobs/{id}/outputs", s.outputs)
	m.HandleFunc("GET /api/v1/jobs/{id}/outputs/{path...}", s.outputs)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			fail(w, 401, "Invalid bearer token")
			return
		}
		m.ServeHTTP(w, r)
	})
}

var digest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Server) missing(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Hashes []string `json:"hashes"`
	}
	if !decode(w, r, &body) {
		return
	}
	missing := []string{}
	for _, h := range body.Hashes {
		if !digest.MatchString(h) {
			fail(w, 400, "Invalid digest")
			return
		}
		_, err := os.Stat(filepath.Join(s.root, "blobs", h))
		if os.IsNotExist(err) {
			missing = append(missing, h)
		} else if err != nil {
			internal(w, err)
			return
		}
	}
	respond(w, 200, map[string][]string{"missing": missing})
}
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	hash := r.PathValue("hash")
	if !digest.MatchString(hash) {
		fail(w, 400, "Invalid digest")
		return
	}
	if r.ContentLength < 0 || r.ContentLength > s.limit {
		fail(w, 413, "Missing or excessive Content-Length")
		return
	}
	dir := filepath.Join(s.root, "blobs")
	f, err := os.CreateTemp(dir, "upload-")
	if err != nil {
		internal(w, err)
		return
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), r.Body)
	closeErr := f.Close()
	if err != nil {
		internal(w, err)
		return
	}
	if closeErr != nil {
		internal(w, closeErr)
		return
	}
	if hex.EncodeToString(h.Sum(nil)) != hash {
		fail(w, 400, "File changed or digest mismatch")
		return
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, hash)); err != nil {
		internal(w, err)
		return
	}
	w.WriteHeader(204)
}
func safe(name string) bool {
	return fs.ValidPath(name) && name != "." && !strings.ContainsAny(name, "\\:\x00")
}
func validBake(req request) bool {
	b := req.Bake
	if req.Engine != "CYCLES" || req.Animation || req.ResultEXR || req.Scene == "" ||
		!slices.Contains(b.Selected, b.Active) || len(b.Targets) == 0 {
		return false
	}
	for _, names := range [][]string{{b.Active, b.ViewLayer, b.Type}, b.Selected, b.Targets} {
		for _, name := range names {
			if name == "" || strings.ContainsRune(name, '\x00') {
				return false
			}
		}
	}
	return true
}
func (s *Server) submit(w http.ResponseWriter, r *http.Request) {
	var req request
	if !decode(w, r, &req) {
		return
	}
	switch req.Engine {
	case "", "CYCLES", "BLENDER_EEVEE":
	default:
		fail(w, 400, "Unsupported render engine")
		return
	}
	if (req.ResultEXR && (req.Animation || req.Engine == "")) || strings.ContainsRune(req.Scene, '\x00') {
		fail(w, 400, "Invalid render settings")
		return
	}
	if req.Bake != nil && !validBake(req) {
		fail(w, 400, "Invalid bake settings")
		return
	}
	if req.Files[req.Blend] == "" || !strings.HasSuffix(strings.ToLower(req.Blend), ".blend") {
		fail(w, 400, "Missing blend file")
		return
	}
	remaining := s.limit
	for name, h := range req.Files {
		if !safe(name) || !digest.MatchString(h) {
			fail(w, 400, "Invalid manifest")
			return
		}
		info, err := os.Stat(filepath.Join(s.root, "blobs", h))
		if err != nil || !info.Mode().IsRegular() {
			fail(w, 400, "Missing input blob")
			return
		}
		remaining -= info.Size()
		if remaining < 0 {
			fail(w, 413, "Project exceeds input limit")
			return
		}
	}
	manifest, err := json.Marshal(req.jobInputs)
	if err != nil {
		internal(w, err)
		return
	}
	id := rand.Text()
	_, err = s.db.Exec("INSERT INTO jobs(id,blend,animation,frame,manifest) VALUES(?,?,?,?,?)", id, req.Blend, req.Animation, req.Frame, manifest)
	if err != nil {
		internal(w, err)
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	req.jobInputs = jobInputs{}
	respond(w, 202, job{ID: id, request: req, Status: "queued"})
}
func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(fields + "ORDER BY seq DESC")
	if err != nil {
		internal(w, err)
		return
	}
	defer rows.Close()
	jobs := []job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			internal(w, err)
			return
		}
		jobs = append(jobs, j)
	}
	if rows.Err() != nil {
		internal(w, rows.Err())
		return
	}
	respond(w, 200, jobs)
}
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.Method == "POST" {
		if err := s.cancelJob(id); err != nil {
			internal(w, err)
			return
		}
	}
	j, err := s.get(id)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "Unknown job")
		return
	}
	if err != nil {
		internal(w, err)
		return
	}
	respond(w, 200, j)
}
func (s *Server) preview(w http.ResponseWriter, r *http.Request) {
	j, err := s.get(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "Unknown job")
		return
	}
	if err != nil {
		internal(w, err)
		return
	}
	if j.Status != "rendering" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	path := s.previewPath(j.ID)
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	defer root.Close()
	name := filepath.Base(path)
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f, err := root.Open(name)
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Hash and serve the same open frame even if the worker replaces it mid-request.
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		internal(w, err)
		return
	}
	w.Header().Set("ETag", `"`+hex.EncodeToString(h.Sum(nil))+`"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, name, time.Time{}, f)
}
func (s *Server) outputs(w http.ResponseWriter, r *http.Request) {
	j, err := s.get(r.PathValue("id"))
	if err != nil {
		fail(w, 404, "Unknown job")
		return
	}
	if j.Status != "completed" {
		fail(w, 409, "Job has not completed")
		return
	}
	root, err := os.OpenRoot(filepath.Join(s.root, j.ID, "output"))
	if err != nil {
		internal(w, err)
		return
	}
	defer root.Close()
	if name := r.PathValue("path"); name != "" {
		if !safe(name) {
			fail(w, 400, "Invalid path")
			return
		}
		f, err := root.Open(name)
		if err != nil {
			fail(w, 404, "No such output")
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			fail(w, 404, "No such output")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, name, info.ModTime(), f)
		return
	}
	type output struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	files := []output{}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, output{name, info.Size()})
		return nil
	})
	if err != nil {
		internal(w, err)
		return
	}
	respond(w, 200, files)
}
