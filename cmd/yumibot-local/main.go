// Command yumibot-local exposes only explicitly mounted directories over an
// outbound, authenticated WebSocket.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/localbridge"
)

const usage = `Usage:
  yumibot-local pair --server https://HOST --token TOKEN [--name NAME]
  yumibot-local connect [--server URL] [--token TOKEN] [--name NAME]
                        [--mount project=/path] [--mount docs=/path:ro] [--read-only]
  yumibot-local version

connect --token pairs and connects in one step. Repeat --mount for more folders.
Mounts allow writes by default. Use :ro for one folder or --read-only for all.
With no mounts, no local files are shared. Press Ctrl+C to disconnect.
`

type credential struct {
	Server   string `json:"server"`
	DeviceID string `json:"device_id"`
	Token    string `json:"device_token"`
	Name     string `json:"name"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "yumibot-local:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	command := args[0]
	switch command {
	case "help", "--help", "-h":
		fmt.Print(usage)
		return nil
	case "version", "--version":
		fmt.Printf("yumibot-local (protocol v%d, %s/%s)\n", localbridge.ProtocolVersion, runtime.GOOS, runtime.GOARCH)
		return nil
	case "pair", "connect":
	default:
		return errors.New("expected pair, connect, or version (see --help)")
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	server := flags.String("server", "", "server URL")
	token := flags.String("token", "", "one-time pairing token")
	name := flags.String("name", "", "device name")
	var mounts []localbridge.Mount
	var readOnly bool
	if command == "connect" {
		flags.BoolVar(&readOnly, "read-only", false, "disable writes")
		flags.Func("mount", "name=/path[:ro]", func(spec string) error {
			label, dir, ok := strings.Cut(spec, "=")
			if !ok {
				return errors.New("expected name=/path[:ro]")
			}
			m := localbridge.Mount{Name: label, Path: dir}
			if strings.HasSuffix(dir, ":ro") {
				m.Path = strings.TrimSuffix(dir, ":ro")
				m.AccessMode = contract.WorkspaceReadOnly
			}
			mounts = append(mounts, m)
			return nil
		})
	}
	err := flags.Parse(args[1:])
	if errors.Is(err, flag.ErrHelp) {
		fmt.Print(usage)
		return nil
	}
	if err != nil || flags.NArg() != 0 {
		return errors.New("invalid arguments (see --help)")
	}
	if command == "pair" && *token == "" {
		return errors.New("--token is required to pair")
	}
	for i := range mounts {
		if readOnly {
			mounts[i].AccessMode = contract.WorkspaceReadOnly
		}
	}
	// Validate mounts before consuming the one-time token.
	files, err := localbridge.NewFS(mounts...)
	if err != nil {
		return err
	}
	defer files.Close()
	base, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	config := filepath.Join(base, "yumibot-local", "device.json")
	var cred credential
	if *token != "" {
		cred, err = pair(ctx, *server, *token, *name)
		if err != nil {
			return err
		}
		if err := save(config, cred); err != nil {
			return err
		}
		fmt.Println("Device paired.")
		if command == "pair" {
			return nil
		}
	} else {
		data, err := os.ReadFile(config)
		if err != nil {
			return fmt.Errorf("load device credentials (run pair first): %w", err)
		}
		if json.Unmarshal(data, &cred) != nil || cred.Token == "" || cred.DeviceID == "" {
			return errors.New("invalid device credentials")
		}
		if *server != "" {
			cred.Server = *server
		}
	}
	return connect(ctx, cred, files)
}

func serverURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, errors.New("a valid --server URL is required")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, errors.New("server must use HTTPS (HTTP allowed only on loopback)")
	}
	return u, nil
}

func pair(ctx context.Context, server, token, name string) (credential, error) {
	var cred credential
	u, err := serverURL(server)
	if err != nil {
		return cred, err
	}
	if name == "" {
		name, _ = os.Hostname()
	}
	body, err := json.Marshal(map[string]string{"token": token, "name": name, "platform": runtime.GOOS})
	if err != nil {
		return cred, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.JoinPath("api/local/exchange").String(), bytes.NewReader(body))
	if err != nil {
		return cred, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return cred, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return cred, fmt.Errorf("pairing rejected (HTTP %d)", resp.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&cred) != nil || cred.Token == "" || cred.DeviceID == "" {
		return credential{}, errors.New("invalid pairing response")
	}
	cred.Server = u.String()
	if cred.Name == "" {
		cred.Name = name
	}
	return cred, nil
}

func save(config string, cred credential) error {
	dir := filepath.Dir(config)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".device-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(cred)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), config)
}

func connect(ctx context.Context, cred credential, files *localbridge.FS) error {
	u, err := serverURL(cred.Server)
	if err != nil {
		return err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	endpoint := u.JoinPath("api/local/connect").String()
	header := http.Header{"Authorization": {"Bearer " + cred.Token}}
	backoff := time.Second
	for {
		ws, resp, err := websocket.DefaultDialer.DialContext(ctx, endpoint, header)
		if resp != nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				return errors.New("device authorization rejected or revoked, pair again")
			}
		}
		if err == nil {
			start := time.Now()
			fmt.Fprintf(os.Stderr, "Connected with %d mounted folder(s).\n", len(files.Roots()))
			files.ServeAgent(ctx, ws)
			if time.Since(start) >= 30*time.Second {
				backoff = time.Second
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Fprintf(os.Stderr, "Disconnected. Retrying in %s.\n", backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(30*time.Second, backoff*2)
	}
}
