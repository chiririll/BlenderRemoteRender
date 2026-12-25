// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"errors"
	"flag"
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
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8080", "HTTP address behind a TLS reverse proxy")
	data := flag.String("data", "brr-data", "private job and cache directory")
	binary := flag.String("blender", "blender", "Blender executable")
	flags := flag.String("flags", "", "Blender additional startup flags")
	post_flags := flag.String("postflags", "", "Blender additional flags after --")
	timeout := flag.Duration("timeout", 48*time.Hour, "maximum time per job")
	limit := flag.Int64("max-gib", 50, "maximum input GiB per job or upload")
	flag.Parse()
	token := os.Getenv("BRR_TOKEN")
	if len(token) < 32 || strings.ContainsAny(token, " \t\r\n") {
		log.Fatal("set BRR_TOKEN to a random token of at least 32 characters")
	}
	os.Unsetenv("BRR_TOKEN") // Never pass the API credential to Blender.
	if *timeout <= 0 || *limit <= 0 || *limit > 1<<30 {
		log.Fatal("invalid job limits")
	}
	exe, err := exec.LookPath(*binary)
	if err != nil {
		log.Fatal(err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	// Recovery marks running jobs interrupted, so it requires exclusive ownership.
	if err := os.MkdirAll(*data, 0700); err != nil {
		log.Fatal(err)
	}
	lock, err := lockDataDir(*data)
	if err != nil {
		log.Fatal("cannot exclusively lock data directory: ", err)
	}
	defer lock.Close()
	s, err := openServer(*data, exe, *flags, *post_flags, *timeout, *limit<<30)
	if err != nil {
		log.Fatal(err)
	}
	defer s.db.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	api := &http.Server{Handler: s.handler(token), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, ReadTimeout: 6 * time.Hour}
	done := make(chan struct{})
	go func() { defer close(done); s.run(ctx) }()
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
}
