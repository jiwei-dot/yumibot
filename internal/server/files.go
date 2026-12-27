package server

import (
	"errors"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/fsroot"
	"github.com/jiwei/agent-sandbox/internal/store"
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
	root, err := s.workspace(u.ID)
	if err != nil {
		return err
	}
	defer root.Close()
	name := r.URL.Query().Get("path")
	if name == "" {
		name = "."
	}
	files, err := root.ListDir(name)
	if err != nil {
		return control.ErrInvalidRequest
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name() < files[j].Name() })
	entries := make([]object, 0, len(files))
	for _, file := range files {
		info, err := file.Info()
		if err != nil {
			return err
		}
		entries = append(entries, object{"name": file.Name(), "is_dir": file.IsDir(), "size_bytes": info.Size()})
	}
	reply(w, 200, object{"path": name, "entries": entries})
	return nil
}

func (s *Server) download(w http.ResponseWriter, r *http.Request, u store.User) error {
	root, err := s.workspace(u.ID)
	if err != nil {
		return err
	}
	defer root.Close()
	fsroot.SafeDownload(w, root, r.URL.Query().Get("path"))
	return nil
}

func (s *Server) preview(w http.ResponseWriter, r *http.Request, u store.User) error {
	root, err := s.workspace(u.ID)
	if err != nil {
		return err
	}
	defer root.Close()
	fsroot.SafeImagePreview(w, root, r.URL.Query().Get("path"))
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
