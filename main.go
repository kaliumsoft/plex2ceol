// plex2ceol plays a Plex music library on a Denon CEOL.
package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"plex2ceol/internal/config"
	"plex2ceol/internal/player"
	"plex2ceol/internal/plex"
	"plex2ceol/internal/renderer"
	"plex2ceol/internal/server"
	"plex2ceol/internal/store"
)

//go:embed web
var webFiles embed.FS

func main() {
	check := flag.Bool("healthcheck", false, "request /healthz of the running server and exit")
	flag.Parse()
	run := serve
	if *check {
		run = healthcheck
	}
	if err := run(); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func serve() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	find := renderer.Discover
	if cfg.CEOLHost != "" {
		find = func(ctx context.Context) (*renderer.Device, error) { return renderer.Connect(ctx, cfg.CEOLHost) }
	}
	db, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer db.Close()
	px := plex.New(cfg.PlexURL, cfg.PlexToken)
	pl := player.New(player.Options{
		Find: find, PublicURL: cfg.PublicURL, Listen: cfg.Listen, Intervals: player.DefaultIntervals, Store: db,
		Report: px.Timeline,
	})
	if err := pl.Restore(); err != nil {
		return fmt.Errorf("DB_PATH: cannot read the database %q: %w", cfg.DBPath, err)
	}

	// No WriteTimeout: it would cut long tracks.
	srv := &http.Server{
		Addr: cfg.Listen, Handler: server.New(px, pl, web),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	servers := []*http.Server{srv}
	listeners := []net.Listener{ln}
	if cfg.IngressListen != "" {
		ingress := &http.Server{Addr: cfg.IngressListen, Handler: server.Ingress(px, pl, web), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
		iln, err := net.Listen("tcp", cfg.IngressListen)
		if err != nil {
			return fmt.Errorf("ingress listener: %w", err)
		}
		defer iln.Close()
		servers = append(servers, ingress)
		listeners = append(listeners, iln)
	}
	for _, server := range servers {
		defer server.Close()
	}
	ran := make(chan struct{})
	go func() { pl.Run(ctx); close(ran) }()
	// Runs after the server has stopped taking commands, so none is lost.
	defer func() {
		stop()
		<-ran
		pl.Flush()
	}()
	go px.Watch(ctx, 10*time.Second)
	failed := make(chan error, len(servers))
	for i, server := range servers {
		listener := listeners[i]
		go func() { failed <- server.Serve(listener) }()
		slog.Info("listening", "address", server.Addr, "ingress", i > 0)
	}

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var shutdownErr error
	for _, server := range servers {
		err := server.Shutdown(sctx)
		if errors.Is(err, context.DeadlineExceeded) {
			err = server.Close()
		}
		shutdownErr = errors.Join(shutdownErr, err)
	}
	return shutdownErr
}

func healthcheck() error {
	listen, err := config.Listen(os.Getenv)
	if err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	client := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{}} // no proxy
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("unhealthy: " + resp.Status)
	}
	return nil
}
