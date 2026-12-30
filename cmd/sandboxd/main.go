// Command sandboxd serves the browser API and a separate sandbox-only MCP endpoint.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/engine"
	"github.com/jiwei-dot/yumibot/internal/live"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
	"github.com/jiwei-dot/yumibot/internal/sandbox"
	"github.com/jiwei-dot/yumibot/internal/server"
	"github.com/jiwei-dot/yumibot/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func run(ctx context.Context) error {
	secret := os.Getenv("GATEWAY_CONTROL_SECRET")
	if len(secret) < 32 {
		return errors.New("GATEWAY_CONTROL_SECRET must contain at least 32 bytes")
	}
	controlAddr := env("GATEWAY_CONTROL_ADDR", "127.0.0.1:9091")
	endpoint := "http://" + controlAddr
	if strings.HasPrefix(controlAddr, "unix:///") {
		endpoint = controlAddr
	} else if host, _, err := net.SplitHostPort(controlAddr); err != nil || host != "127.0.0.1" {
		return errors.New("GATEWAY_CONTROL_ADDR must use 127.0.0.1 or an absolute Unix socket")
	}
	delegateAddr := env("DELEGATE_ADDR", "127.0.0.1:8091")
	_, delegatePort, err := net.SplitHostPort(delegateAddr)
	if err != nil {
		return err
	}
	proxyHost, proxyPort, err := net.SplitHostPort(env("GATEWAY_PROXY_ADDR", "127.0.0.1:9090"))
	if err != nil {
		return err
	}
	if proxyHost == "" || net.ParseIP(proxyHost).IsUnspecified() {
		proxyHost = "127.0.0.1"
	}
	localProxy := env("GATEWAY_PROXY_LOCAL_URL", "http://"+net.JoinHostPort(proxyHost, proxyPort))
	// For Docker, bind C3 and C4 on a private interface reachable from the
	// sandbox networks. Never advertise the loopback-only C1 endpoint to CLIs.
	const host = "host.docker.internal"
	gatewayURL := env("GATEWAY_PROXY_URL", "http://"+host+":"+proxyPort)
	delegateURL := env("DELEGATE_URL", "http://"+host+":"+delegatePort+"/internal/mcp")
	dir := env("DATA_DIR", "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(dir, "yumibot.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	manager := sandbox.NewManager(sandbox.Config{
		DataDir: dir, SkillsRoot: os.Getenv("SKILLS_ROOT"), Image: os.Getenv("SANDBOX_IMAGE"), GatewayHost: host,
	})
	registry := engine.NewRegistry()
	var catalog []string
	if allowed := os.Getenv("ALLOWED_MODELS"); allowed != "" {
		for mode := range strings.SplitSeq(allowed, ",") {
			mode = strings.TrimSpace(mode)
			if !modelcatalog.ValidRestriction(mode) {
				return fmt.Errorf("invalid ALLOWED_MODELS entry %q", mode)
			}
			catalog = append(catalog, mode)
		}
	}
	var static fs.FS
	dist := env("STATIC_DIR", "web/dist")
	if info, err := os.Stat(dist); err == nil && info.IsDir() {
		static = os.DirFS(dist)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	recovered, err := db.ReconcileOrphanedTurns(ctx)
	if err != nil {
		return fmt.Errorf("reconcile orphaned turns: %w", err)
	}
	if recovered > 0 {
		log.Printf("recovered %d interrupted turns", recovered)
	}
	srv := server.New(server.Config{
		Store: db, Sandbox: sandbox.Runtime{Manager: manager}, Static: static,
		Live: live.Config{
			Voiceprints: db, DelegateURL: delegateURL, GatewayURL: gatewayURL,
			ASRURL: env("LIVE_ASR_ADDR", "http://127.0.0.1:8095"), ProxyURL: localProxy,
		},
		SecureCookies:   os.Getenv("SECURE_COOKIES") == "true",
		GatewayEndpoint: endpoint, GatewaySecret: secret,
		Control: control.Config{
			Gateway: control.NewGatewayClient(endpoint, secret), Acquire: manager.Acquire,
			Resolve: registry.Resolve, AllowedModels: catalog, GatewayURL: gatewayURL, DelegateURL: delegateURL,
		},
	})
	if err := srv.InitRuntime(ctx, os.Getenv("SKILLS_DIR")); err != nil {
		return fmt.Errorf("initialize runtime: %w", err)
	}
	return serve(ctx, manager, srv, env("SANDBOXD_ADDR", "127.0.0.1:8090"), delegateAddr)
}

func serve(ctx context.Context, manager *sandbox.Manager, srv *server.Server, publicAddr, delegateAddr string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	servers := []*http.Server{
		{Addr: publicAddr, Handler: srv.Handler()},
		{Addr: delegateAddr, Handler: srv.DelegateHandler()},
	}
	failed := make(chan error, len(servers))
	for _, s := range servers {
		s.ReadHeaderTimeout = 5 * time.Second
		s.IdleTimeout = time.Minute
		s.BaseContext = func(net.Listener) context.Context { return ctx }
		go func() { failed <- s.ListenAndServe() }()
	}

	var err error
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err = <-failed:
			break loop
		case <-ticker.C:
			if e := manager.Reap(ctx); e != nil && ctx.Err() == nil {
				log.Printf("reap sandboxes: %v", e)
			}
		}
	}
	cancel() // Also interrupt upgraded WebSocket connections and pending launches.
	shutdown, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	for _, s := range servers {
		if e := s.Shutdown(shutdown); e != nil {
			err = errors.Join(err, e, s.Close())
		}
	}
	return errors.Join(err, srv.Shutdown(shutdown))
}
