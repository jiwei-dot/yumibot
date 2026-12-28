package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

// A reconnect can reduce permissions. It cannot upgrade a read-only lease.
func (o *Orchestrator) localAccess(ctx context.Context, user string, w *contract.WorkspaceRef) contract.WorkspaceAccessMode {
	db, ok := o.cfg.Store.(workspaceStore)
	if !ok {
		return ""
	}
	d, err := db.GetLocalDevice(ctx, user, w.DeviceID)
	if err != nil || d.UserID != user || d.ID != w.DeviceID || !d.RevokedAt.IsZero() {
		return ""
	}
	root, err := MountedRoot(o.localBridge, user, d.ID, w.RootID)
	if err != nil {
		return ""
	}
	if w.AccessMode == contract.WorkspaceReadWrite && root.AccessMode == contract.WorkspaceReadWrite {
		return contract.WorkspaceReadWrite
	}
	return contract.WorkspaceReadOnly
}

func (o *Orchestrator) callLocal(ctx context.Context, t *task, user, name string, args json.RawMessage) (any, error) {
	var in struct {
		Path       string  `json:"path"`
		Query      string  `json:"query"`
		MaxBytes   int     `json:"max_bytes"`
		MaxResults int     `json:"max_results"`
		Content    *string `json:"content"`
		Expected   string  `json:"expected_sha256"`
		CreateDirs bool    `json:"create_dirs"`
		Old        string  `json:"old_text"`
		New        *string `json:"new_text"`
	}
	if len(args) == 0 && name == "local_list" {
		args = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&in) != nil || string(args) == "null" || in.MaxBytes < 0 || in.MaxResults < 0 {
		return nil, ErrInvalidRequest
	}
	dir := name == "local_list" || name == "local_search"
	if dir && in.Path == "" {
		in.Path = "."
	}
	if !fs.ValidPath(in.Path) || strings.ContainsAny(in.Path, "\\\x00") || !dir && in.Path == "." {
		return nil, ErrInvalidRequest
	}
	// Cancel outstanding operations when this root stops, even if the HTTP client stays connected.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(t.ctx, cancel)
	defer stop()
	if t.ctx.Err() != nil {
		return nil, ErrForbidden
	}
	b := o.localBridge
	device, root := t.turn.Workspace.DeviceID, t.turn.Workspace.RootID
	switch name {
	case "local_list":
		entries, err := b.ListDir(ctx, user, device, root, in.Path)
		return object{"entries": entries}, err
	case "local_read":
		if in.MaxBytes == 0 {
			in.MaxBytes = 64 << 10
		}
		return b.ReadText(ctx, user, device, root, in.Path, min(in.MaxBytes, 1<<20))
	case "local_search":
		if in.Query == "" {
			return nil, ErrInvalidRequest
		}
		if in.MaxResults == 0 {
			in.MaxResults = 50
		}
		matches, err := b.Search(ctx, user, device, root, in.Query, in.Path, min(in.MaxResults, 500))
		return object{"matches": matches}, err
	case "local_write":
		if in.Content == nil {
			return nil, ErrInvalidRequest
		}
		return b.WriteFile(ctx, user, device, root, in.Path, *in.Content, in.Expected, in.CreateDirs)
	case "local_patch":
		if in.Old == "" || in.New == nil {
			return nil, ErrInvalidRequest
		}
		return b.PatchFile(ctx, user, device, root, in.Path, in.Old, *in.New, in.Expected)
	case "local_mkdir":
		return object{"path": in.Path}, b.Mkdir(ctx, user, device, root, in.Path)
	}
	return nil, ErrInvalidRequest
}
