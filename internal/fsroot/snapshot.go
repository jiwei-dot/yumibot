package fsroot

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"golang.org/x/sys/unix"
)

type FileStamp struct {
	Size, MtimeNS int64
	Inode         uint64
}

type Snapshot map[string]FileStamp

// Snapshot walks pinned directories without following links or reading files.
// Discard incomplete walks: a partial baseline would misattribute old files.
func (r *Root) Snapshot(ctx context.Context) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	dir, err := r.directory(".", false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries := 10000
	files := Snapshot{}
	if err := files.walk(ctx, dir, "", 12, &entries); err != nil {
		return nil, err
	}
	return files, nil
}

func (files Snapshot) walk(ctx context.Context, dir *os.File, prefix string, depth int, remaining *int) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := dir.Readdirnames(min(128, *remaining+1))
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		*remaining -= len(names)
		if *remaining < 0 {
			return errors.New("workspace snapshot entry limit exceeded")
		}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !valid(name) || strings.HasPrefix(name, ".") || name == "node_modules" || name == "__pycache__" {
				continue
			}
			info, err := statAt(dir, name)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			rel := path.Join(prefix, name)
			switch {
			case info.Mode().IsRegular():
				files[rel] = FileStamp{Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), Inode: info.Sys().(*syscall.Stat_t).Ino}
			case info.IsDir() && depth > 1:
				child, err := openAt(dir, name, unix.O_DIRECTORY|unix.O_RDONLY, 0)
				if err != nil {
					return err
				}
				err = files.walk(ctx, child, rel, depth-1, remaining)
				child.Close()
				if err != nil {
					return err
				}
			}
		}
	}
}

func (before Snapshot) Deliverables(after Snapshot) []contract.DeliverableFile {
	if before == nil || after == nil {
		return nil
	}
	var paths []string
	for name, stamp := range after {
		if old, ok := before[name]; !ok || old != stamp {
			paths = append(paths, name)
		}
	}
	slices.Sort(paths)
	var out []contract.DeliverableFile
	for _, name := range paths[:min(len(paths), 24)] {
		out = append(out, contract.DeliverableFile{Path: name, Name: path.Base(name), SizeBytes: after[name].Size, Kind: fileKind(name)})
	}
	return out
}

func fileKind(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".svg", ".bmp", ".tiff":
		return "image"
	case ".mp4", ".webm", ".mov", ".mkv", ".avi", ".m4v":
		return "video"
	case ".mp3", ".wav", ".ogg", ".m4a", ".flac", ".aac", ".opus":
		return "audio"
	case ".pdf":
		return "pdf"
	case ".html", ".htm":
		return "html"
	case ".md", ".markdown", ".mdx":
		return "markdown"
	case ".go", ".py", ".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs", ".css", ".scss", ".java", ".rs", ".rb", ".php", ".sh", ".bash", ".c", ".h", ".cpp", ".hpp", ".cs", ".swift", ".kt", ".sql", ".json", ".yaml", ".yml", ".toml", ".xml", ".vue", ".svelte", ".lua", ".r", ".ipynb":
		return "code"
	default:
		return "file"
	}
}
