// Package localbridge connects browser-authorized directories to the control plane.
package localbridge

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

const (
	ProtocolVersion = 1
	maxMessage      = 6 << 20
	chunkSize       = 64 << 10
	maxCalls        = 8
	maxWrite        = 4 << 20
	maxDownload     = 16 << 20
	maxMounts       = 128
	callTimeout     = 45 * time.Second
	writeTimeout    = 10 * time.Second
)

var (
	ErrDeviceOffline = errors.New("local device offline")
	ErrRootNotFound  = errors.New("local root not found")
	ErrReadOnly      = errors.New("local root is read-only")
	ErrConflict      = errors.New("local file SHA-256 conflict")
	ErrInvalidPath   = errors.New("invalid local path")
	ErrTooLarge      = errors.New("local file or message too large")
	errBinary        = errors.New("not UTF-8 text")
	errMatch         = errors.New("old text must match exactly once")
	errBusy          = errors.New("too many local bridge requests")
	errProtocol      = errors.New("invalid local bridge message")
	errOperation     = errors.New("local file operation failed")
)

// V1 starts with hello. Each request has one terminal result, optionally
// preceded by ordered base64 chunks. IDs are unique for a connection.
type frame struct {
	Type       string               `json:"type"`
	Version    int                  `json:"version,omitempty"`
	Platform   string               `json:"platform,omitempty"`
	Roots      []contract.LocalRoot `json:"roots,omitempty"`
	ID         uint64               `json:"id,omitempty"`
	Op         string               `json:"op,omitempty"`
	Root       string               `json:"root_id,omitempty"`
	Path       string               `json:"path,omitempty"`
	MaxBytes   int64                `json:"max_bytes,omitempty"`
	Content    []byte               `json:"content,omitempty"`
	Expected   string               `json:"expected_sha256,omitempty"`
	CreateDirs bool                 `json:"create_dirs,omitempty"`
	OldText    string               `json:"old_text,omitempty"`
	NewText    string               `json:"new_text,omitempty"`
	Query      string               `json:"query,omitempty"`
	MaxResults int                  `json:"max_results,omitempty"`

	Error   string                      `json:"error,omitempty"`
	Entries []contract.LocalEntry       `json:"entries,omitempty"`
	Read    *contract.LocalReadResult   `json:"read,omitempty"`
	Write   *contract.LocalWriteResult  `json:"write,omitempty"`
	Matches []contract.LocalSearchMatch `json:"matches,omitempty"`
	Name    string                      `json:"name,omitempty"`
	Data    []byte                      `json:"data,omitempty"`
}

// Only expose known device errors. Unknown messages may contain host paths.
var codes = map[string]error{
	"offline": ErrDeviceOffline, "root_not_found": ErrRootNotFound, "read_only": ErrReadOnly,
	"conflict": ErrConflict, "invalid_path": ErrInvalidPath, "too_large": ErrTooLarge,
	"binary": errBinary, "match": errMatch, "busy": errBusy, "protocol": errProtocol,
	"not_found": fs.ErrNotExist, "permission": fs.ErrPermission, "exists": fs.ErrExist,
	"timeout": context.DeadlineExceeded, "canceled": context.Canceled,
}

func bounded(n, limit int64) int64 {
	if n <= 0 || n > limit {
		return limit
	}
	return n
}

func resultError(code string) error {
	if code == "" {
		return nil
	}
	if err := codes[code]; err != nil {
		return err
	}
	return errOperation
}

type peer struct {
	ws    *websocket.Conn
	write chan struct{}
	done  chan struct{}
	once  sync.Once
}

func newPeer(ws *websocket.Conn) *peer {
	ws.SetReadLimit(maxMessage)
	return &peer{ws: ws, write: make(chan struct{}, 1), done: make(chan struct{})}
}

func (p *peer) close() {
	p.once.Do(func() { close(p.done); p.ws.Close() })
}

func (p *peer) keepalive() {
	refresh := func(string) error { return p.ws.SetReadDeadline(time.Now().Add(90 * time.Second)) }
	p.ws.SetPongHandler(refresh)
	refresh("")
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-p.done:
				return
			case <-ticker.C:
				// Gorilla permits WriteControl concurrently with a data writer.
				if p.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)) != nil {
					p.close()
					return
				}
			}
		}
	}()
}

func (p *peer) send(ctx context.Context, msg frame) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if len(data) > maxMessage {
		return ErrTooLarge
	}
	select {
	case <-p.done:
		return ErrDeviceOffline
	case <-ctx.Done():
		return ctx.Err()
	case p.write <- struct{}{}:
	}
	defer func() { <-p.write }()
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(writeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	p.ws.SetWriteDeadline(deadline)
	if err := p.ws.WriteMessage(websocket.TextMessage, data); err != nil {
		p.close()
		return ErrDeviceOffline
	}
	return nil
}
