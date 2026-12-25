package blender

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	"brr/server/internal/platform"
)

// Runner belongs to one serial job queue. Close it when the queue stops.
type Runner struct {
	opts  Options
	idle  time.Duration
	proc  *warmProcess
	timer *time.Timer
}

func NewRunner(opts Options, idle time.Duration) *Runner {
	return &Runner{opts: opts, idle: idle}
}

func (r *Runner) Close() {
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	if p := r.proc; p != nil {
		p.stop()
		<-p.exited
		r.proc = nil
	}
}

func (r *Runner) Render(ctx context.Context, workDir, blendFile string, animation bool, frame int, progress func(float64), settings RenderSettings) error {
	if r.idle == 0 {
		return r.opts.render(ctx, workDir, blendFile, animation, frame, progress, nil, settings)
	}
	if r.timer != nil {
		if !r.timer.Stop() {
			r.Close()
		}
		r.timer = nil
	}
	if err := r.opts.render(ctx, workDir, blendFile, animation, frame, progress, r, settings); err != nil {
		r.Close()
		return err
	}
	r.timer = time.AfterFunc(r.idle, r.proc.stop)
	return nil
}

type warmProcess struct {
	stop   context.CancelFunc
	stdin  io.WriteCloser
	exited chan struct{}
	err    error // Published by closing exited.

	mu     sync.Mutex
	stream *renderStream
	done   chan struct{}
}

func (p *warmProcess) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stream == nil {
		return len(data), nil
	}
	n, err := p.stream.Write(data)
	if p.stream.done {
		select {
		case p.done <- struct{}{}:
		default:
		}
	}
	return n, err
}

func (r *Runner) run(ctx context.Context, payload []byte, stream *renderStream) error {
	if r.proc != nil {
		select {
		case <-r.proc.exited:
			r.Close()
		default:
		}
	}
	p := r.proc
	done := make(chan struct{}, 1)
	if p == nil {
		life, stop := context.WithCancel(context.Background())
		p = &warmProcess{stop: stop, exited: make(chan struct{}), stream: stream, done: done}
		cmd := exec.CommandContext(life, r.opts.Executable, r.opts.args()...)
		cmd.Env = append(cmd.Environ(), "BRR_RENDER_WORKER=1")
		platform.ConfigureCancellation(cmd)
		cmd.WaitDelay = 2 * time.Second
		cmd.Stdout, cmd.Stderr = p, p
		stdin, err := cmd.StdinPipe()
		if err != nil {
			stop()
			return err
		}
		p.stdin = stdin
		if err := cmd.Start(); err != nil {
			stdin.Close()
			stop()
			return err
		}
		r.proc = p
		go func() {
			p.err = cmd.Wait()
			close(p.exited)
		}()
	} else {
		p.mu.Lock()
		p.stream, p.done = stream, done
		p.mu.Unlock()
	}
	defer func() {
		p.mu.Lock()
		p.stream, p.done = nil, nil
		p.mu.Unlock()
	}()

	sent := make(chan error, 1)
	go func() {
		_, err := p.stdin.Write(append(payload, '\n'))
		sent <- err
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-sent:
			if err != nil {
				return fmt.Errorf("sending job to Blender (see render.log): %w", err)
			}
			sent = nil
		case <-p.exited:
			if p.err != nil {
				return fmt.Errorf("Blender failed (see render.log): %w", p.err)
			}
			return errors.New("Blender worker exited unexpectedly (see render.log)")
		case <-done:
			return ctx.Err()
		}
	}
}
