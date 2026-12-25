package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
	want := []string{"--background", "--factory-startup", "--disable-autoexec", "--python-exit-code", "1", "--python-expr", blenderScript, "--", filepath.Join(dir, "input", testBlend), filepath.Join(dir, "output"), "false", "-3"}
	if mode == "animation" {
		want[len(want)-2] = "true"
	}
	if !slices.Equal(os.Args[1:], want) {
		os.Exit(9)
	}
	fmt.Fprintln(os.Stderr, "stderr diagnostic")
	fmt.Println(strings.Repeat("x", 100000))
	fmt.Print("BRR_PROG")
	fmt.Println("RESS 0.25\nBRR_PROGRESS NaN\nBRR_PROGRESS 0.1\nBRR_PROGRESS 2\nBRR_PROGRESS 0.75")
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
	fmt.Println("BRR_DONE")
	os.Exit(0)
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

func TestRunBlender(t *testing.T) {
	for _, mode := range []string{"still", "animation", "failure", "incomplete", "empty", "hang"} {
		t.Run(mode, func(t *testing.T) {
			exe, dir := workerJob(t, mode)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var got []float64
			err := runBlender(ctx, exe, "", "", dir, testBlend, mode == "animation", -3, func(v float64) {
				got = append(got, v)
				if mode == "hang" && v == 0.75 {
					cancel()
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
	if err := os.Symlink(outside, filepath.Join(dir, "input", "link.blend")); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{outside, "../outside.blend", "link.blend", "nested"} {
		if err := runBlender(context.Background(), exe, "", "", dir, file, false, -3, nil); err == nil {
			t.Errorf("accepted %s", file)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "render.log")); !os.IsNotExist(err) {
		t.Fatal("unsafe job reached subprocess setup")
	}
}
