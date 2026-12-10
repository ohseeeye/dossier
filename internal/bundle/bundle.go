package bundle

import (
	"context"
	"errors"
	"io"
	"path"
	"strings"
)

// ErrNotFound is returned when a requested file path does not exist in a bundle.
var ErrNotFound = errors.New("file not found in artifact")

// Metadata describes the artifact or local source being viewed.
type Metadata struct {
	Title        string
	Ref          string
	Digest       string
	DigestRef    string
	ArtifactType string
	MediaType    string
	Entrypoint   string
	IsLocal      bool
}

// FileEntry describes a single file inside a bundle.
type FileEntry struct {
	Path      string
	Size      int64
	MediaType string
}

// Bundle is a read-only view of files from either a local path or an OCI artifact.
type Bundle interface {
	Meta() Metadata
	Files() []FileEntry
	Open(ctx context.Context, relPath string) (io.ReadCloser, FileEntry, error)
	Entrypoint() string
}

// NormalizePath cleans a bundle-relative path to forward-slash form without a leading slash.
func NormalizePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean("/" + p)
	return strings.TrimPrefix(p, "/")
}

// ResolveEntrypoint determines the best default file to render for a bundle.
// Returns "" if no clear entrypoint exists (so callers can render a directory listing).
func ResolveEntrypoint(explicit string, files []FileEntry) string {
	if len(files) == 0 {
		return ""
	}
	if explicit != "" {
		clean := NormalizePath(explicit)
		for _, f := range files {
			if f.Path == clean {
				return f.Path
			}
		}
	}
	if len(files) == 1 {
		return files[0].Path
	}

	// Prefer standard root-level entrypoints in order.
	priorities := []string{
		"index.html",
		"index.htm",
		"index.md",
		"readme.md",
	}
	for _, want := range priorities {
		for _, f := range files {
			if !strings.Contains(f.Path, "/") && strings.EqualFold(f.Path, want) {
				return f.Path
			}
		}
	}

	// Next, check for any single root-level markdown, html, or mermaid file.
	var rootMD, rootHTML, rootMMD []string
	for _, f := range files {
		if strings.Contains(f.Path, "/") {
			continue
		}
		ext := strings.ToLower(path.Ext(f.Path))
		switch ext {
		case ".md", ".markdown":
			rootMD = append(rootMD, f.Path)
		case ".html", ".htm":
			rootHTML = append(rootHTML, f.Path)
		case ".mmd", ".mermaid":
			rootMMD = append(rootMMD, f.Path)
		}
	}
	if len(rootHTML) > 0 {
		return rootHTML[0]
	}
	if len(rootMD) > 0 {
		return rootMD[0]
	}
	if len(rootMMD) > 0 {
		return rootMMD[0]
	}

	return ""
}
