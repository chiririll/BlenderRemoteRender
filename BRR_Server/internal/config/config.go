// SPDX-License-Identifier: GPL-3.0-or-later
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"brr/server/internal/blender"

	"github.com/anmitsu/go-shlex"
	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/pflag"
)

type Config struct {
	Server  Server          `toml:"server"`
	Blender blender.Options `toml:"blender"`
}

type Server struct {
	Listen             string   `toml:"listen"`
	DataDir            string   `toml:"data_dir"`
	Timeout            duration `toml:"job_timeout"`
	BlenderIdleTimeout duration `toml:"blender_idle_timeout"`
	MaxGiB             int64    `toml:"max_gib"`
}

type duration struct{ time.Duration }

func (d *duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	d.Duration = parsed
	return err
}

func defaults() Config {
	return Config{
		Server:  Server{Listen: "127.0.0.1:8080", DataDir: "brr-data", Timeout: duration{48 * time.Hour}, BlenderIdleTimeout: duration{time.Minute}, MaxGiB: 50},
		Blender: blender.Options{Executable: "blender", Device: "project"},
	}
}

// Bind registers the daemon's flags. Load merges the parsed flags with defaults
// and the optional config file; only explicitly set flags override the file.
func Bind(fs *pflag.FlagSet) *Flags {
	f := &Flags{set: fs, values: defaults()}
	s, b := &f.values.Server, &f.values.Blender
	fs.StringVarP(&f.path, "config", "c", "", "Path to a TOML config file")
	fs.StringVarP(&s.Listen, "listen", "l", s.Listen, "HTTP address behind a TLS reverse proxy")
	fs.StringVarP(&s.DataDir, "data", "d", s.DataDir, "Private job and cache directory")
	fs.DurationVarP(&s.Timeout.Duration, "timeout", "t", s.Timeout.Duration, "Maximum time per job")
	fs.DurationVar(&s.BlenderIdleTimeout.Duration, "blender-idle-timeout", s.BlenderIdleTimeout.Duration, "Keep Blender alive between jobs for this long (0 disables reuse)")
	fs.Int64Var(&s.MaxGiB, "max-gib", s.MaxGiB, "Maximum input GiB per job or upload")
	fs.StringVarP(&b.Executable, "blender", "b", b.Executable, "Blender executable")
	fs.StringVarP(&b.Device, "cycles-device", "g", b.Device, "Cycles device: project, CPU, CUDA, OPTIX, HIP, ONEAPI, METAL (GPU types allow +CPU)")
	fs.StringArrayVar(&b.Args, "blender-arg", nil, "Blender argument before the worker (repeatable; replaces blender.args)")
	fs.StringArrayVar(&b.PostArgs, "blender-post-arg", nil, "Add-on argument after Blender's -- (repeatable; replaces blender.post_args)")
	fs.StringVar(&f.legacyArgs, "flags", "", "Shell-quoted Blender startup arguments (prefer --blender-arg)")
	fs.StringVar(&f.legacyPostArgs, "postflags", "", "Shell-quoted Blender add-on arguments (prefer --blender-post-arg)")
	return f
}

type Flags struct {
	set                        *pflag.FlagSet
	values                     Config
	path                       string
	legacyArgs, legacyPostArgs string
}

func (f *Flags) Load() (Config, error) {
	cfg := defaults()
	if f.set.Changed("config") {
		if err := readFile(f.path, &cfg); err != nil {
			return Config{}, fmt.Errorf("config %q: %w", f.path, err)
		}
	}
	changed := f.set.Changed
	if changed("listen") {
		cfg.Server.Listen = f.values.Server.Listen
	}
	if changed("data") {
		cfg.Server.DataDir = f.values.Server.DataDir
	}
	if changed("timeout") {
		cfg.Server.Timeout = f.values.Server.Timeout
	}
	if changed("blender-idle-timeout") {
		cfg.Server.BlenderIdleTimeout = f.values.Server.BlenderIdleTimeout
	}
	if changed("max-gib") {
		cfg.Server.MaxGiB = f.values.Server.MaxGiB
	}
	if changed("blender") {
		cfg.Blender.Executable = f.values.Blender.Executable
	}
	if changed("cycles-device") {
		cfg.Blender.Device = f.values.Blender.Device
	}
	for _, args := range []struct {
		flag, legacy, text string
		values             []string
		dest               *[]string
	}{
		{"blender-arg", "flags", f.legacyArgs, f.values.Blender.Args, &cfg.Blender.Args},
		{"blender-post-arg", "postflags", f.legacyPostArgs, f.values.Blender.PostArgs, &cfg.Blender.PostArgs},
	} {
		switch {
		case changed(args.flag) && changed(args.legacy):
			return Config{}, fmt.Errorf("use either --%s or --%s, not both", args.flag, args.legacy)
		case changed(args.flag):
			*args.dest = args.values
		case changed(args.legacy):
			values, err := shlex.Split(args.text, true)
			if err != nil {
				return Config{}, fmt.Errorf("--%s: %w", args.legacy, err)
			}
			*args.dest = values
		}
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func readFile(path string, cfg *Config) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := toml.NewDecoder(file).DisallowUnknownFields().Decode(cfg); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			return errors.New(strict.String())
		}
		return err
	}
	return nil
}

func (cfg *Config) validate() error {
	s, b := &cfg.Server, &cfg.Blender
	if strings.TrimSpace(s.Listen) == "" || strings.TrimSpace(s.DataDir) == "" || strings.TrimSpace(b.Executable) == "" {
		return errors.New("listen address, data directory and Blender executable must not be empty")
	}
	if s.Timeout.Duration <= 0 || s.MaxGiB <= 0 || s.MaxGiB > 1<<30 {
		return errors.New("job timeout must be positive and max-gib must be between 1 and 1073741824")
	}
	if s.BlenderIdleTimeout.Duration < 0 {
		return errors.New("Blender idle timeout must not be negative")
	}
	b.Device = strings.ToUpper(strings.TrimSpace(b.Device))
	switch strings.TrimSuffix(b.Device, "+CPU") {
	case "CUDA", "OPTIX", "HIP", "ONEAPI", "METAL":
	default:
		switch b.Device {
		case "PROJECT":
			b.Device = "project"
		case "CPU":
		default:
			return fmt.Errorf("invalid Cycles device %q: use project, CPU, CUDA, OPTIX, HIP, ONEAPI or METAL (optionally GPU+CPU)", b.Device)
		}
	}
	for _, arg := range b.Args {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--":
			return errors.New("do not include the -- separator in blender.args")
		case "--cycles-device", "--cycles-print-stats":
			return fmt.Errorf("%s must go in blender.post_args, not blender.args", name)
		}
	}
	for _, arg := range b.PostArgs {
		name, _, _ := strings.Cut(arg, "=")
		if name == "--" {
			return errors.New("do not include the -- separator in blender.post_args")
		}
		if name == "--cycles-device" && b.Device != "project" {
			return errors.New("set the Cycles device either in blender.device or in blender.post_args, not both")
		}
	}
	return nil
}
