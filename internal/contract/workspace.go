package contract

import (
	"context"
	"net/http"
	"time"
)

type WorkspaceKind string

const (
	WorkspaceNone  WorkspaceKind = "none"
	WorkspaceCloud WorkspaceKind = "cloud"
	WorkspaceLocal WorkspaceKind = "local"
)

type WorkspaceAccessMode string

const (
	WorkspaceReadOnly  WorkspaceAccessMode = "read_only"
	WorkspaceReadWrite WorkspaceAccessMode = "read_write"
)

// WorkspaceRef identifies the workspace bound to a thread or turn.
// Legacy threads with empty kind/id preserve the default /workspace root.
type WorkspaceRef struct {
	Kind       WorkspaceKind       `json:"kind"`
	ID         string              `json:"id,omitempty"`
	Name       string              `json:"name,omitempty"`
	DeviceID   string              `json:"device_id,omitempty"`
	DeviceName string              `json:"device_name,omitempty"`
	RootID     string              `json:"root_id,omitempty"`
	AccessMode WorkspaceAccessMode `json:"access_mode,omitempty"`
	Online     bool                `json:"online,omitempty"`
}

// CloudWorkspace is a named project directory under the user's cloud sandbox.
type CloudWorkspace struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id,omitempty"`
	Name      string    `json:"name"`
	DirName   string    `json:"dir_name,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitempty,omitzero"`
}

// LocalRoot is a user-authorized directory exposed by a paired local device.
type LocalRoot struct {
	ID         string              `json:"id"`
	Name       string              `json:"name"`
	AccessMode WorkspaceAccessMode `json:"access_mode"`
}

// LocalDevice is a paired user computer connected over an outbound WSS bridge.
type LocalDevice struct {
	ID         string      `json:"id"`
	UserID     string      `json:"user_id,omitempty"`
	Name       string      `json:"name"`
	Platform   string      `json:"platform,omitempty"`
	Online     bool        `json:"online"`
	Roots      []LocalRoot `json:"roots,omitempty"`
	LastSeenAt time.Time   `json:"last_seen_at,omitempty,omitzero"`
	CreatedAt  time.Time   `json:"created_at,omitempty,omitzero"`
	RevokedAt  time.Time   `json:"revoked_at,omitempty,omitzero"`
}

// EngineCapabilities declares which workspace features an engine supports in V1.
type EngineCapabilities struct {
	SupportsCloudFiles bool `json:"supports_cloud_files"`
	SupportsLocalMCP   bool `json:"supports_local_mcp"`
}

// CapabilitiesFor reports each engine's workspace support. Antigravity is
// text-only in V1 and does not support Cloud or Local workspace tools.
func CapabilitiesFor(engine EngineKind) EngineCapabilities {
	if engine == EngineAntigravity {
		return EngineCapabilities{SupportsCloudFiles: false, SupportsLocalMCP: false}
	}
	return EngineCapabilities{SupportsCloudFiles: true, SupportsLocalMCP: true}
}

type LocalEntry struct {
	Name      string `json:"name"`
	IsDir     bool   `json:"is_dir"`
	SizeBytes int64  `json:"size_bytes"`
}

type LocalReadResult struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	Truncated bool   `json:"truncated,omitempty"`
}

type LocalWriteResult struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	Created   bool   `json:"created"`
}

type LocalSearchMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// LocalBridge routes authenticated file and MCP operations to a user's paired
// local device over its outbound WebSocket connection.
type LocalBridge interface {
	ServeDeviceWS(w http.ResponseWriter, r *http.Request, userID, deviceID string)
	DeviceOnline(userID, deviceID string) (online bool, roots []LocalRoot)
	DisconnectDevice(userID, deviceID string)
	ListDir(ctx context.Context, userID, deviceID, rootID, relPath string) ([]LocalEntry, error)
	ReadText(ctx context.Context, userID, deviceID, rootID, relPath string, maxBytes int) (LocalReadResult, error)
	ReadFile(ctx context.Context, userID, deviceID, rootID, relPath string, maxBytes int64) (data []byte, name string, err error)
	WriteFile(ctx context.Context, userID, deviceID, rootID, relPath, content, expectedSHA256 string, createDirs bool) (LocalWriteResult, error)
	PatchFile(ctx context.Context, userID, deviceID, rootID, relPath, oldText, newText, expectedSHA256 string) (LocalWriteResult, error)
	Mkdir(ctx context.Context, userID, deviceID, rootID, relPath string) error
	Search(ctx context.Context, userID, deviceID, rootID, query, relPath string, maxResults int) ([]LocalSearchMatch, error)
}
