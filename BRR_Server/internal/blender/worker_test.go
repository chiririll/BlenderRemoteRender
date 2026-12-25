package blender

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Re-exec the test binary with Blender's arguments before Go parses test flags.
func init() {
	mode := os.Getenv("BRR_TEST_BLENDER")
	if mode == "" || len(os.Args) < 2 || os.Args[1] != "--background" {
		return
	}
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	want := []string{"--background", "--factory-startup", "--disable-autoexec"}
	if mode == "custom" {
		want = append(want, "--log-file", "diagnostics file.log")
	}
	want = append(want, "--python-exit-code", "1", "--python-expr", blenderScript, "--")
	if mode == "custom" {
		want = append(want, "--cycles-device", "OPTIX", "--cycles-print-stats")
	}
	if !slices.Equal(os.Args[1:], want) {
		fmt.Fprintln(os.Stderr, "unexpected Blender argv", os.Args[1:])
		os.Exit(9)
	}
	if mode == "warm" {
		if os.Getenv("BRR_RENDER_WORKER") != "1" {
			os.Exit(11)
		}
		decoder := json.NewDecoder(os.Stdin)
		for {
			var job renderJob
			if err := decoder.Decode(&job); err != nil {
				os.Exit(12)
			}
			if _, err := os.Stat(job.Blend); err != nil {
				panic(err)
			}
			fmt.Println("BRR_PROGRESS 0.5")
			if job.Frame == -1 {
				time.Sleep(time.Minute)
			}
			if err := os.WriteFile(filepath.Join(job.Output, "frame.png"), []byte("fake"), 0600); err != nil {
				panic(err)
			}
			fmt.Println("BRR_DONE")
		}
	}
	var got renderJob
	wantJob := renderJob{Blend: filepath.Join(dir, "input", testBlend), Output: filepath.Join(dir, "output"), Animation: mode == "animation", Frame: -3}
	if err := json.Unmarshal([]byte(os.Getenv("BRR_RENDER_JOB")), &got); err != nil ||
		!samePath(got.Blend, wantJob.Blend) || !samePath(got.Output, wantJob.Output) ||
		got.Animation != wantJob.Animation || got.Frame != wantJob.Frame {
		fmt.Fprintf(os.Stderr, "unexpected Blender job: got %+v, want %+v (decode error: %v)\n", got, wantJob, err)
		os.Exit(10)
	}
	fmt.Fprintln(os.Stderr, "stderr diagnostic")
	fmt.Println(strings.Repeat("x", 100000))
	fmt.Print("BRR_PROG")
	fmt.Print("RESS 0.25\r\nBRR_PROGRESS NaN\nBRR_PROGRESS 0.1\nBRR_PROGRESS 2\nBRR_PROGRESS 0.75\r\n")
	if mode != "empty" {
		if err := os.WriteFile("output/render_0001.png", []byte("fake"), 0600); err != nil {
			panic(err)
		}
	}
	switch mode {
	case "hang":
		time.Sleep(time.Minute)
	case "incomplete":
		os.Exit(0)
	case "failure":
		fmt.Println("BRR_DONE")
		os.Exit(7)
	}
	fmt.Print("BRR_DONE\r\n")
	os.Exit(0)
}

func samePath(got, want string) bool {
	if !filepath.IsAbs(got) {
		return false
	}
	a, errA := filepath.EvalSymlinks(got)
	b, errB := filepath.EvalSymlinks(want)
	return errA == nil && errB == nil && a == b
}

const testBlend = "nested/a file; 'sample'.blend"

func workerJob(t *testing.T, mode string) (string, string) {
	t.Helper()
	t.Setenv("BRR_TEST_BLENDER", mode)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "input", testBlend)
	for _, path := range []string{filepath.Dir(file), filepath.Join(dir, "output")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	return exe, dir
}

func TestWarmWorker(t *testing.T) {
	exe, first := workerJob(t, "warm")
	runner := NewRunner(Options{Executable: exe}, time.Minute)
	defer runner.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	render := func(dir string) {
		t.Helper()
		var progress []float64
		if err := runner.Render(ctx, dir, testBlend, false, 1, func(v float64) {
			progress = append(progress, v)
		}, RenderSettings{}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(progress, []float64{0, 0.5, 1}) {
			t.Fatalf("unexpected progress: %v", progress)
		}
	}
	render(first)
	original := runner.proc
	_, second := workerJob(t, "warm")
	runner.idle = 100 * time.Millisecond
	render(second)
	if runner.proc != original {
		t.Fatal("Blender was not reused")
	}
	select {
	case <-original.exited:
	case <-ctx.Done():
		t.Fatal("idle Blender did not exit")
	}
	_, third := workerJob(t, "warm")
	runner.idle = time.Minute
	render(third)
	if runner.proc == original {
		t.Fatal("expired worker was reused")
	}

	_, fourth := workerJob(t, "warm")
	active := runner.proc
	task, stop := context.WithCancel(ctx)
	defer stop()
	err := runner.Render(task, fourth, testBlend, false, -1, func(v float64) {
		if v == 0.5 {
			stop()
		}
	}, RenderSettings{})
	if !errors.Is(err, context.Canceled) || runner.proc != nil {
		t.Fatalf("cancel did not discard worker: %v", err)
	}
	select {
	case <-active.exited:
	default:
		t.Fatal("cancelled worker was not reaped")
	}
}

func TestRunBlender(t *testing.T) {
	for _, mode := range []string{"still", "animation", "custom", "failure", "incomplete", "empty", "hang"} {
		t.Run(mode, func(t *testing.T) {
			exe, dir := workerJob(t, mode)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			opts := Options{Executable: exe, Device: "project"}
			if mode == "custom" {
				opts.Device = "OPTIX"
				opts.Args = []string{"--log-file", "diagnostics file.log"}
				opts.PostArgs = []string{"--cycles-print-stats"}
			}
			var got []float64
			err := opts.Render(ctx, dir, testBlend, mode == "animation", -3, func(v float64) {
				got = append(got, v)
				if mode == "hang" && v == 0.75 {
					cancel()
				}
			})
			t.Cleanup(func() {
				if !t.Failed() {
					return
				}
				log, err := os.ReadFile(filepath.Join(dir, "render.log"))
				if err == nil {
					t.Logf("render.log (first 4096 bytes):\n%s", log[:min(len(log), 4096)])
				}
			})
			want := []float64{0, 0.25, 0.75}
			switch mode {
			case "hang":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected cancellation, got %v", err)
				}
			case "failure":
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 7 {
					t.Fatalf("expected exit 7, got %v", err)
				}
			case "incomplete", "empty":
				if err == nil {
					t.Fatalf("accepted %s render", mode)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, 1)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("progress %v, want %v", got, want)
			}
			log, err := os.ReadFile(filepath.Join(dir, "render.log"))
			if err != nil || !strings.Contains(string(log), "stderr diagnostic") || !strings.Contains(string(log), strings.Repeat("x", 100000)) {
				t.Fatalf("missing log data: %v", err)
			}
		})
	}
}

func TestRunBlenderRejectsUnsafeInputs(t *testing.T) {
	exe, dir := workerJob(t, "still")
	outside := filepath.Join(dir, "outside.blend")
	if err := os.WriteFile(outside, nil, 0600); err != nil {
		t.Fatal(err)
	}
	checkRejected := func(t *testing.T, file string) {
		t.Helper()
		if err := (Options{Executable: exe}).Render(context.Background(), dir, file, false, -3, nil); err == nil {
			t.Errorf("accepted %s", file)
		}
	}
	for _, file := range []string{outside, "../outside.blend", "nested"} {
		checkRejected(t, file)
	}
	t.Run("symlink", func(t *testing.T) {
		const windowsPrivilegeNotHeld = syscall.Errno(1314)
		if err := os.Symlink(outside, filepath.Join(dir, "input", "link.blend")); err != nil {
			if runtime.GOOS == "windows" && errors.Is(err, windowsPrivilegeNotHeld) {
				t.Skip("Windows account cannot create symlinks")
			}
			t.Fatal(err)
		}
		checkRejected(t, "link.blend")
	})
	if _, err := os.Stat(filepath.Join(dir, "render.log")); !os.IsNotExist(err) {
		t.Fatal("unsafe job reached subprocess setup")
	}
}
