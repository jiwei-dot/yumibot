// Command gatewayd runs the private account gateway. Set GATEWAY_MASTER_KEY
// (base64, 32 decoded bytes) and GATEWAY_CONTROL_SECRET (at least 32 bytes).
// GATEWAY_PROXY_ADDR may be a sandbox-facing interface. C1 is loopback only.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/acp"
	"github.com/jiwei-dot/yumibot/internal/gateway/ledger"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
	"github.com/jiwei-dot/yumibot/internal/gateway/oauth"
	"github.com/jiwei-dot/yumibot/internal/gateway/pool"
	"github.com/jiwei-dot/yumibot/internal/gateway/proxy"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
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
	raw := os.Getenv("GATEWAY_MASTER_KEY")
	key, err := base64.StdEncoding.DecodeString(raw)
	secret := os.Getenv("GATEWAY_CONTROL_SECRET")
	if err != nil || len(key) != 32 || len(secret) < 32 || secret == raw || secret == string(key) {
		return errors.New("configure independent gateway master key and control secret")
	}
	control := env("GATEWAY_CONTROL_ADDR", "127.0.0.1:9091")
	if host, _, err := net.SplitHostPort(control); err != nil || host != "127.0.0.1" {
		return errors.New("control must bind to 127.0.0.1")
	}
	db, err := store.Open(env("GATEWAY_DB", "gateway.db"), key)
	if err != nil {
		return errors.New("cannot open private gateway database")
	}
	defer db.Close()
	guard := netguard.New(strings.Split(os.Getenv("GATEWAY_UPSTREAM_HOSTS"), ",")...)
	settings, err := db.Network()
	if err != nil || guard.Configure(settings.AllowedHosts, settings.OutboundProxy, nil) != nil {
		return errors.New("invalid gateway network settings")
	}
	login := oauth.LoginPolicy(guard)
	providers := map[contract.EngineKind]oauth.Refresher{}
	for _, kind := range []contract.EngineKind{contract.EngineClaude, contract.EngineCodex, contract.EngineGrok} {
		prefix := "GATEWAY_" + strings.ToUpper(string(kind)) + "_"
		endpoint, client := os.Getenv(prefix+"TOKEN_URL"), os.Getenv(prefix+"CLIENT_ID")
		if endpoint != "" && (login.Validate(endpoint) != nil || client == "") {
			return errors.New("invalid gateway OAuth configuration")
		}
		providers[kind] = oauth.TokenEndpoint{Guard: login, Engine: kind, Endpoint: endpoint, ClientID: client, ClientSecret: os.Getenv(prefix + "CLIENT_SECRET")}
	}
	gateway := proxy.New(db, ledger.New(db), pool.New(db), oauth.New(db, providers), guard)
	defer gateway.Close()
	image, configured := os.LookupEnv("GATEWAY_ACP_WORKER_IMAGE")
	if !configured {
		image = acp.DefaultImage
	}
	if image != "" {
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := exec.CommandContext(probe, "docker", "image", "inspect", "--", image).Run()
		cancel()
		if err == nil {
			gateway.SetACPWorker(&acp.Runner{Image: image, Volume: os.Getenv("GATEWAY_ACP_SLOT_VOLUME"), OutboundProxy: func() (string, error) {
				network, err := db.Network()
				return network.OutboundProxy, err
			}})
		} else if configured {
			log.Print("ACP worker image unavailable, subscription turns disabled")
		}
	}
	gateway.WarmModels(ctx)
	servers := []*http.Server{
		{Addr: control, Handler: gateway.Control(secret), WriteTimeout: 30 * time.Second},
		{Addr: env("GATEWAY_PROXY_ADDR", "127.0.0.1:9090"), Handler: gateway},
	}
	done := make(chan error, len(servers))
	for _, server := range servers {
		server.ReadHeaderTimeout = 5 * time.Second
		server.ReadTimeout = 30 * time.Second
		server.IdleTimeout = time.Minute
		server.MaxHeaderBytes = 64 << 10
		go func() { done <- server.ListenAndServe() }()
	}
	select {
	case <-ctx.Done():
	case <-done:
		err = errors.New("gateway listener failed")
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, server := range servers {
		if e := server.Shutdown(shutdown); e != nil {
			server.Close()
			err = errors.New("gateway shutdown timed out")
		}
	}
	return err
}
