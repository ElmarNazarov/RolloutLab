// Package modarchive packs example projects that contain nested Go modules. go:embed cannot embed a
// directory that holds its own go.mod, so those projects are embedded as one deterministic
// tar.gz built from the source tree (go generate ./examples) and unpacked by `rolloutlab init`.
package modarchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// MaxFileBytes caps one archived file; MaxTotalBytes caps an unpacked archive.
const (
	MaxFileBytes  = 4 << 20
	MaxTotalBytes = 64 << 20
)

// skipDir are build outputs and dependency caches that never belong in an example.
var skipDir = map[string]bool{"node_modules": true, "dist": true, "bin": true, ".git": true}

// Collect reads the regular files below root/dir for every dir, keyed by slash path relative to
// root ("warehouse-go/app/v1/main.go").
func Collect(root string, dirs []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, d := range dirs {
		base := filepath.Join(root, filepath.FromSlash(d))
		err := filepath.WalkDir(base, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() {
				if skipDir[e.Name()] && p != base {
					return filepath.SkipDir
				}
				return nil
			}
			if !e.Type().IsRegular() {
				return fmt.Errorf("%s: not a regular file", p)
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if len(b) > MaxFileBytes {
				return fmt.Errorf("%s: larger than %d bytes", p, MaxFileBytes)
			}
			out[filepath.ToSlash(rel)] = b
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Build returns the tar.gz of files: sorted names, fixed modes and no timestamps, so the same tree
// always gives the same archive.
func Build(files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	for _, n := range names {
		b := files[n]
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(b); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Read unpacks an archive made by Build. Only regular files with clean relative paths are
// accepted, within the size caps.
func Read(data []byte) (map[string][]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	out := map[string][]byte{}
	total := int64(0)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("archive entry %s: not a regular file", h.Name)
		}
		if h.Name == "" || path.IsAbs(h.Name) || path.Clean(h.Name) != h.Name || h.Name == ".." || strings.HasPrefix(h.Name, "../") || strings.Contains(h.Name, "\\") {
			return nil, fmt.Errorf("archive entry %q: not a clean relative path", h.Name)
		}
		if h.Size > MaxFileBytes || total+h.Size > MaxTotalBytes {
			return nil, fmt.Errorf("archive entry %s: size limit", h.Name)
		}
		b, err := io.ReadAll(io.LimitReader(tr, h.Size))
		if err != nil {
			return nil, err
		}
		total += int64(len(b))
		out[h.Name] = b
	}
}
