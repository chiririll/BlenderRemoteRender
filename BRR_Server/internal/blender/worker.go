package blender

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"brr/server/internal/platform"
)

//go:embed worker.py
var blenderScript string

type Options struct {
	Executable string   `toml:"executable"`
	Device     string   `toml:"device"`
	Args       []string `toml:"args"`
	PostArgs   []string `toml:"post_args"`
}

type renderJob struct {
	Blend     string `json:"blend"`
	Output    string `json:"output"`
	Animation bool   `json:"animation"`
	Frame     int    `json:"frame"`
}

// Render requires an exclusive, server-owned job directory. The optional
// progress callback runs synchronously and must return promptly.
func (opts Options) Render(ctx context.Context, workDir, blendFile string, animation bool, frame int, progress func(float64)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !filepath.IsAbs(workDir) || !filepath.IsLocal(blendFile) {
		return errors.New("expected absolute workDir and a local input path")
	}
	input := filepath.Join(workDir, "input")
	output := filepath.Join(workDir, "output")
	for _, dir := range []string{input, output} {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("not a job directory: %s", dir)
		}
	}
	blend, err := filepath.EvalSymlinks(filepath.Join(input, blendFile))
	if err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(input)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, blend)
	if err != nil || !filepath.IsLocal(rel) {
		return errors.New("blend file escapes input directory")
	}
	info, err := os.Stat(blend)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("blend file must be a regular file")
	}
	files, err := os.ReadDir(output)
	if err != nil {
		return err
	}
	if len(files) != 0 {
		return errors.New("output directory must be empty")
	}
	log, err := os.OpenFile(filepath.Join(workDir, "render.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()

	// Only Blender/add-on options belong in argv; the embedded script gets its
	// job data separately so Cycles cannot mistake it for an option or value.
	payload, err := json.Marshal(renderJob{Blend: blend, Output: output, Animation: animation, Frame: frame})
	if err != nil {
		return err
	}
	args := []string{"--background", "--factory-startup", "--disable-autoexec"}
	args = append(args, opts.Args...)
	args = append(args, "--python-exit-code", "1", "--python-expr", blenderScript, "--")
	if opts.Device != "" && opts.Device != "project" {
		args = append(args, "--cycles-device", opts.Device)
	}
	args = append(args, opts.PostArgs...)

	cmd := exec.CommandContext(ctx, opts.Executable, args...)
	cmd.Dir = workDir
	cmd.Env = append(cmd.Environ(), "BRR_RENDER_JOB="+string(payload))
	platform.ConfigureCancellation(cmd)
	cmd.WaitDelay = 2 * time.Second
	stream := &renderStream{log: log, progress: progress}
	cmd.Stdout, cmd.Stderr = stream, log
	if progress != nil {
		progress(0)
	}
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("Blender failed (see render.log): %w", err)
	}
	if !stream.done {
		return errors.New("Blender exited without confirming render completion (see render.log)")
	}
	files, err = os.ReadDir(output)
	if err != nil {
		return err
	}
	for _, file := range files {
		info, err := file.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() && info.Size() > 0 {
			if progress != nil {
				progress(1)
			}
			return nil
		}
	}
	return errors.New("Blender produced no main output (see render.log)")
}

// Keep the full log but retain only short control lines between pipe reads.
type renderStream struct {
	log      *os.File
	progress func(float64)
	last     float64
	line     []byte
	done     bool
}

func (s *renderStream) Write(p []byte) (int, error) {
	n, err := s.log.Write(p)
	for len(p) > 0 {
		part, rest, newline := bytes.Cut(p, []byte{'\n'})
		if len(s.line) < 128 {
			s.line = append(s.line, part[:min(len(part), 128-len(s.line))]...)
		}
		if newline {
			line := bytes.TrimSuffix(s.line, []byte{'\r'})
			if string(line) == "BRR_DONE" {
				s.done = true
			} else if value, ok := bytes.CutPrefix(line, []byte("BRR_PROGRESS ")); ok {
				v, err := strconv.ParseFloat(string(value), 64)
				if err == nil && v > s.last && v < 1 && s.progress != nil {
					s.last = v
					s.progress(v)
				}
			}
			s.line = s.line[:0]
		}
		p = rest
	}
	return n, err
}
