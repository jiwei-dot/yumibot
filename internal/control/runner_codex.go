package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

var _ contract.LiveCodexRunner = (*RunnerClient)(nil)

type liveCodexStream struct {
	cancel context.CancelFunc
	upload *io.PipeWriter
	body   io.ReadCloser
	frames *bufio.Scanner
	recvMu sync.Mutex
	close  sync.Once
}

func (c *RunnerClient) OpenLiveCodex(ctx context.Context, spec contract.LiveCodexSpec) (contract.LiveCodexStream, error) {
	if strings.TrimSpace(c.token) == "" {
		return nil, errors.New("missing internal authentication")
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	first, err := json.Marshal(spec)
	if err != nil || len(first) > contract.LiveCodexMaxFrame {
		return nil, errors.New("invalid live codex spec")
	}
	ctx, cancel := context.WithCancel(ctx)
	reader, upload := io.Pipe()
	// The transport may be blocked reading the next chunk when the caller
	// cancels. Closing the pipe releases that read and any concurrent Send.
	context.AfterFunc(ctx, func() { upload.CloseWithError(ctx.Err()) })
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/live/codex", reader)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("Accept", "application/x-ndjson")
	req.Close = true
	// ResponseHeaderTimeout normally starts when the upload completes.
	timer := time.AfterFunc(15*time.Second, cancel)
	defer timer.Stop()
	go func() { upload.Write(append(first, '\n')) }()
	resp, err := c.client.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		resp.Body.Close()
		return nil, rpcStatus(resp.StatusCode)
	}
	frames := bufio.NewScanner(resp.Body)
	frames.Buffer(nil, contract.LiveCodexMaxFrame+1)
	return &liveCodexStream{cancel: cancel, upload: upload, body: resp.Body, frames: frames}, nil
}

func (s *liveCodexStream) Send(msg json.RawMessage) error {
	var line bytes.Buffer
	if len(msg) > contract.LiveCodexMaxFrame || json.Compact(&line, msg) != nil {
		return errors.New("invalid live codex frame")
	}
	line.WriteByte('\n')
	// PipeWriter serializes each Write, including the frame delimiter.
	_, err := s.upload.Write(line.Bytes())
	return err
}

func (s *liveCodexStream) Recv() (json.RawMessage, error) {
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	if s.frames.Scan() {
		if json.Valid(s.frames.Bytes()) {
			return bytes.Clone(s.frames.Bytes()), nil
		}
		s.Close()
		return nil, errors.New("invalid live codex response")
	}
	s.Close()
	if err := s.frames.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

func (s *liveCodexStream) Close() error {
	s.close.Do(func() {
		s.cancel()
		s.upload.Close()
		s.body.Close()
	})
	return nil
}
