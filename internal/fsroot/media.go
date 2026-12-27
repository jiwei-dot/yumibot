package fsroot

import (
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
)

const maxMediaBytes = 128 << 20

func mediaContentType(relPath, head string) (string, bool) {
	switch strings.ToLower(path.Ext(relPath)) {
	case ".mp4":
		return "video/mp4", len(head) >= 8 && head[4:8] == "ftyp"
	case ".webm":
		return "video/webm", strings.HasPrefix(head, "\x1a\x45\xdf\xa3")
	case ".mp3":
		return "audio/mpeg", strings.HasPrefix(head, "ID3") ||
			(len(head) >= 2 && head[0] == 0xff && head[1]&0xe0 == 0xe0)
	case ".wav":
		return "audio/wav", len(head) >= 12 && head[:4] == "RIFF" && head[8:12] == "WAVE"
	case ".ogg":
		return "audio/ogg", strings.HasPrefix(head, "OggS")
	case ".m4a":
		return "audio/mp4", len(head) >= 8 && head[4:8] == "ftyp"
	default:
		return "", false
	}
}

// ServeContent clears Cache-Control on errors, including 416 responses.
type mediaResponse struct{ http.ResponseWriter }

func (w mediaResponse) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.ResponseWriter.WriteHeader(status)
}

// SafeMedia streams validated audio and video, including HTTP byte ranges.
func SafeMedia(w http.ResponseWriter, r *http.Request, root *Root, relPath string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, no-store")
	f, info, err := root.openRegular(relPath)
	if err != nil {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	if info.Size() > maxMediaBytes {
		http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
		return
	}
	var head [12]byte
	n, err := f.ReadAt(head[:], 0)
	if err != nil && err != io.EOF {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	ct, ok := mediaContentType(relPath, string(head[:n]))
	if !ok {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": info.Name()}))
	// Keep the range bounds fixed even if the workspace appends to the file.
	http.ServeContent(mediaResponse{w}, r, info.Name(), info.ModTime(), io.NewSectionReader(f, 0, info.Size()))
}
