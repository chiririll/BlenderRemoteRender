// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type server struct {
	db                *sql.DB
	root, executable  string
	flags, post_flags string
	timeout           time.Duration
	limit             int64
	wake              chan struct{}
	mu                sync.Mutex // serialize claiming, cancellation and finalization
	active            string
	cancel            context.CancelFunc
}
type request struct {
	Files     map[string]string `json:"files,omitempty"`
	Blend     string            `json:"blend_file"`
	Animation bool              `json:"animation"`
	Frame     int               `json:"frame"`
}
type job struct {
	ID string `json:"id"`
	request
	Status   string  `json:"status"`
	Progress float64 `json:"progress"`
	Error    string  `json:"error"`
}

func openServer(data, executable string, flags string, post_flags string, timeout time.Duration, limit int64) (*server, error) {
	root, err := filepath.Abs(data)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Join(root, "blobs"), 0700); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: path.Join("/", filepath.ToSlash(root), "jobs.sqlite")}
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS jobs (
 seq INTEGER PRIMARY KEY, id TEXT UNIQUE NOT NULL, blend TEXT, animation BOOLEAN, frame INTEGER,
 manifest BLOB, status TEXT DEFAULT 'queued', progress REAL DEFAULT 0, error TEXT DEFAULT '');
 UPDATE jobs SET status='interrupted' WHERE status='rendering'`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &server{db: db, root: root, executable: executable, flags: flags, post_flags: post_flags, timeout: timeout, limit: limit, wake: make(chan struct{}, 1)}, nil
}

const fields = `SELECT id,blend,animation,frame,status,progress,error FROM jobs `

func scanJob(row interface{ Scan(...any) error }) (job, error) {
	var j job
	err := row.Scan(&j.ID, &j.Blend, &j.Animation, &j.Frame, &j.Status, &j.Progress, &j.Error)
	return j, err
}
func (s *server) get(id string) (job, error) { return scanJob(s.db.QueryRow(fields+"WHERE id=?", id)) }
func (s *server) cancelJob(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec("UPDATE jobs SET status='cancelled' WHERE id=? AND status IN ('queued','rendering')", id)
	if err == nil && s.active == id && s.cancel != nil {
		s.cancel()
	}
	return err
}
func (s *server) claim(ctx context.Context) (context.Context, job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := scanJob(s.db.QueryRow(fields + "WHERE status='queued' ORDER BY seq LIMIT 1"))
	if err != nil {
		return nil, j, err
	}
	var manifest []byte
	if err = s.db.QueryRow("SELECT manifest FROM jobs WHERE id=?", j.ID).Scan(&manifest); err != nil {
		return nil, j, err
	}
	if err = json.Unmarshal(manifest, &j.Files); err != nil {
		return nil, j, err
	}
	if _, err = s.db.Exec("UPDATE jobs SET status='rendering' WHERE id=?", j.ID); err != nil {
		return nil, j, err
	}
	s.active = j.ID
	ctx, s.cancel = context.WithTimeout(ctx, s.timeout)
	return ctx, j, nil
}
func (s *server) run(ctx context.Context) {
	for ctx.Err() == nil {
		task, j, err := s.claim(ctx)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				log.Print(err)
			}
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-time.After(10 * time.Second):
			}
			continue
		}
		err = s.render(task, j)
		status, message := "completed", ""
		if err != nil {
			status, message = "failed", err.Error()
			if ctx.Err() != nil {
				status = "interrupted"
			}
		}
		s.mu.Lock()
		s.cancel()
		s.active = ""
		s.cancel = nil
		_, err = s.db.Exec("UPDATE jobs SET status=?,error=? WHERE id=? AND status='rendering'", status, message, j.ID)
		s.mu.Unlock()
		if err != nil {
			log.Print(err)
		}
	}
}
func (s *server) render(ctx context.Context, j job) error {
	dir := filepath.Join(s.root, j.ID)
	input := filepath.Join(dir, "input")
	if err := os.MkdirAll(filepath.Join(dir, "output"), 0700); err != nil {
		return err
	}
	defer os.RemoveAll(input)
	// Private copies prevent a render from changing the content-addressed cache.
	for name, hash := range j.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := copyInput(ctx, filepath.Join(s.root, "blobs", hash), filepath.Join(input, name)); err != nil {
			return err
		}
	}
	return runBlender(ctx, s.executable, s.flags, s.post_flags, dir, j.Blend, j.Animation, j.Frame, func(p float64) {
		if _, err := s.db.Exec("UPDATE jobs SET progress=? WHERE id=? AND status='rendering'", p, j.ID); err != nil {
			log.Print(err)
		}
	})
}
func copyInput(ctx context.Context, src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		_, err = io.CopyN(out, f, 8<<20)
		if errors.Is(err, io.EOF) {
			return out.Close()
		}
		if err != nil {
			out.Close()
			return err
		}
	}
	out.Close()
	return ctx.Err()
}
