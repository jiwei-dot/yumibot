package fsroot

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

const maxSourceBytes = 2 << 20

// SafeSource returns UTF-8 source as inert text, including for HTML and SVG.
func SafeSource(w http.ResponseWriter, root contract.WorkspaceRoot, relPath string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	info, err := root.StatRegular(relPath)
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	switch strings.ToLower(path.Ext(relPath)) {
	case ".svg", ".html", ".htm", ".md", ".markdown", ".json", ".csv", ".txt":
	default:
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	if info.Size() > maxSourceBytes {
		http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
		return
	}
	f, err := root.OpenRead(relPath)
	if err != nil {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	// The file can grow or be replaced between the stat and the read.
	data, err := io.ReadAll(io.LimitReader(f, maxSourceBytes+1))
	if err != nil {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	if len(data) > maxSourceBytes {
		http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
		return
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(relPath)}))
	_, _ = w.Write(data)
}
