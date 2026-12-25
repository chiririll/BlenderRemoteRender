package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
)

func load(t *testing.T, args ...string) (Config, error) {
	t.Helper()
	fs := pflag.NewFlagSet("brr-server", pflag.ContinueOnError)
	flags := Bind(fs)
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	return flags.Load()
}

func writeConfig(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "brr.toml")
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFileAndFlagPrecedence(t *testing.T) {
	path := writeConfig(t, `[server]
listen = "localhost:7890"
job_timeout = "2h30m"
max_gib = 12
[blender]
executable = "/opt/Blender Builds/blender"
device = "hip+cpu"
args = ["--log-file", "file name.log"]
post_args = ["--cycles-print-stats"]
`)
	cfg, err := load(t, "-c", path, "--listen", "localhost:9000", "-d", "another root",
		"--blender-post-arg=--addon-option", "--blender-post-arg=a value, with spaces")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != "localhost:9000" || cfg.Server.DataDir != "another root" ||
		cfg.Server.Timeout.Duration != 150*time.Minute || cfg.Server.MaxGiB != 12 {
		t.Fatalf("unexpected server config: %+v", cfg.Server)
	}
	if cfg.Blender.Executable != "/opt/Blender Builds/blender" || cfg.Blender.Device != "HIP+CPU" ||
		!slices.Equal(cfg.Blender.Args, []string{"--log-file", "file name.log"}) ||
		!slices.Equal(cfg.Blender.PostArgs, []string{"--addon-option", "a value, with spaces"}) {
		t.Fatalf("unexpected Blender config: %+v", cfg.Blender)
	}
}

func TestExampleAndDefaults(t *testing.T) {
	for _, args := range [][]string{nil, {"--config", "../../brr.example.toml"}} {
		cfg, err := load(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		want := defaults()
		if cfg.Server != want.Server || cfg.Blender.Executable != want.Blender.Executable ||
			cfg.Blender.Device != want.Blender.Device || len(cfg.Blender.Args) != 0 || len(cfg.Blender.PostArgs) != 0 {
			t.Fatalf("unexpected defaults: %+v", cfg)
		}
	}
}

func TestLegacyBlenderArguments(t *testing.T) {
	cfg, err := load(t, "--flags", `--log-file "file name.log"`, "--postflags=--cycles-device OPTIX")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Blender.Args, []string{"--log-file", "file name.log"}) ||
		!slices.Equal(cfg.Blender.PostArgs, []string{"--cycles-device", "OPTIX"}) {
		t.Fatalf("unexpected Blender config: %+v", cfg.Blender)
	}
}

func TestInvalidConfig(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"--config", writeConfig(t, "[blender]\ndevcie = 'CUDA'\n")}, "devcie"},
		{[]string{"--config", writeConfig(t, "[server]\njob_timeout = 'tomorrow'\n")}, "tomorrow"},
		{[]string{"--config", filepath.Join(t.TempDir(), "missing.toml")}, "missing.toml"},
		{[]string{"--max-gib", "0"}, "max-gib"},
		{[]string{"-g", "CPU+CPU"}, "invalid Cycles device"},
		{[]string{"--blender-arg=--cycles-print-stats"}, "post_args"},
		{[]string{"--blender-post-arg=--"}, "separator"},
		{[]string{"-g", "CUDA", "--blender-post-arg=--cycles-device=CPU"}, "not both"},
		{[]string{"--flags=\""}, "--flags"},
		{[]string{"--flags=", "--blender-arg=--threads"}, "not both"},
	} {
		if _, err := load(t, tt.args...); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("args %q: got %v, want error containing %q", tt.args, err, tt.want)
		}
	}
}
