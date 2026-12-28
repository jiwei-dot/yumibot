package contract

import (
	"context"
	"io"
	"io/fs"
	"iter"
)

// TurnRunnerClient is a C2 client bound to one authenticated sandbox.
// StreamRun yields ordered chunks until exit, cancellation or a transport error.
// KillTree kills turnID and every descendant run in the same task tree.
type TurnRunnerClient interface {
	StartRun(ctx context.Context, spec RunSpec) (RunHandle, error)
	StreamRun(ctx context.Context, turnID string) iter.Seq2[RunChunk, error]
	KillTree(ctx context.Context, turnID string) error
	Health(ctx context.Context) error
}

// RunSpec starts Command in WorkDir (defaulting to /workspace), or in a
// per-run temporary directory when Ephemeral is true.
type RunSpec struct {
	TurnID       string            `json:"turn_id"`
	ParentTurnID string            `json:"parent_turn_id,omitempty"`
	RootTurnID   string            `json:"root_turn_id"`
	WorkDir      string            `json:"work_dir,omitempty"`
	Ephemeral    bool              `json:"ephemeral,omitempty"`
	Command      string            `json:"command"`
	Args         []string          `json:"args,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	Stdin        string            `json:"stdin,omitempty"`
}

type RunHandle struct {
	TurnID string `json:"turn_id"`
}

// RunChunk carries stdout or stderr bytes (base64 in JSON). The final
// chunk carries only ExitCode, including zero for a successful run.
type RunChunk struct {
	Stream   string `json:"stream,omitempty"`
	Data     []byte `json:"data,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

// RunBuildInput carries everything an EngineRunner needs to construct a
// zero-credential in-container CLI invocation.
type RunBuildInput struct {
	Turn        Turn
	Prompt      string
	SessionID   string
	WorkDir     string
	Ephemeral   bool
	GatewayURL  string
	DelegateURL string
	Lease       Lease
}

// EngineRunner adapts a CLI to C2. ParseStream consumes StreamRun directly.
type EngineRunner interface {
	Kind() EngineKind
	BuildRunSpec(in RunBuildInput) (RunSpec, error)
	ParseStream(turnID string, chunks iter.Seq2[RunChunk, error]) iter.Seq2[TurnEvent, error]
}

// WorkspaceRoot is the fsroot capability for a single workspace. All names
// are relative to the root. Callers close the returned streams.
type WorkspaceRoot interface {
	OpenRead(name string) (io.ReadCloser, error)
	CreateWrite(name string) (io.WriteCloser, error)
	ListDir(name string) ([]fs.DirEntry, error)
	MkdirAll(name string) error
	StatRegular(name string) (fs.FileInfo, error)
}
