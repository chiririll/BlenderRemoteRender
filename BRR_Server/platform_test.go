package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestServerDataDir(t *testing.T) {
	dir := t.TempDir()
	lock, err := lockDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if other, err := lockDataDir(dir); err == nil {
		other.Close()
		t.Fatal("second server acquired the same directory")
	}
	s, err := openServer(dir, "blender", "", "", time.Minute, 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if _, err := os.Stat(filepath.Join(dir, "jobs.sqlite")); err != nil {
		t.Fatal(err)
	}
}
