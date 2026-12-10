package artifact

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ohseeeye/oci"
	"github.com/ohseeeye/oci/pkg/ocidigest"
	"github.com/ohseeeye/oci/pkg/ociref"
)

// PushOptions customizes artifact packaging and manifest metadata.
type PushOptions struct {
	// Entrypoint overrides the default entrypoint path inside a directory bundle.
	Entrypoint string
	// Title sets org.opencontainers.image.title on the manifest.
	Title string
	// Annotations adds custom annotations to the manifest.
	Annotations map[string]string
}

// PushResult summarizes a completed push operation.
type PushResult struct {
	Reference ociref.Reference
	Digest    oci.Digest
	DigestRef string
	BlobSize  int64
	MediaType string
	Kind      string
	FileCount int
}

// Push packs srcPath (a single file or directory) into an OCI 1.1 artifact
// with an empty config and a single content blob, then pushes it to reg.
// When ref.Tag is empty, the manifest is pushed tagless by digest.
func Push(ctx context.Context, reg oci.Registry, srcPath string, ref ociref.Reference, opts PushOptions) (*PushResult, error) {
	info, err := os.Stat(srcPath)
	if err != nil {
		return nil, fmt.Errorf("stat %q: %w", srcPath, err)
	}

	var (
		blobFile   *os.File
		cleanup    func()
		blobDesc   oci.Descriptor
		kind       string
		fileCount  int
		layerTitle string
	)

	if info.IsDir() {
		kind = KindBundle
		tmp, desc, count, err := packDirectoryTarGz(srcPath, opts.Entrypoint)
		if err != nil {
			return nil, err
		}
		blobFile = tmp
		cleanup = func() {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
		blobDesc = desc
		fileCount = count
		base := filepath.Base(filepath.Clean(srcPath))
		if base == "." || base == string(filepath.Separator) {
			base = "bundle"
		}
		layerTitle = base + ".tar.gz"
	} else {
		kind = KindFile
		f, desc, err := openSingleFileBlob(srcPath)
		if err != nil {
			return nil, err
		}
		blobFile = f
		cleanup = func() { _ = f.Close() }
		blobDesc = desc
		fileCount = 1
		layerTitle = filepath.Base(srcPath)
	}
	defer cleanup()

	blobDesc.Annotations = map[string]string{
		AnnotationTitle: layerTitle,
	}

	// Push the OCI 1.1 empty config blob first for compatibility with registries
	// that validate config blob existence even when embedded in descriptor.Data.
	emptyDesc := EmptyConfigDescriptor()
	if _, err := reg.PushBlob(ctx, ref.Repository, emptyDesc, bytes.NewReader(EmptyConfigBytes)); err != nil {
		return nil, fmt.Errorf("push empty config blob: %w", err)
	}

	if _, err := blobFile.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind content blob: %w", err)
	}
	if _, err := reg.PushBlob(ctx, ref.Repository, blobDesc, blobFile); err != nil {
		return nil, fmt.Errorf("push content blob: %w", err)
	}

	annotations := map[string]string{
		AnnotationCreated: time.Now().UTC().Format(time.RFC3339),
		AnnotationKind:    kind,
	}
	if opts.Title != "" {
		annotations[AnnotationTitle] = opts.Title
	} else {
		annotations[AnnotationTitle] = filepath.Base(filepath.Clean(srcPath))
	}
	if opts.Entrypoint != "" {
		annotations[AnnotationEntrypoint] = cleanRelPath(opts.Entrypoint)
	}
	maps.Copy(annotations, opts.Annotations)

	manifest := oci.IndexOrManifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeImageManifest,
		ArtifactType:  ArtifactType,
		Config:        &emptyDesc,
		Layers:        []oci.Descriptor{blobDesc},
		Annotations:   annotations,
	}

	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("marshal manifest: %w", err)
	}

	manifestDigest := ocidigest.FromBytes(manifestBytes)
	params := &oci.PushManifestParameters{
		Digest: manifestDigest,
	}
	if ref.Tag != "" {
		params.Tags = []string{ref.Tag}
	}

	pushed, err := reg.PushManifest(ctx, ref.Repository, manifestBytes, oci.MediaTypeImageManifest, params)
	if err != nil {
		return nil, fmt.Errorf("push manifest: %w", err)
	}

	outRef := ref
	outRef.Digest = pushed.Digest

	return &PushResult{
		Reference: outRef,
		Digest:    pushed.Digest,
		DigestRef: FormatDigestRef(ref, pushed.Digest),
		BlobSize:  blobDesc.Size,
		MediaType: blobDesc.MediaType,
		Kind:      kind,
		FileCount: fileCount,
	}, nil
}

func openSingleFileBlob(filePath string) (*os.File, oci.Descriptor, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, oci.Descriptor{}, fmt.Errorf("open %q: %w", filePath, err)
	}
	d, err := ocidigest.SHA256.New()
	if err != nil {
		_ = f.Close()
		return nil, oci.Descriptor{}, err
	}
	n, err := io.Copy(d, f)
	if err != nil {
		_ = f.Close()
		return nil, oci.Descriptor{}, fmt.Errorf("hash %q: %w", filePath, err)
	}
	dig, err := d.Digest()
	if err != nil {
		_ = f.Close()
		return nil, oci.Descriptor{}, err
	}
	desc := oci.Descriptor{
		MediaType: MediaTypeForFilename(filepath.Base(filePath)),
		Digest:    dig,
		Size:      n,
	}
	return f, desc, nil
}

func packDirectoryTarGz(rootDir, entrypoint string) (*os.File, oci.Descriptor, int, error) {
	type fileEntry struct {
		absPath string
		relPath string
		info    fs.FileInfo
	}

	var entries []fileEntry
	err := filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == rootDir {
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
		// Skip symlinks that escape or aren't regular files.
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(rootDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		entries = append(entries, fileEntry{
			absPath: p,
			relPath: rel,
			info:    info,
		})
		return nil
	})
	if err != nil {
		return nil, oci.Descriptor{}, 0, fmt.Errorf("walk directory %q: %w", rootDir, err)
	}
	if len(entries) == 0 {
		return nil, oci.Descriptor{}, 0, fmt.Errorf("directory %q contains no files to push", rootDir)
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].relPath < entries[j].relPath
	})

	if entrypoint != "" {
		cleanEP := cleanRelPath(entrypoint)
		found := false
		for _, e := range entries {
			if e.relPath == cleanEP {
				found = true
				break
			}
		}
		if !found {
			return nil, oci.Descriptor{}, 0, fmt.Errorf("entrypoint %q not found in %q", cleanEP, rootDir)
		}
	}

	tmp, err := os.CreateTemp("", "dossier-bundle-*.tar.gz")
	if err != nil {
		return nil, oci.Descriptor{}, 0, fmt.Errorf("create temp tar.gz: %w", err)
	}

	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}

	d, err := ocidigest.SHA256.New()
	if err != nil {
		cleanupTmp()
		return nil, oci.Descriptor{}, 0, err
	}

	fixedTime := time.Unix(0, 0).UTC()
	cw := &countingWriter{w: io.MultiWriter(tmp, d)}
	gzw := gzip.NewWriter(cw)
	gzw.ModTime = fixedTime
	tw := tar.NewWriter(gzw)

	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.relPath,
			Mode:     0o644,
			Size:     e.info.Size(),
			ModTime:  fixedTime,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			_ = gzw.Close()
			cleanupTmp()
			return nil, oci.Descriptor{}, 0, fmt.Errorf("write tar header %q: %w", e.relPath, err)
		}
		f, err := os.Open(e.absPath)
		if err != nil {
			_ = tw.Close()
			_ = gzw.Close()
			cleanupTmp()
			return nil, oci.Descriptor{}, 0, fmt.Errorf("open %q: %w", e.absPath, err)
		}
		_, copyErr := io.Copy(tw, f)
		closeErr := f.Close()
		if copyErr != nil {
			_ = tw.Close()
			_ = gzw.Close()
			cleanupTmp()
			return nil, oci.Descriptor{}, 0, fmt.Errorf("write tar entry %q: %w", e.relPath, copyErr)
		}
		if closeErr != nil {
			_ = tw.Close()
			_ = gzw.Close()
			cleanupTmp()
			return nil, oci.Descriptor{}, 0, closeErr
		}
	}

	if err := tw.Close(); err != nil {
		_ = gzw.Close()
		cleanupTmp()
		return nil, oci.Descriptor{}, 0, fmt.Errorf("finalize tar: %w", err)
	}
	if err := gzw.Close(); err != nil {
		cleanupTmp()
		return nil, oci.Descriptor{}, 0, fmt.Errorf("finalize gzip: %w", err)
	}

	dig, err := d.Digest()
	if err != nil {
		cleanupTmp()
		return nil, oci.Descriptor{}, 0, err
	}

	desc := oci.Descriptor{
		MediaType: oci.MediaTypeImageLayerGzip,
		Digest:    dig,
		Size:      cw.n,
	}
	return tmp, desc, len(entries), nil
}

func cleanRelPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean("/" + p)
	return strings.TrimPrefix(p, "/")
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
