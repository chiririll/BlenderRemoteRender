// SPDX-License-Identifier: GPL-3.0-or-later
package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"brr/server/internal/blender"
)

const bakeJSON = `{"active":"Mesh","selected":["Source","Mesh"],"view_layer":"Layer","type":"NORMAL","targets":["Z","A"]}`

// Re-execute the test binary as a one-shot worker, before test flag parsing.
func init() {
	if os.Getenv("BRR_TEST_LIVE") != "1" || len(os.Args) < 2 || os.Args[1] != "--background" {
		return
	}
	var job struct {
		Output  string          `json:"output"`
		Preview string          `json:"preview"`
		Bake    json.RawMessage `json:"bake"`
	}
	if err := json.Unmarshal([]byte(os.Getenv("BRR_RENDER_JOB")), &job); err != nil {
		panic(err)
	}
	if job.Preview != "" {
		if !filepath.IsAbs(job.Preview) || job.Bake != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(job.Preview+".tmp", []byte("\x00one"), 0600); err != nil {
			panic(err)
		}
		if err := os.Rename(job.Preview+".tmp", job.Preview); err != nil {
			panic(err)
		}
		for {
			if _, err := os.Stat("finish"); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if err := os.WriteFile(filepath.Join(job.Output, "result"), append([]byte("result:"), job.Bake...), 0600); err != nil {
		panic(err)
	}
	os.Stdout.WriteString("BRR_DONE\n")
	os.Exit(0)
}

func liveServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv("BRR_TEST_LIVE", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.TempDir(), blender.Options{Executable: exe}, 10*time.Second, 1024)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := os.WriteFile(filepath.Join(s.root, "blobs", strings.Repeat("a", 64)), []byte("blend"), 0600); err != nil {
		t.Fatal(err)
	}
	return s
}

func submitJob(t *testing.T, s *Server, settings string, want int) string {
	t.Helper()
	body := `{"blend_file":"a.blend","files":{"a.blend":"` + strings.Repeat("a", 64) + `"},` + settings + `}`
	r := httptest.NewRequest("POST", "/api/v1/jobs", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer test")
	w := httptest.NewRecorder()
	s.Handler("test").ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s: %d %s", settings, w.Code, w.Body)
	}
	var j job
	if err := json.Unmarshal(w.Body.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	return j.ID
}

func TestBakeJob(t *testing.T) {
	s := liveServer(t)
	for _, settings := range []string{`"engine":"BLENDER_EEVEE"`, `"animation":true,"engine":"CYCLES"`, `"result_exr":true,"engine":"CYCLES"`} {
		submitJob(t, s, settings+`,"scene":"Scene","bake":`+bakeJSON, 400)
	}
	submitJob(t, s, `"engine":"CYCLES","bake":{}`, 400)
	submitJob(t, s, `"engine":"CYCLES","preview":"/tmp/file"`, 400)
	submitJob(t, s, `"engine":"CYCLES","bake":`+bakeJSON, 400)
	const settings = `"engine":"CYCLES","scene":"Scene","bake":`
	submitJob(t, s, settings+strings.Replace(bakeJSON, `"Mesh"`, `"Missing"`, 1), 400)
	id := submitJob(t, s, settings+bakeJSON, 202)
	ctx, j, err := s.claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.cancel()
	if err := s.render(ctx, j, blender.NewRunner(s.blender, 0)); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(s.root, id, "output", "result"))
	if err != nil || string(got) != "result:"+bakeJSON {
		t.Fatalf("worker bake: %s, %v", got, err)
	}
}

func TestLivePreview(t *testing.T) {
	s := liveServer(t)
	id := submitJob(t, s, `"engine":"CYCLES","result_exr":true`, 202)
	h := s.Handler("test")
	get := func(token, tag string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/jobs/"+id+"/preview", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		if tag != "" {
			r.Header.Set("If-None-Match", tag)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("want %d, got %d: %s", want, w.Code, w.Body)
		}
		return w
	}
	get("bad", "", 401)
	get("test", "", 204)
	ctx, j, err := s.claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	get("test", "", 204)
	done := make(chan struct{})
	var renderErr error
	go func() {
		defer close(done)
		renderErr = s.render(ctx, j, blender.NewRunner(s.blender, 0))
	}()
	defer func() { s.cancel(); <-done }()
	path := s.previewPath(id)
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("worker exited before preview: %v", renderErr)
		case <-time.After(5 * time.Millisecond):
		}
	}
	w := get("test", "", 200)
	tag := w.Header().Get("ETag")
	if tag == "" || w.Header().Get("Content-Length") != "4" || w.Header().Get("Content-Type") != "application/octet-stream" || w.Body.String() != "\x00one" {
		t.Fatalf("bad preview: %v %q", w.Header(), w.Body)
	}
	if w := get("test", tag, 304); w.Body.Len() != 0 || w.Header().Get("ETag") != tag {
		t.Fatal("bad conditional response")
	}
	if err := os.WriteFile(path+".tmp", []byte("\x00two"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
	if w := get("test", tag, 200); w.Header().Get("ETag") == tag || w.Body.String() != "\x00two" {
		t.Fatal("stale preview")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(s.root, "jobs.sqlite"), path); err == nil {
		get("test", "", 204)
	}
	if err := os.WriteFile(filepath.Join(s.root, id, "finish"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	<-done
	if renderErr != nil {
		t.Fatal(renderErr)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("preview directory not cleaned: %v", err)
	}
	files, err := os.ReadDir(filepath.Join(s.root, id, "output"))
	if err != nil || len(files) != 1 || files[0].Name() != "result" {
		t.Fatalf("unexpected outputs: %v, %v", files, err)
	}
	get("test", "", 204)
}
