package control

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type RunnerClient struct{ internalClient }

var _ contract.TurnRunnerClient = (*RunnerClient)(nil)

func NewRunnerClient(endpoint, runnerToken string) *RunnerClient {
	return &RunnerClient{newInternalClient(endpoint, runnerToken)}
}

func (c *RunnerClient) StartRun(ctx context.Context, spec contract.RunSpec) (out contract.RunHandle, err error) {
	err = c.call(ctx, http.MethodPost, "/runs", spec, &out)
	return
}

func (c *RunnerClient) KillTree(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/runs/kill-tree/"+url.PathEscape(id), nil, nil)
}

func (c *RunnerClient) Health(ctx context.Context) error {
	return c.call(ctx, http.MethodGet, "/health", nil, nil)
}

// StreamRun requires an explicit exit chunk. A disconnected stream must never
// be interpreted as a successful process exit.
func (c *RunnerClient) StreamRun(ctx context.Context, id string) iter.Seq2[contract.RunChunk, error] {
	return func(yield func(contract.RunChunk, error) bool) {
		body, err := c.request(ctx, http.MethodGet, "/runs/"+url.PathEscape(id)+"/stream", nil, "text/event-stream")
		if err != nil {
			yield(contract.RunChunk{}, err)
			return
		}
		defer body.Close()
		const maxFrame = 8 << 20
		scanner := bufio.NewScanner(body)
		scanner.Buffer(nil, maxFrame)
		var frame strings.Builder
		for scanner.Scan() {
			line := scanner.Text()
			if data, ok := strings.CutPrefix(line, "data:"); ok {
				if frame.Len()+len(data)+1 > maxFrame {
					yield(contract.RunChunk{}, bufio.ErrTooLong)
					return
				}
				frame.WriteString(data)
				frame.WriteByte('\n')
			}
			if line != "" || frame.Len() == 0 {
				continue
			}
			var chunk contract.RunChunk
			if err := json.Unmarshal([]byte(frame.String()), &chunk); err != nil {
				yield(contract.RunChunk{}, err)
				return
			}
			frame.Reset()
			if !yield(chunk, nil) || chunk.ExitCode != nil {
				return
			}
		}
		err = scanner.Err()
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		yield(contract.RunChunk{}, err)
	}
}
