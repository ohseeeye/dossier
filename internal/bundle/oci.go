package bundle

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ohseeeye/dossier/internal/artifact"
	"github.com/ohseeeye/oci"
	"github.com/ohseeeye/oci/pkg/ociref"
)

const maxTarArchiveSize = 64 << 20 // 64 MiB safety cap for in-memory tar inspection

// UnsupportedArtifactError is returned when an OCI manifest does not have the
// expected dossier artifactType.
type UnsupportedArtifactError struct {
	Ref                  string
	ExpectedArtifactType string
	GotArtifactType      string
	GotMediaType         string
}

func (e *UnsupportedArtifactError) Error() string {
	got := e.GotArtifactType
	if got == "" {
		got = "(none)"
	}
	return fmt.Sprintf("unsupported artifactType %q for %s (expected %q)", got, e.Ref, e.ExpectedArtifactType)
}

// OpenOCI loads an OCI artifact reference as a Bundle.
// Only manifests with artifactType == artifact.ArtifactType are accepted.
//   - Single-file blobs stream directly via GetBlob.
//   - Zip blobs use GetBlobRange (via blobRangeReaderAt) for selective file reads.
//   - Tar and tar+gzip blobs are supported for compatibility with standard OCI layers.
func OpenOCI(ctx context.Context, reg oci.Registry, ref ociref.Reference) (Bundle, error) {
	manifest, desc, err := artifact.FetchManifest(ctx, reg, ref)
	if err != nil {
		return nil, err
	}
	if manifest.ArtifactType != artifact.ArtifactType {
		return nil, &UnsupportedArtifactError{
			Ref:                  ref.String(),
			ExpectedArtifactType: artifact.ArtifactType,
			GotArtifactType:      manifest.ArtifactType,
			GotMediaType:         manifest.MediaType,
		}
	}
	if len(manifest.Layers) == 0 {
		return nil, fmt.Errorf("artifact %s has no content layers", ref)
	}

	layer := manifest.Layers[0]
	meta := Metadata{
		Title:        manifest.Annotations[artifact.AnnotationTitle],
		Ref:          ref.String(),
		Digest:       desc.Digest.String(),
		DigestRef:    artifact.FormatDigestRef(ref, desc.Digest),
		ArtifactType: manifest.ArtifactType,
		MediaType:    layer.MediaType,
		Entrypoint:   manifest.Annotations[artifact.AnnotationEntrypoint],
	}
	if meta.Title == "" {
		meta.Title = layer.Annotations[artifact.AnnotationTitle]
	}
	if meta.Title == "" {
		meta.Title = ref.Repository
	}

	switch {
	case artifact.IsZipMediaType(layer.MediaType):
		return openOCIZipBundle(ctx, reg, ref.Repository, layer, meta)
	case artifact.IsTarGzipMediaType(layer.MediaType):
		return openOCITarBundle(ctx, reg, ref.Repository, layer, meta, true)
	case artifact.IsTarMediaType(layer.MediaType):
		return openOCITarBundle(ctx, reg, ref.Repository, layer, meta, false)
	default:
		return openOCISingleBlobBundle(reg, ref.Repository, manifest, layer, meta), nil
	}
}

// singleBlobBundle serves a single raw file blob from an OCI registry.
type singleBlobBundle struct {
	reg   oci.Reader
	repo  string
	layer oci.Descriptor
	meta  Metadata
	entry FileEntry
}

func openOCISingleBlobBundle(reg oci.Reader, repo string, manifest *oci.IndexOrManifest, layer oci.Descriptor, meta Metadata) *singleBlobBundle {
	name := strings.TrimSpace(layer.Annotations[artifact.AnnotationTitle])
	if name == "" && manifest != nil {
		name = strings.TrimSpace(manifest.Annotations[artifact.AnnotationTitle])
	}
	if name == "" {
		name = "artifact"
	}
	name = filepath.Base(name)

	entry := FileEntry{
		Path:      name,
		Size:      layer.Size,
		MediaType: layer.MediaType,
	}
	return &singleBlobBundle{
		reg:   reg,
		repo:  repo,
		layer: layer,
		meta:  meta,
		entry: entry,
	}
}

func (b *singleBlobBundle) Meta() Metadata     { return b.meta }
func (b *singleBlobBundle) Files() []FileEntry { return []FileEntry{b.entry} }
func (b *singleBlobBundle) Entrypoint() string { return b.entry.Path }

func (b *singleBlobBundle) Open(ctx context.Context, relPath string) (io.ReadCloser, FileEntry, error) {
	clean := NormalizePath(relPath)
	if clean != "" && clean != b.entry.Path {
		return nil, FileEntry{}, ErrNotFound
	}
	br, err := b.reg.GetBlob(ctx, b.repo, b.layer.Digest)
	if err != nil {
		return nil, FileEntry{}, err
	}
	return br, b.entry, nil
}

// zipBundle serves files selectively from a remote zip blob using HTTP Range requests.
type zipBundle struct {
	meta       Metadata
	files      []FileEntry
	zipFiles   map[string]*zip.File
	entries    map[string]FileEntry
	rangeState *blobRangeReaderAt
}

func openOCIZipBundle(ctx context.Context, reg oci.Reader, repo string, layer oci.Descriptor, meta Metadata) (*zipBundle, error) {
	size := layer.Size
	if size <= 0 {
		resolved, err := reg.ResolveBlob(ctx, repo, layer.Digest)
		if err != nil {
			return nil, fmt.Errorf("resolve zip blob size: %w", err)
		}
		size = resolved.Size
	}

	ra := newBlobRangeReaderAt(ctx, reg, repo, layer.Digest, size)
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return nil, fmt.Errorf("read zip central directory: %w", err)
	}

	zb := &zipBundle{
		meta:       meta,
		zipFiles:   make(map[string]*zip.File, len(zr.File)),
		entries:    make(map[string]FileEntry, len(zr.File)),
		rangeState: ra,
	}

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := NormalizePath(f.Name)
		if clean == "" || clean == "." {
			continue
		}
		entry := FileEntry{
			Path:      clean,
			Size:      int64(f.UncompressedSize64),
			MediaType: artifact.MediaTypeForFilename(clean),
		}
		zb.files = append(zb.files, entry)
		zb.zipFiles[clean] = f
		zb.entries[clean] = entry
	}

	sort.Slice(zb.files, func(i, j int) bool {
		return zb.files[i].Path < zb.files[j].Path
	})
	return zb, nil
}

func (b *zipBundle) Meta() Metadata     { return b.meta }
func (b *zipBundle) Files() []FileEntry { return b.files }
func (b *zipBundle) Entrypoint() string { return ResolveEntrypoint(b.meta.Entrypoint, b.files) }

// RangeCalls returns how many range requests were performed against the registry.
func (b *zipBundle) RangeCalls() int {
	if b.rangeState == nil {
		return 0
	}
	return b.rangeState.RangeCalls()
}

func (b *zipBundle) Open(_ context.Context, relPath string) (io.ReadCloser, FileEntry, error) {
	clean := NormalizePath(relPath)
	zf, ok := b.zipFiles[clean]
	if !ok {
		return nil, FileEntry{}, ErrNotFound
	}
	rc, err := zf.Open()
	if err != nil {
		return nil, FileEntry{}, fmt.Errorf("open zip entry %q: %w", clean, err)
	}
	return rc, b.entries[clean], nil
}

// tarBundle provides read compatibility for single-blob tar and tar+gzip OCI artifacts.
type tarBundle struct {
	meta    Metadata
	files   []FileEntry
	content map[string][]byte
	entries map[string]FileEntry
}

func openOCITarBundle(ctx context.Context, reg oci.Reader, repo string, layer oci.Descriptor, meta Metadata, gzipped bool) (*tarBundle, error) {
	br, err := reg.GetBlob(ctx, repo, layer.Digest)
	if err != nil {
		return nil, fmt.Errorf("fetch tar blob: %w", err)
	}
	defer func() { _ = br.Close() }()

	var r io.Reader = io.LimitReader(br, maxTarArchiveSize)
	if gzipped {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("open gzip stream: %w", err)
		}
		defer func() { _ = gz.Close() }()
		r = io.LimitReader(gz, maxTarArchiveSize)
	}

	tr := tar.NewReader(r)
	tb := &tarBundle{
		meta:    meta,
		content: make(map[string][]byte),
		entries: make(map[string]FileEntry),
	}

	var total int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		clean := NormalizePath(hdr.Name)
		if clean == "" || clean == "." {
			continue
		}
		if total+hdr.Size > maxTarArchiveSize {
			return nil, fmt.Errorf("tar archive uncompressed size exceeds limit")
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxTarArchiveSize-total+1))
		if err != nil {
			return nil, fmt.Errorf("read tar entry %q: %w", clean, err)
		}
		total += int64(len(data))
		entry := FileEntry{
			Path:      clean,
			Size:      int64(len(data)),
			MediaType: artifact.MediaTypeForFilename(clean),
		}
		tb.files = append(tb.files, entry)
		tb.content[clean] = data
		tb.entries[clean] = entry
	}

	sort.Slice(tb.files, func(i, j int) bool {
		return tb.files[i].Path < tb.files[j].Path
	})
	return tb, nil
}

func (b *tarBundle) Meta() Metadata     { return b.meta }
func (b *tarBundle) Files() []FileEntry { return b.files }
func (b *tarBundle) Entrypoint() string { return ResolveEntrypoint(b.meta.Entrypoint, b.files) }

func (b *tarBundle) Open(_ context.Context, relPath string) (io.ReadCloser, FileEntry, error) {
	clean := NormalizePath(relPath)
	data, ok := b.content[clean]
	if !ok {
		return nil, FileEntry{}, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), b.entries[clean], nil
}
