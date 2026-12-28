// Package fsroot confines host file access to a single Linux workspace.
package fsroot

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"golang.org/x/sys/unix"
)

// WorkspacesDir contains the Cloud Workspace directories under the legacy root.
const WorkspacesDir = ".workspaces"

type Root struct {
	root   *os.File
	legacy bool
}

var _ contract.WorkspaceRoot = (*Root)(nil)

func Open(workspaceDir string) (*Root, error) {
	dir, err := os.OpenFile(workspaceDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	return &Root{root: dir, legacy: true}, nil
}

// OpenSubdir pins an existing subdirectory, including a Cloud Workspace under
// WorkspacesDir. The caller selects the scope, then uses relative paths within it.
func OpenSubdir(workspaceDir, relSubdir string) (*Root, error) {
	return subdir(workspaceDir, relSubdir, false)
}

// EnsureSubdir creates missing directories while pinning each path component.
func EnsureSubdir(workspaceDir, relSubdir string) (*Root, error) {
	return subdir(workspaceDir, relSubdir, true)
}

// EnsureSubdir pins or creates a subdirectory under an already opened Root,
// including Cloud Workspaces under WorkspacesDir.
func (r *Root) EnsureSubdir(relSubdir string) (*Root, error) {
	if relSubdir == "." {
		return nil, fs.ErrInvalid
	}
	dir, err := r.walkDir(relSubdir, true)
	if err != nil {
		return nil, err
	}
	return &Root{root: dir}, nil
}

func subdir(workspaceDir, relSubdir string, create bool) (*Root, error) {
	if relSubdir == "." {
		return nil, fs.ErrInvalid
	}
	parent, err := Open(workspaceDir)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	dir, err := parent.walkDir(relSubdir, create)
	if err != nil {
		return nil, err
	}
	return &Root{root: dir}, nil
}

func (r *Root) Close() error { return r.root.Close() }

// Pin one component at a time so a concurrent rename cannot swap in a link.
func openAt(parent *os.File, base string, flags int, mode uint32) (*os.File, error) {
	conn, err := parent.SyscallConn()
	if err != nil {
		return nil, err
	}
	var fd int
	var openErr error
	if err := conn.Control(func(parentFD uintptr) {
		fd, openErr = unix.Openat(int(parentFD), base, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	}); err != nil {
		return nil, err
	}
	if openErr != nil {
		return nil, &fs.PathError{Op: "openat", Path: base, Err: openErr}
	}
	return os.NewFile(uintptr(fd), base), nil
}

func valid(name string) bool {
	return fs.ValidPath(name) && !strings.ContainsAny(name, "\x00\\")
}

func (r *Root) reserved(name string) bool {
	return r.legacy && strings.HasPrefix(name, WorkspacesDir)
}

func (r *Root) directory(name string, create bool) (*os.File, error) {
	if r.reserved(name) {
		return nil, fs.ErrInvalid
	}
	return r.walkDir(name, create)
}

// Only subdir may bypass the legacy namespace check.
func (r *Root) walkDir(name string, create bool) (*os.File, error) {
	if !valid(name) {
		return nil, fs.ErrInvalid
	}
	// Each listing or snapshot needs its own directory offset.
	dir, err := openAt(r.root, ".", unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if err != nil || name == "." {
		return dir, err
	}
	for part := range strings.SplitSeq(name, "/") {
		if create {
			err = unix.Mkdirat(int(dir.Fd()), part, 0o750)
			if err != nil && !errors.Is(err, fs.ErrExist) {
				dir.Close()
				return nil, &fs.PathError{Op: "mkdirat", Path: part, Err: err}
			}
		}
		next, err := openAt(dir, part, unix.O_DIRECTORY|unix.O_RDONLY, 0)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

func (r *Root) MkdirAll(name string) error {
	dir, err := r.directory(name, true)
	if err != nil {
		return err
	}
	return dir.Close()
}

func (r *Root) ListDir(name string) ([]fs.DirEntry, error) {
	dir, err := r.directory(name, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	// Go 1.26 Readdir may look up metadata by pathname. Resolve each name
	// relative to the pinned directory and return a snapshot instead.
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	entries := make([]fs.DirEntry, 0, len(names))
	for _, base := range names {
		if !valid(base) || (name == "." && r.reserved(base)) {
			continue
		}
		info, err := statAt(dir, base)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() || info.IsDir() {
			entries = append(entries, fs.FileInfoToDirEntry(info))
		}
	}
	return entries, nil
}

func (r *Root) parent(name string) (*os.File, error) {
	if !valid(name) || name == "." || r.reserved(name) {
		return nil, fs.ErrInvalid
	}
	return r.directory(path.Dir(name), false)
}

// CreateWrite creates a new upload exclusively. Never truncate existing files,
// including hard links, or open a device supplied by the workspace.
func (r *Root) CreateWrite(name string) (io.WriteCloser, error) {
	dir, err := r.parent(name)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	f, err := openAt(dir, path.Base(name), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o640)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func statAt(dir *os.File, base string) (fs.FileInfo, error) {
	// O_PATH inspects the inode without opening a device or waiting for a FIFO.
	f, err := openAt(dir, base, unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

func statRegular(dir *os.File, base string) (fs.FileInfo, error) {
	info, err := statAt(dir, base)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fs.ErrInvalid
	}
	return info, nil
}

func (r *Root) StatRegular(name string) (fs.FileInfo, error) {
	dir, err := r.parent(name)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return statRegular(dir, path.Base(name))
}

func (r *Root) OpenRead(name string) (io.ReadCloser, error) {
	f, _, err := r.openRegular(name)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// openRegular returns the verified descriptor and its own metadata so streaming
// callers can validate and serve the same file even if the path is replaced.
func (r *Root) openRegular(name string) (*os.File, fs.FileInfo, error) {
	dir, err := r.parent(name)
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	base := path.Base(name)
	want, err := statRegular(dir, base)
	if err != nil {
		return nil, nil, err
	}
	f, err := openAt(dir, base, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	got, err := f.Stat()
	if err != nil || !got.Mode().IsRegular() || !os.SameFile(want, got) {
		f.Close()
		return nil, nil, fs.ErrInvalid
	}
	return f, got, nil
}

// SafeDownload serves regular files as opaque attachments without exposing host paths.
func SafeDownload(w http.ResponseWriter, root contract.WorkspaceRoot, relPath string) {
	SafeDownloadAs(w, root, relPath, path.Base(relPath))
}

// SafeDownloadAs uses the display name only for the attachment header.
func SafeDownloadAs(w http.ResponseWriter, root contract.WorkspaceRoot, relPath, name string) {
	info, err := root.StatRegular(relPath)
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	f, err := root.OpenRead(relPath)
	if err != nil {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "application/octet-stream")
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "." || name == ".." || name == "/" {
		name = path.Base(relPath)
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	io.Copy(w, f)
}

const maxPreviewBytes = 16 << 20

func previewContentType(relPath string, head []byte) (string, bool) {
	switch strings.ToLower(path.Ext(relPath)) {
	case ".png":
		return "image/png", http.DetectContentType(head) == "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg", http.DetectContentType(head) == "image/jpeg"
	case ".gif":
		return "image/gif", http.DetectContentType(head) == "image/gif"
	case ".webp":
		return "image/webp", http.DetectContentType(head) == "image/webp"
	case ".avif":
		prefix := head[:min(len(head), 64)]
		return "image/avif", len(head) >= 12 && string(head[4:8]) == "ftyp" &&
			(bytes.Contains(prefix, []byte("avif")) || bytes.Contains(prefix, []byte("avis")))
	case ".svg":
		trimmed := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(string(head), "\xef\xbb\xbf")))
		return "image/svg+xml", strings.HasPrefix(trimmed, "<svg") ||
			(strings.HasPrefix(trimmed, "<?xml") && strings.Contains(trimmed, "<svg"))
	default:
		return "", false
	}
}

// SafeImagePreview serves validated workspace images inline under a sandboxed CSP.
func SafeImagePreview(w http.ResponseWriter, root contract.WorkspaceRoot, relPath string) {
	info, err := root.StatRegular(relPath)
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	if info.Size() > maxPreviewBytes {
		http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
		return
	}
	f, err := root.OpenRead(relPath)
	if err != nil {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	head := make([]byte, 4096)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	head = head[:n]
	ct, ok := previewContentType(relPath, head)
	if !ok {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": path.Base(relPath)}))
	_, _ = w.Write(head)
	_, _ = io.Copy(w, io.LimitReader(f, maxPreviewBytes-int64(len(head))))
}
