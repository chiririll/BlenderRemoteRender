package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"brr/server/internal/blender"
)

func TestServerDataDir(t *testing.T) {
	dir := t.TempDir()
	open := func() (*Server, error) { return Open(dir, blender.Options{}, time.Minute, 1024) }
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if other, err := open(); err == nil {
		other.Close()
		t.Fatal("second server acquired the same directory")
	}
	if _, err := os.Stat(filepath.Join(dir, "jobs.sqlite")); err != nil {
		t.Fatal(err)
	}
}
