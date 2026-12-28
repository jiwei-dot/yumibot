// Package localbridge connects a paired device's authorized directories to the control plane.
package localbridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

var (
	ErrDeviceOffline = errors.New("local device offline")
	ErrRootNotFound  = errors.New("local root not found")
	ErrReadOnly      = errors.New("local root is read-only")
	ErrConflict      = errors.New("local file SHA-256 conflict")
	ErrInvalidPath   = errors.New("invalid local path")
	ErrTooLarge      = errors.New("local file or message too large")
	errBinary        = errors.New("not UTF-8 text")
	errMatch         = errors.New("old text must match exactly once")
)

const (
	maxText     = 256 << 10
	maxDownload = 16 << 20
	maxWrite    = 4 << 20
	maxEntries  = 500
	maxMatches  = 50
	maxMounts   = 128
)

// Mount.Path stays on the device. Reusing a name for another directory must
// not silently redirect a previously bound workspace to the new directory.
type Mount struct {
	Name, Path string
	AccessMode contract.WorkspaceAccessMode
}

type mountedRoot struct {
	contract.LocalRoot
	dir *os.Root
}

// FS is immutable after construction. Mutations are serialized across all
// mounts, including overlapping mounts, for compare-and-write operations.
type FS struct {
	roots    map[string]mountedRoot
	mutation chan struct{}
	ctx      context.Context
}

func NewFS(mounts ...Mount) (*FS, error) {
	if len(mounts) > maxMounts {
		return nil, errors.New("too many mounted directories")
	}
	f := &FS{roots: make(map[string]mountedRoot), mutation: make(chan struct{}, 1), ctx: context.Background()}
	names := make(map[string]bool)
	for _, m := range mounts {
		if m.AccessMode == "" {
			m.AccessMode = contract.WorkspaceReadWrite
		}
		if names[m.Name] || strings.TrimSpace(m.Name) == "" || len(m.Name) > 128 || !utf8.ValidString(m.Name) ||
			(m.AccessMode != contract.WorkspaceReadOnly && m.AccessMode != contract.WorkspaceReadWrite) {
			f.Close()
			return nil, errors.New("invalid or duplicate mount name or access mode")
		}
		names[m.Name] = true
		dir, err := openMount(m.Path)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("mount %q: %w", m.Name, err)
		}
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(m.Name+"\x00"+dir.Name())))[:32]
		f.roots[id] = mountedRoot{contract.LocalRoot{ID: id, Name: m.Name, AccessMode: m.AccessMode}, dir}
	}
	return f, nil
}

func (f *FS) Close() error {
	var err error
	for _, r := range f.roots {
		err = errors.Join(err, r.dir.Close())
	}
	return err
}

func (f *FS) Roots() []contract.LocalRoot {
	roots := make([]contract.LocalRoot, 0, len(f.roots))
	for _, r := range f.roots {
		roots = append(roots, r.LocalRoot)
	}
	slices.SortFunc(roots, func(a, b contract.LocalRoot) int { return strings.Compare(a.Name, b.Name) })
	return roots
}

func sensitive(p string) bool {
	prev := ""
	for part := range strings.SplitSeq(strings.ToLower(p), "/") {
		switch part {
		case ".ssh", ".aws", ".gnupg", ".kube", ".codex", ".claude", ".grok", ".dsh":
			return true
		case "gcloud":
			if prev == ".config" {
				return true
			}
		default:
			if prev == "yumibot-local" && (part == "device.json" || strings.HasPrefix(part, ".device-")) {
				return true
			}
		}
		prev = part
	}
	return false
}

func openMount(p string) (*os.Root, error) {
	if strings.TrimSpace(p) == "" {
		return nil, ErrInvalidPath
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	if filepath.Dir(resolved) == resolved || sensitive(filepath.ToSlash(abs)) || sensitive(filepath.ToSlash(resolved)) {
		return nil, ErrInvalidPath
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, ErrInvalidPath
	}
	if home, err := os.UserHomeDir(); err == nil {
		if h, err := os.Stat(home); err == nil && os.SameFile(info, h) {
			return nil, ErrInvalidPath
		}
	}
	dir, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, err
	}
	if got, err := dir.Stat("."); err != nil || !os.SameFile(info, got) {
		dir.Close()
		return nil, ErrInvalidPath
	}
	return dir, nil
}

// Wire paths always use slash separators, even on Windows.
func validPath(p string) bool {
	if !fs.ValidPath(p) || len(p) > 4096 || strings.ContainsAny(p, "\x00\\:") || sensitive(p) {
		return false
	}
	if p == "." {
		return true
	}
	for part := range strings.SplitSeq(p, "/") {
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
		stem, _, _ := strings.Cut(part, ".")
		stem = strings.ToUpper(strings.TrimRight(stem, " "))
		switch stem {
		case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
			return false
		}
		if strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT") {
			switch stem[3:] {
			case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return false
			}
		}
	}
	return true
}

func (f *FS) root(id, p string, write bool) (*os.Root, error) {
	r, ok := f.roots[id]
	if !ok {
		return nil, ErrRootNotFound
	}
	if write && r.AccessMode != contract.WorkspaceReadWrite {
		return nil, ErrReadOnly
	}
	if !validPath(p) || (p == "." && write) || sensitive(filepath.ToSlash(r.dir.Name())+"/"+p) {
		return nil, ErrInvalidPath
	}
	return r.dir, f.ctx.Err()
}

// Pin each directory and check identity since os.Root permits in-tree links.
func directory(root *os.Root, p string, create bool) (*os.Root, error) {
	dir, err := root.OpenRoot(".")
	if err != nil || p == "." {
		return dir, err
	}
	for part := range strings.SplitSeq(p, "/") {
		if create {
			if err := dir.Mkdir(part, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
				dir.Close()
				return nil, err
			}
		}
		info, err := dir.Lstat(part)
		if err != nil || !info.IsDir() {
			dir.Close()
			if err != nil {
				return nil, err
			}
			return nil, ErrInvalidPath
		}
		next, err := dir.OpenRoot(part)
		dir.Close()
		if err != nil {
			return nil, err
		}
		if got, err := next.Stat("."); err != nil || !os.SameFile(info, got) {
			next.Close()
			return nil, ErrInvalidPath
		}
		dir = next
	}
	return dir, nil
}

func openRegular(dir *os.Root, base string) (*os.File, error) {
	info, err := dir.Lstat(base)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrInvalidPath
	}
	file, err := dir.Open(base)
	if err != nil {
		return nil, err
	}
	if got, err := file.Stat(); err != nil || !got.Mode().IsRegular() || !os.SameFile(info, got) {
		file.Close()
		return nil, ErrInvalidPath
	}
	return file, nil
}

func (f *FS) open(id, p string) (*os.File, error) {
	root, err := f.root(id, p, false)
	if err != nil {
		return nil, err
	}
	parent, err := directory(root, path.Dir(p), false)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	return openRegular(parent, path.Base(p))
}

func (f *FS) ListDir(id, p string) ([]contract.LocalEntry, error) {
	if p == "" {
		p = "."
	}
	root, err := f.root(id, p, false)
	if err != nil {
		return nil, err
	}
	dir, err := directory(root, p, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	file, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	names, err := file.Readdirnames(maxEntries)
	if err != nil && err != io.EOF {
		return nil, err
	}
	slices.Sort(names)
	entries := make([]contract.LocalEntry, 0, len(names))
	for _, name := range names {
		if err := f.ctx.Err(); err != nil {
			return nil, err
		}
		if _, err := f.root(id, path.Join(p, name), false); err != nil {
			continue
		}
		info, err := dir.Lstat(name)
		if err == nil && (info.IsDir() || info.Mode().IsRegular()) {
			entries = append(entries, contract.LocalEntry{Name: name, IsDir: info.IsDir(), SizeBytes: info.Size()})
		}
	}
	return entries, nil
}

func bounded(n, limit int64) int64 {
	if n <= 0 || n > limit {
		return limit
	}
	return n
}

func readBytes(file *os.File, limit int64) ([]byte, error) {
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(b)) > limit {
		return nil, ErrTooLarge
	}
	return b, err
}

func (f *FS) ReadFile(id, p string, maxBytes int64) ([]byte, string, error) {
	file, err := f.open(id, p)
	if err != nil {
		return nil, "", err
	}
	b, err := readBytes(file, bounded(maxBytes, maxDownload))
	return b, path.Base(p), err
}

// Scan the entire file for the conflict token, validating even the omitted
// suffix. Only retain the requested prefix and one fixed-size working buffer.
func (f *FS) scan(file *os.File, limit int) (contract.LocalReadResult, error) {
	defer file.Close()
	var result contract.LocalReadResult
	var prefix []byte
	hash := sha256.New()
	buf := make([]byte, 64<<10)
	carry := 0
	for {
		if err := f.ctx.Err(); err != nil {
			return result, err
		}
		n, err := file.Read(buf[carry:])
		data := buf[carry : carry+n]
		hash.Write(data)
		result.SizeBytes += int64(n)
		if limit > 0 {
			prefix = append(prefix, data[:min(n, limit-len(prefix))]...)
			chunk := buf[:carry+n]
			end := len(chunk)
			for end > 0 && !utf8.RuneStart(chunk[end-1]) && len(chunk)-end < utf8.UTFMax {
				end--
			}
			if end > 0 && !utf8.FullRune(chunk[end-1:]) {
				end--
			} else {
				end = len(chunk)
			}
			if !utf8.Valid(chunk[:end]) || bytes.IndexByte(chunk, 0) >= 0 {
				return result, errBinary
			}
			carry = copy(buf, chunk[end:])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return result, err
		}
	}
	if carry != 0 {
		return result, errBinary
	}
	for len(prefix) > 0 && !utf8.Valid(prefix) {
		prefix = prefix[:len(prefix)-1]
	}
	result.Content = string(prefix)
	result.SHA256 = hex.EncodeToString(hash.Sum(nil))
	result.Truncated = int64(len(prefix)) < result.SizeBytes
	return result, nil
}

func (f *FS) ReadText(id, p string, maxBytes int) (contract.LocalReadResult, error) {
	file, err := f.open(id, p)
	if err != nil {
		return contract.LocalReadResult{}, err
	}
	res, err := f.scan(file, int(bounded(int64(maxBytes), maxText)))
	res.Path = p
	return res, err
}

func (f *FS) lock() error {
	select {
	case <-f.ctx.Done():
		return f.ctx.Err()
	case f.mutation <- struct{}{}:
		if err := f.ctx.Err(); err != nil {
			f.unlock()
			return err
		}
		return nil
	}
}
func (f *FS) unlock() { <-f.mutation }

func (f *FS) Mkdir(id, p string) error {
	root, err := f.root(id, p, true)
	if err != nil {
		return err
	}
	if err := f.lock(); err != nil {
		return err
	}
	defer f.unlock()
	dir, err := directory(root, p, true)
	if err != nil {
		return err
	}
	return dir.Close()
}

func (f *FS) WriteFile(id, p, content, expected string, createDirs bool) (contract.LocalWriteResult, error) {
	return f.update(id, p, content, expected, createDirs, nil)
}

func (f *FS) PatchFile(id, p, oldText, newText, expected string) (contract.LocalWriteResult, error) {
	return f.update(id, p, newText, expected, false, &oldText)
}

func (f *FS) update(id, p, content, expected string, createDirs bool, old *string) (contract.LocalWriteResult, error) {
	var zero contract.LocalWriteResult
	root, err := f.root(id, p, true)
	if err != nil {
		return zero, err
	}
	if len(content) > maxWrite {
		return zero, ErrTooLarge
	}
	if err := f.lock(); err != nil {
		return zero, err
	}
	defer f.unlock()
	dir, err := directory(root, path.Dir(p), createDirs)
	if err != nil {
		return zero, err
	}
	defer dir.Close()
	base := path.Base(p)
	info, err := dir.Lstat(base)
	created := errors.Is(err, fs.ErrNotExist)
	mode := fs.FileMode(0600)
	if err != nil && (!created || old != nil) {
		return zero, err
	}
	if !created {
		if !info.Mode().IsRegular() {
			return zero, ErrInvalidPath
		}
		mode = info.Mode().Perm()
		if old != nil || expected != "" {
			content, err = f.checkedContent(dir, base, info, content, expected, old)
			if err != nil {
				return zero, err
			}
		}
	}
	if len(content) > maxWrite {
		return zero, ErrTooLarge
	}
	tmp := ".yumibot-" + uuid.NewString()
	out, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return zero, err
	}
	defer dir.Remove(tmp)
	_, err = out.WriteString(content)
	closeErr := out.Close()
	if err != nil {
		return zero, err
	}
	if closeErr != nil {
		return zero, closeErr
	}
	if err := f.ctx.Err(); err != nil {
		return zero, err
	}
	// A local editor may have replaced the target while the temporary
	// file was being written. Refuse to overwrite a changed snapshot.
	now, err := dir.Lstat(base)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return zero, err
	}
	if created {
		if now != nil {
			return zero, ErrConflict
		}
	} else if now == nil || !os.SameFile(info, now) || info.Size() != now.Size() || !info.ModTime().Equal(now.ModTime()) {
		return zero, ErrConflict
	}
	if err := dir.Rename(tmp, base); err != nil {
		return zero, err
	}
	return contract.LocalWriteResult{Path: p, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content))), SizeBytes: int64(len(content)), Created: created}, nil
}

func (f *FS) checkedContent(dir *os.Root, base string, info fs.FileInfo, content, expected string, old *string) (string, error) {
	limit := 0 // Full replacements only need the hash.
	if old != nil {
		if info.Size() > maxWrite {
			return "", ErrTooLarge
		}
		limit = maxWrite
	}
	file, err := openRegular(dir, base)
	if err != nil {
		return "", err
	}
	current, err := f.scan(file, limit)
	if err != nil {
		return "", err
	}
	if expected != "" && !strings.EqualFold(expected, current.SHA256) {
		return "", ErrConflict
	}
	if old == nil {
		return content, nil
	}
	if current.Truncated {
		return "", ErrTooLarge
	}
	i := strings.Index(current.Content, *old)
	if *old == "" || i < 0 || strings.LastIndex(current.Content, *old) != i {
		return "", errMatch
	}
	return current.Content[:i] + content + current.Content[i+len(*old):], nil
}
