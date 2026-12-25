// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"brr/server/internal/config"
	"brr/server/internal/server"

	"github.com/spf13/cobra"
)

// Set by release builds with -ldflags=-X=main.version=<version>.
var version = "dev"

func main() {
	if err := newCommand().Execute(); err != nil {
		log.Fatal(err)
	}
}

func newCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "brr-server",
		Short:         "Run the Blender Remote Render server",
		Version:       version,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.SetVersionTemplate("{{.Version}}\n")
	cmd.CompletionOptions.DisableDefaultCmd = true
	flags := config.Bind(cmd.Flags())
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		cfg, err := flags.Load()
		if err != nil {
			return err
		}
		return run(cmd.Context(), cfg)
	}
	return cmd
}

func run(ctx context.Context, cfg config.Config) error {
	token := os.Getenv("BRR_TOKEN")
	if len(token) < 32 || strings.ContainsAny(token, " \t\r\n") {
		return errors.New("set BRR_TOKEN to a random token of at least 32 characters")
	}
	if err := os.Unsetenv("BRR_TOKEN"); err != nil { // Never pass the API credential to Blender.
		return err
	}
	exe, err := exec.LookPath(cfg.Blender.Executable)
	if err != nil {
		return err
	}
	cfg.Blender.Executable, err = filepath.Abs(exe)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	s, err := server.Open(cfg.Server.DataDir, cfg.Blender, cfg.Server.Timeout.Duration, cfg.Server.MaxGiB<<30)
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	api := &http.Server{Handler: s.Handler(token), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, ReadTimeout: 6 * time.Hour}
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx, cfg.Server.BlenderIdleTimeout.Duration) }()
	go func() {
		log.Print("Listening on ", listener.Addr())
		if err := api.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			log.Print(err)
			stop()
		}
	}()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := api.Shutdown(shutdown); err != nil {
		api.Close()
	}
	<-done
	return nil
}
