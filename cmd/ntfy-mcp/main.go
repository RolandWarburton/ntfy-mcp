// Command ntfy-mcp is an MCP server for sending ntfy push notifications.
// Run it with -h for its commands and settings.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // so the configured timezone loads on any image

	"github.com/RolandWarburton/ntfy-mcp/internal/config"
	"github.com/RolandWarburton/ntfy-mcp/internal/ntfy"
	"github.com/RolandWarburton/ntfy-mcp/internal/sendlog"
	"github.com/RolandWarburton/ntfy-mcp/internal/server"
)

// version is set when the image is built.
var version = "dev"

const usage = `ntfy-mcp is an MCP server for sending ntfy push notifications.

Usage:
  ntfy-mcp [flags]             serve
  ntfy-mcp healthcheck URL     exit 0 if URL answers 200 (for container health checks)
  ntfy-mcp version             show the version
  ntfy-mcp help                show this

Settings come from the config file (see config.example.toml), and the ntfy
access token from the environment variable NTFY_TOKEN.

Flags for serving:
`

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	configPath := flag.String("config", "config.toml", "config file")
	flag.Usage = func() {
		fmt.Fprint(flag.CommandLine.Output(), usage)
		flag.PrintDefaults()
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			healthcheck(os.Args[2:])
			return
		case "version":
			fmt.Println(version)
			return
		case "help":
			flag.CommandLine.SetOutput(os.Stdout)
			flag.Usage()
			return
		}
	}
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", flag.Arg(0))
		flag.Usage()
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := serve(log, *addr, *configPath); err != nil {
		fmt.Fprintln(os.Stderr, "ntfy-mcp stopped:", err) // plain, as config errors take several lines
		os.Exit(1)
	}
}

func serve(log *slog.Logger, addr, configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	token, err := config.Token()
	if err != nil {
		return err
	}
	sends, err := sendlog.Open(cfg.Log.Dir, cfg.Log.RetentionDays, cfg.Location, log)
	if err != nil {
		return err
	}
	handler, err := server.NewHandler(server.NewService(cfg, ntfy.New(cfg.Ntfy.URL, token), sends), cfg.Auth, version)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go sends.Prune(ctx)
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	log.Info("serving", "addr", addr, "version", version, "topics", len(cfg.Topics))

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	stop() // a second signal kills the process straight away
	log.Info("shutting down")
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}
	if err := <-failed; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func healthcheck(args []string) {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "Usage: ntfy-mcp healthcheck URL\n\nExits 0 if URL answers 200.")
		if len(args) == 1 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
			os.Exit(0)
		}
		os.Exit(2)
	}
	res, err := (&http.Client{Timeout: 5 * time.Second}).Get(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, res.Status)
		os.Exit(1)
	}
}
