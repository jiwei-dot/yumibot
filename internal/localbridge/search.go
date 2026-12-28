package localbridge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func (f *FS) Search(id, query, p string, maxResults int) ([]contract.LocalSearchMatch, error) {
	if query == "" {
		return nil, errors.New("empty search query")
	}
	if p == "" {
		p = "."
	}
	root, err := f.root(id, p, false)
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == ".git" || part == "node_modules" {
			return nil, nil
		}
	}
	dir, err := directory(root, p, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	limit := int(bounded(int64(maxResults), maxMatches))
	var matches []contract.LocalSearchMatch
	remaining := 2000
	var walk func(*os.Root, string, int) error
	walk = func(d *os.Root, rel string, depth int) error {
		file, err := d.Open(".")
		if err != nil {
			return err
		}
		defer file.Close()
		for remaining > 0 && len(matches) < limit {
			names, err := file.Readdirnames(min(remaining, 128))
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			for _, name := range names {
				if err := ctx.Err(); err != nil {
					return err
				}
				if remaining == 0 || len(matches) >= limit {
					break
				}
				remaining-- // Bound directory work too, including ignored entries.
				child := path.Join(rel, name)
				if name == ".git" || name == "node_modules" {
					continue
				}
				if _, err := f.root(id, child, false); err != nil {
					continue
				}
				info, err := d.Lstat(name)
				if err != nil {
					continue
				}
				if info.IsDir() && depth < 10 {
					sub, err := directory(d, name, false)
					if err != nil {
						continue
					}
					err = walk(sub, child, depth+1)
					sub.Close()
					if err != nil && ctx.Err() != nil {
						return ctx.Err()
					}
					continue
				}
				if !info.Mode().IsRegular() || info.Size() > maxText {
					continue
				}
				src, err := openRegular(d, name)
				if err != nil {
					continue
				}
				b, err := readBytes(src, maxText)
				if err != nil || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
					continue
				}
				line := 0
				for text := range strings.SplitSeq(string(b), "\n") {
					line++
					if !strings.Contains(text, query) {
						continue
					}
					if len(text) > 4096 {
						text = text[:4096]
						for !utf8.ValidString(text) {
							text = text[:len(text)-1]
						}
					}
					matches = append(matches, contract.LocalSearchMatch{Path: child, Line: line, Text: text})
					if len(matches) >= limit {
						break
					}
				}
			}
		}
		return ctx.Err()
	}
	err = walk(dir, p, 0)
	return matches, err
}
