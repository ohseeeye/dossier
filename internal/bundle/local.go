package bundle

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ohseeeye/dossier/internal/artifact"
	"github.com/ohseeeye/oci"
)

// LocalBundle serves a local file or directory as a Bundle.
type LocalBundle struct {
	root       string
	isDir      bool
	meta       Metadata
	files      []FileEntry
	fileByPath map[string]FileEntry
}

// OpenLocal inspects a local file or directory and returns a Bundle.
func OpenLocal(targetPath string) (*LocalBundle, error) {
	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		return nil, fmt.Errorf("resolve path %q: %w", targetPath, err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, fmt.Errorf("stat %q: %w", targetPath, err)
	}

	lb := &LocalBundle{
		root:       absPath,
		isDir:      info.IsDir(),
		fileByPath: make(map[string]FileEntry),
	}

	if !info.IsDir() {
		name := filepath.Base(absPath)
		mt := artifact.MediaTypeForFilename(name)
		entry := FileEntry{
			Path:      name,
			Size:      info.Size(),
			MediaType: mt,
		}
		lb.files = []FileEntry{entry}
		lb.fileByPath[name] = entry
		lb.meta = Metadata{
			Title:     name,
			Ref:       targetPath,
			MediaType: mt,
			IsLocal:   true,
		}
		return lb, nil
	}

	err = filepath.WalkDir(absPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == absPath {
			return nil
		}
		name := d.Name()
		if name == ".git" || name == ".DS_Store" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(absPath, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		entry := FileEntry{
			Path:      rel,
			Size:      fi.Size(),
			MediaType: artifact.MediaTypeForFilename(rel),
		}
		lb.files = append(lb.files, entry)
		lb.fileByPath[rel] = entry
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %q: %w", targetPath, err)
	}

	sort.Slice(lb.files, func(i, j int) bool {
		return lb.files[i].Path < lb.files[j].Path
	})

	lb.meta = Metadata{
		Title:     filepath.Base(absPath),
		Ref:       targetPath,
		MediaType: oci.MediaTypeImageLayerGzip,
		IsLocal:   true,
	}
	return lb, nil
}

func (l *LocalBundle) Meta() Metadata     { return l.meta }
func (l *LocalBundle) Files() []FileEntry { return l.files }
func (l *LocalBundle) Entrypoint() string { return ResolveEntrypoint(l.meta.Entrypoint, l.files) }

func (l *LocalBundle) Open(_ context.Context, relPath string) (io.ReadCloser, FileEntry, error) {
	clean := NormalizePath(relPath)
	entry, ok := l.fileByPath[clean]
	if !ok {
		return nil, FileEntry{}, ErrNotFound
	}

	var diskPath string
	if !l.isDir {
		diskPath = l.root
	} else {
		diskPath = filepath.Join(l.root, filepath.FromSlash(clean))
		if !strings.HasPrefix(diskPath, l.root+string(filepath.Separator)) && diskPath != l.root {
			return nil, FileEntry{}, ErrNotFound
		}
	}

	f, err := os.Open(diskPath)
	if err != nil {
		return nil, FileEntry{}, err
	}
	return f, entry, nil
}
