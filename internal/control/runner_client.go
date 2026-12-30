package control

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type RunnerClient struct{ internalClient }

var _ contract.TurnRunnerClient = (*RunnerClient)(nil)
var _ contract.DesktopClient = (*RunnerClient)(nil)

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

func (c *RunnerClient) CaptureDesktop(ctx context.Context, maxWidth int) (contract.DesktopFrame, error) {
	var frame contract.DesktopFrame
	path := "/desktop/frame?max_width=" + strconv.Itoa(maxWidth)
	if err := c.call(ctx, http.MethodGet, path, nil, &frame); err != nil {
		// Never expose an epoch or image from a partially decoded frame.
		return contract.DesktopFrame{}, err
	}
	return frame, nil
}

// Older runners and desktops without AT-SPI2 still support pixel vision.
func (c *RunnerClient) InspectA11y(ctx context.Context) (contract.DesktopA11yTree, error) {
	ctx, cancel := context.WithTimeout(ctx, 650*time.Millisecond)
	defer cancel()
	var tree contract.DesktopA11yTree
	if err := c.call(ctx, http.MethodGet, "/desktop/a11y", nil, &tree); err != nil {
		return contract.DesktopA11yTree{}, nil
	}
	return tree, nil
}

func (c *RunnerClient) PerformDesktopAction(ctx context.Context, action contract.DesktopAction) (out contract.DesktopActionResult, err error) {
	err = c.call(ctx, http.MethodPost, "/desktop/act", action, &out)
	return
}

func (c *RunnerClient) ResetDesktopControl(ctx context.Context, controlEpoch int64) error {
	return c.call(ctx, http.MethodPost, "/desktop/control", map[string]int64{"control_epoch": controlEpoch}, nil)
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
