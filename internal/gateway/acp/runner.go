package acp

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const DefaultImage = "yumibot-acp-worker:latest"
const chatAgent = `---
name: chat
description: Text-only assistant
excludeDefaultComponents: true
tools: []
---
Answer as a helpful text-only assistant.
`

// Runner is shared by discovery and inference. Command is a test seam, never
// populated from the environment or a request.
type Runner struct {
	Image, Volume string
	OutboundProxy func() (string, error)
	Command       func(string) *exec.Cmd
	slots         sync.Map
}

func pin(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, path := range []string{"config", "config/agents"} {
		if err = root.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return err
		}
		if info, err := root.Lstat(path); err != nil || !info.IsDir() {
			return ErrProtocol
		}
	}
	// Never truncate a link or special file left behind by a prior worker.
	tmp := "config/agents/.chat-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.WriteString(chatAgent)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return root.Rename(tmp, "config/agents/chat.md")
}

func (r *Runner) docker(dir, name, proxy string) *exec.Cmd {
	args := []string{"run", "--rm", "-i", "--init", "--read-only", "--name", name, "--network=none", "--pull=never",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=128", "--memory=1g", "--cpus=1",
		"--tmpfs", "/tmp:rw,noexec,size=64m", "--tmpfs", "/scratch:rw,size=64m",
		"-w", "/scratch", "-e", "HOME=/slot", "-e", "TMPDIR=/tmp", "--entrypoint", "/usr/local/bin/acp-bridge"}
	if r.Volume != "" {
		// Compose keeps gateway.db in a named volume. Only this UUID subdirectory
		// is ever exposed to the container, under gatewayd's unprivileged UID.
		args = append(args, "--mount", "type=volume,src="+r.Volume+",dst=/slot,volume-nocopy,volume-subpath=antigravity/"+filepath.Base(dir),
			"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
	} else {
		args = append(args, "-v", dir+":/slot:rw")
	}
	var env []string
	for _, key := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		args = append(args, "-e", key)
		env = append(env, key+"="+proxy)
	}
	args = append(args, r.Image, "acp", "--stdio", "--agent", "chat", "--sandbox", "--disable-telemetry", "--include-default-customizations=false",
		"--gemini-dir", "/slot", "--app-data-dir", "antigravity-acp", "--cli_dir_name", "yumibot")
	cmd := exec.Command("docker", args...)
	cmd.Env = append(os.Environ(), env...)
	return cmd
}

// Output registers ephemeral worker credentials with the caller's streaming
// scrubber before delivering any text.
type Output struct {
	Emit   func(Event) error
	Redact func(...string)
}

func (r *Runner) Run(ctx context.Context, dir string, req Request, output Output) (usage *Usage, err error) {
	if !req.Valid() {
		return nil, ErrProtocol
	}
	err = r.withClient(ctx, dir, output.Redact, func(c *client) error {
		var e error
		usage, e = c.prompt(req, output.Emit)
		return e
	})
	return
}

func (r *Runner) Discover(ctx context.Context, dir string) (models []Model, err error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err = r.withClient(ctx, dir, nil, func(c *client) error {
		var e error
		models, e = c.discover()
		return e
	})
	return
}

func (r *Runner) withClient(ctx context.Context, dir string, redact func(...string), run func(*client) error) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.ContainsAny(dir, ":,") {
		return ErrProtocol
	}
	lock, _ := r.slots.LoadOrStore(dir, make(chan struct{}, 1))
	slot := lock.(chan struct{})
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 || pin(dir) != nil {
		return ErrProtocol
	}
	var cmd *exec.Cmd
	name := ""
	if r.Command != nil {
		cmd = r.Command(dir)
	} else {
		if r.Image == "" || strings.HasPrefix(r.Image, "-") || r.Volume != "" && (os.Getuid() == 0 || strings.ContainsAny(r.Volume, ",/")) {
			return ErrProtocol
		}
		var upstream string
		if r.OutboundProxy != nil {
			var err error
			upstream, err = r.OutboundProxy()
			if err != nil {
				return ErrProtocol
			}
		}
		proxy, closeRelay, err := startRelay(ctx, dir, upstream)
		if err != nil {
			return ErrProtocol
		}
		defer closeRelay()
		if redact != nil {
			u, _ := url.Parse(proxy)
			password, _ := u.User.Password()
			redact(password, strings.TrimPrefix(basic("acp", password), "Basic "))
		}
		name = "yumibot-acp-" + strings.ToLower(rand.Text())
		cmd = r.docker(dir, name, proxy)
	}
	return execute(ctx, cmd, name, run)
}

func execute(ctx context.Context, cmd *exec.Cmd, name string, run func(*client) error) error {
	in, err := cmd.StdinPipe()
	if err != nil {
		return ErrProtocol
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return ErrProtocol
	}
	defer out.Close()
	if ctx.Err() != nil || cmd.Start() != nil {
		return ErrProtocol
	}
	c := newClient(ctx, in, out)
	// A blocked write or scan must not prevent cancellation. Killing the docker
	// client alone leaves the container running, so also remove it by unique name.
	var once sync.Once
	finished := make(chan struct{})
	shutdown := func(cancel bool) {
		once.Do(func() {
			go func() {
				select {
				case <-finished:
					return
				case <-time.After(2 * time.Second):
					cmd.Process.Kill()
					out.Close()
				}
			}()
			if cancel {
				c.cancel()
			}
			in.Close()
		})
	}
	stop := context.AfterFunc(ctx, func() { shutdown(true) })
	err = run(c)
	stop()
	shutdown(err != nil || ctx.Err() != nil)
	out.Close()
	waitErr := cmd.Wait()
	close(finished)
	if waitErr != nil && name != "" {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		exec.CommandContext(cleanup, "docker", "rm", "-f", name).Run()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
