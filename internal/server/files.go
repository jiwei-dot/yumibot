package server

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/fsroot"
	"github.com/jiwei-dot/yumibot/internal/store"
)

func (s *Server) sandboxAction(w http.ResponseWriter, r *http.Request, u store.User) error {
	action := s.sandbox.Status
	switch r.URL.Path {
	case "/api/sandbox/wake":
		action = s.sandbox.Wake
	case "/api/sandbox/reset":
		action = s.sandbox.Reset
	}
	info, err := action(r.Context(), u.ID)
	if err != nil {
		return err
	}
	reply(w, 200, object{"sandbox": info})
	return nil
}

func (s *Server) workspace(id string) (*fsroot.Root, error) {
	dir, err := s.sandbox.WorkspaceDir(id)
	if err != nil {
		return nil, err
	}
	return fsroot.Open(dir)
}

func (s *Server) files(w http.ResponseWriter, r *http.Request, u store.User) error {
	q := r.URL.Query()
	action := path.Base(r.URL.Path)
	name := q.Get("path")
	if action == "files" && name == "" {
		name = "."
	}
	kind := contract.WorkspaceKind(q.Get("workspace_kind"))
	if kind == contract.WorkspaceNone {
		if action != "files" {
			return sql.ErrNoRows
		}
		reply(w, 200, object{"path": name, "entries": []contract.LocalEntry{}})
		return nil
	}
	// Validate before prefixing. Cleaning a traversal after joining could move
	// a lookup into a sibling project or back into the legacy workspace.
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00") {
		if action == "files" {
			return control.ErrInvalidRequest
		}
		return sql.ErrNoRows
	}
	var root *fsroot.Root
	var err error
	switch kind {
	case "":
		if q.Has("workspace_id") || q.Has("device_id") || q.Has("root_id") {
			return control.ErrInvalidRequest
		}
		root, err = s.workspace(u.ID)
	case contract.WorkspaceLocal:
		return s.localFiles(w, r, u.ID, q.Get("device_id"), q.Get("root_id"), action, name)
	case contract.WorkspaceCloud:
		ws, err := s.db.GetCloudWorkspace(r.Context(), u.ID, q.Get("workspace_id"))
		if err != nil {
			return err
		}
		dir, err := s.sandbox.WorkspaceDir(u.ID)
		if err != nil {
			return err
		}
		sub := fsroot.WorkspacesDir + "/" + ws.DirName
		if action == "files" && name == "." {
			root, err = fsroot.EnsureSubdir(dir, sub)
		} else {
			root, err = fsroot.OpenSubdir(dir, sub)
		}
		if err != nil {
			if action == "files" {
				return control.ErrInvalidRequest
			}
			return sql.ErrNoRows
		}
	default:
		return control.ErrInvalidRequest
	}
	if err != nil {
		return err
	}
	defer root.Close()
	switch action {
	case "files":
		files, err := root.ListDir(name)
		if err != nil {
			return control.ErrInvalidRequest
		}
		entries := make([]contract.LocalEntry, 0, len(files))
		for _, file := range files {
			info, err := file.Info()
			if err != nil {
				return err
			}
			entries = append(entries, contract.LocalEntry{Name: file.Name(), IsDir: file.IsDir(), SizeBytes: info.Size()})
		}
		replyDirectory(w, name, entries)
	case "download":
		fsroot.SafeDownload(w, root, name)
	case "preview":
		fsroot.SafeImagePreview(w, root, name)
	case "media":
		fsroot.SafeMedia(w, r, root, name)
	case "source":
		fsroot.SafeSource(w, root, name)
	}
	return nil
}

func replyDirectory(w http.ResponseWriter, name string, entries []contract.LocalEntry) {
	if entries == nil {
		entries = []contract.LocalEntry{}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	reply(w, 200, object{"path": name, "entries": entries})
}

func (s *Server) localFiles(w http.ResponseWriter, r *http.Request, user, device, root, action, name string) error {
	ctx := r.Context()
	if _, err := s.db.GetLocalDevice(ctx, user, device); err != nil {
		return err
	}
	if _, err := control.MountedRoot(s.localBridge, user, device, root); err != nil {
		return err
	}
	if action == "files" {
		entries, err := s.localBridge.ListDir(ctx, user, device, root, name)
		if err != nil {
			return sql.ErrNoRows
		}
		replyDirectory(w, name, entries)
		return nil
	}
	var limit int64 = 128 << 20
	switch action {
	case "preview":
		limit = 16 << 20
	case "source":
		limit = 2 << 20
	}
	data, _, err := s.localBridge.ReadFile(ctx, user, device, root, name, limit)
	if err != nil {
		return sql.ErrNoRows
	}
	if int64(len(data)) > limit {
		return errLarge
	}
	// Neither the extension nor a device-supplied MIME type can opt a file
	// into active content on the application origin.
	contentType := "application/octet-stream"
	if action == "source" {
		contentType = "text/plain; charset=utf-8"
	} else if action == "preview" || action == "media" {
		detected := http.DetectContentType(data)
		switch detected {
		case "image/png", "image/jpeg", "image/gif", "image/webp", "video/mp4", "video/webm", "audio/mpeg", "audio/ogg", "audio/wave":
			contentType = detected
		}
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(data))
	return nil
}

func (s *Server) openAttachment(r *http.Request, u store.User) (root *fsroot.Root, rel, name string, err error) {
	a, err := s.db.Attachment(r.Context(), u.ID, r.PathValue("id"), r.PathValue("attachmentID"))
	if err != nil {
		return nil, "", "", err
	}
	rel, ok := strings.CutPrefix(a.WorkspacePath, "/workspace/")
	if !ok {
		return nil, "", "", sql.ErrNoRows
	}
	root, err = s.workspace(u.ID)
	return root, rel, a.Name, err
}

func (s *Server) attachmentPreview(w http.ResponseWriter, r *http.Request, u store.User) error {
	root, rel, _, err := s.openAttachment(r, u)
	if err != nil {
		return err
	}
	defer root.Close()
	switch strings.ToLower(path.Ext(rel)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".svg":
		fsroot.SafeImagePreview(w, root, rel)
	case ".mp4", ".webm", ".mp3", ".wav", ".ogg", ".m4a":
		fsroot.SafeMedia(w, r, root, rel)
	default:
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
	}
	return nil
}

func (s *Server) attachmentDownload(w http.ResponseWriter, r *http.Request, u store.User) error {
	root, rel, name, err := s.openAttachment(r, u)
	if err != nil {
		return err
	}
	defer root.Close()
	fsroot.SafeDownloadAs(w, root, rel, name)
	return nil
}

func safeName(raw string) string {
	base := path.Base(strings.ReplaceAll(raw, "\\", "/"))
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || strings.ContainsRune("._-", r) {
			return r
		}
		return '_'
	}, base)
}

const maxUpload = 32 << 20

func (s *Server) upload(w http.ResponseWriter, r *http.Request, u store.User) error {
	ctx := r.Context()
	th, err := s.db.Thread(ctx, u.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+(1<<20))
	// Parse and size-check before creating a workspace file. The standard
	// multipart reader spills large parts to temporary storage and bounds RAM.
	if err = r.ParseMultipartForm(1 << 20); err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return errLarge
		}
		return control.ErrInvalidRequest
	}
	defer r.MultipartForm.RemoveAll()
	parts := r.MultipartForm.File["file"]
	if len(parts) != 1 || len(r.MultipartForm.File) != 1 {
		return control.ErrInvalidRequest
	}
	part := parts[0]
	if part.Size > maxUpload {
		return errLarge
	}
	name := safeName(part.Filename)
	if name == "." || name == ".." || len(name) > 218 {
		return control.ErrInvalidRequest
	}
	src, err := part.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	root, err := s.workspace(u.ID)
	if err != nil {
		return err
	}
	defer root.Close()
	if err = root.MkdirAll(".uploads"); err != nil {
		return control.ErrInvalidRequest
	}
	id := uuid.NewString()
	rel := ".uploads/" + id + "-" + name
	f, err := root.CreateWrite(rel)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, src)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	a := contract.AttachmentRef{ID: id, UserID: u.ID, ThreadID: th.ID, Name: name, WorkspacePath: "/workspace/" + rel, SizeBytes: part.Size}
	if err = s.db.CreateAttachment(ctx, a); err != nil {
		return err
	}
	reply(w, 201, object{"attachment": contract.ProjectedFile{ID: id, Name: name, SizeBytes: a.SizeBytes}})
	return nil
}
