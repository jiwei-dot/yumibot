package localbridge

import (
	"context"
	"errors"
	"runtime"
	"sync"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

// ServeAgent takes ownership of an authenticated outbound connection. The
// caller can reuse the same mounts on reconnect after this returns.
func (f *FS) ServeAgent(ctx context.Context, ws *websocket.Conn) error {
	p := newPeer(ws)
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, p.close)
	var workers sync.WaitGroup
	defer func() {
		stop()
		cancel()
		p.close()
		workers.Wait()
	}()
	hello := frame{Type: "hello", Version: ProtocolVersion, Platform: runtime.GOOS, Roots: f.Roots()}
	if err := p.send(ctx, hello); err != nil {
		return err
	}
	p.keepalive()
	var mu sync.Mutex
	active := make(map[uint64]context.CancelFunc)
	for {
		var req frame
		if err := ws.ReadJSON(&req); err != nil {
			return err
		}
		if req.ID == 0 {
			return errProtocol
		}
		mu.Lock()
		running := active[req.ID]
		if req.Type == "cancel" {
			mu.Unlock()
			if running != nil {
				running()
			}
			continue
		}
		if req.Type != "request" || running != nil {
			mu.Unlock()
			return errProtocol
		}
		if len(active) >= maxCalls {
			mu.Unlock()
			if err := p.send(ctx, frame{Type: "result", ID: req.ID, Error: "busy"}); err != nil {
				return err
			}
			continue
		}
		callCtx, finish := context.WithTimeout(ctx, callTimeout)
		active[req.ID] = finish
		mu.Unlock()
		workers.Go(func() {
			defer finish()
			local := *f
			local.ctx = callCtx
			res, err := local.execute(p, req)
			if err != nil {
				res = frame{Error: errorCode(err)}
			}
			res.Type, res.ID = "result", req.ID
			if err := p.send(ctx, res); errors.Is(err, ErrTooLarge) {
				p.send(ctx, frame{Type: "result", ID: req.ID, Error: "too_large"})
			}
			mu.Lock()
			delete(active, req.ID)
			mu.Unlock()
		})
	}
}

func (f *FS) execute(p *peer, req frame) (frame, error) {
	var res frame
	var err error
	id, name := req.Root, req.Path
	switch req.Op {
	case "list":
		res.Entries, err = f.ListDir(id, name)
	case "text":
		var text contract.LocalReadResult
		text, err = f.ReadText(id, name, int(bounded(req.MaxBytes, maxText)))
		res.Read = &text
	case "file":
		var b []byte
		b, res.Name, err = f.ReadFile(id, name, req.MaxBytes)
		for len(b) > 0 && err == nil {
			n := min(len(b), chunkSize)
			err = p.send(f.ctx, frame{Type: "chunk", ID: req.ID, Data: b[:n]})
			b = b[n:]
		}
	case "write", "patch":
		var written contract.LocalWriteResult
		if req.Op == "write" {
			written, err = f.WriteFile(id, name, string(req.Content), req.Expected, req.CreateDirs)
		} else {
			written, err = f.PatchFile(id, name, req.OldText, req.NewText, req.Expected)
		}
		res.Write = &written
	case "mkdir":
		err = f.Mkdir(id, name)
	case "search":
		res.Matches, err = f.Search(id, req.Query, name, req.MaxResults)
	default:
		err = errProtocol
	}
	return res, err
}
