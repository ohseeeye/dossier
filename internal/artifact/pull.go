package artifact

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ohseeeye/oci"
	"github.com/ohseeeye/oci/pkg/dockerhub"
	"github.com/ohseeeye/oci/pkg/ociref"
)

// PullResult summarizes a completed pull operation.
type PullResult struct {
	Digest       oci.Digest
	ArtifactType string
	MediaType    string
	OutputDir    string
	Files        []string
}

// FetchManifest fetches and parses the OCI manifest referenced by ref.
// It requires either a tag or a digest on ref.
func FetchManifest(ctx context.Context, reg oci.Registry, ref ociref.Reference) (*oci.IndexOrManifest, oci.Descriptor, error) {
	if ref.Digest == "" && ref.Tag == "" {
		return nil, oci.Descriptor{}, fmt.Errorf("reference %q must specify a :tag or @digest", ref)
	}

	var (
		br   oci.BlobReader
		err  error
		dgst oci.Digest
	)
	if ref.Digest != "" {
		dgst = ref.Digest
	} else {
		desc, err := reg.ResolveTag(ctx, ref.Repository, ref.Tag)
		if err != nil {
			return nil, oci.Descriptor{}, fmt.Errorf("resolving tag for %s: %w", ref, err)
		}
		dgst = desc.Digest
	}
	if dockerhub.IsHost(ref.Host) {
		br, err = reg.GetBlob(ctx, ref.Repository, dgst)
	} else {
		br, err = reg.GetManifest(ctx, ref.Repository, dgst)
	}
	if err != nil {
		return nil, oci.Descriptor{}, fmt.Errorf("fetch manifest for %s: %w", ref, err)
	}
	defer func() { _ = br.Close() }()

	desc := br.Descriptor()
	data, err := io.ReadAll(io.LimitReader(br, 4<<20)) // 4 MiB manifest cap
	if err != nil {
		return nil, oci.Descriptor{}, fmt.Errorf("read manifest for %s: %w", ref, err)
	}

	var m oci.IndexOrManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, oci.Descriptor{}, fmt.Errorf("decode manifest for %s: %w", ref, err)
	}
	return &m, desc, nil
}

// Pull downloads the OCI artifact referenced by ref and writes its contents to destDir.
func Pull(ctx context.Context, reg oci.Registry, ref ociref.Reference, destDir string) (*PullResult, error) {
	if destDir == "" {
		destDir = "."
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, fmt.Errorf("create output directory %q: %w", destDir, err)
	}

	manifest, desc, err := FetchManifest(ctx, reg, ref)
	if err != nil {
		return nil, err
	}
	if len(manifest.Layers) == 0 {
		return nil, fmt.Errorf("artifact %s contains no content layers", ref)
	}

	layer := manifest.Layers[0]
	br, err := reg.GetBlob(ctx, ref.Repository, layer.Digest)
	if err != nil {
		return nil, fmt.Errorf("fetch blob %s: %w", layer.Digest, err)
	}
	defer func() { _ = br.Close() }()

	var files []string
	switch {
	case IsZipMediaType(layer.MediaType):
		files, err = extractZipStream(br, destDir)
	case IsTarGzipMediaType(layer.MediaType):
		gz, gzErr := gzip.NewReader(br)
		if gzErr != nil {
			return nil, fmt.Errorf("open gzip stream: %w", gzErr)
		}
		defer func() { _ = gz.Close() }()
		files, err = extractTarStream(gz, destDir)
	case IsTarMediaType(layer.MediaType):
		files, err = extractTarStream(br, destDir)
	default:
		name := singleBlobFilename(manifest, layer)
		outPath, pathErr := safeJoin(destDir, name)
		if pathErr != nil {
			return nil, pathErr
		}
		if writeErr := writeStreamToFile(outPath, br); writeErr != nil {
			return nil, writeErr
		}
		files = []string{name}
	}
	if err != nil {
		return nil, err
	}

	return &PullResult{
		Digest:       desc.Digest,
		ArtifactType: manifest.ArtifactType,
		MediaType:    layer.MediaType,
		OutputDir:    destDir,
		Files:        files,
	}, nil
}

func singleBlobFilename(manifest *oci.IndexOrManifest, layer oci.Descriptor) string {
	if title := strings.TrimSpace(layer.Annotations[AnnotationTitle]); title != "" {
		return filepath.Base(title)
	}
	if manifest != nil {
		if title := strings.TrimSpace(manifest.Annotations[AnnotationTitle]); title != "" {
			return filepath.Base(title)
		}
	}
	return "artifact" + defaultExtension(layer.MediaType)
}

func defaultExtension(mt string) string {
	switch baseMediaType(mt) {
	case "text/markdown":
		return ".md"
	case MediaTypeMermaid:
		return ".mmd"
	case "text/html":
		return ".html"
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/svg+xml":
		return ".svg"
	case "application/json":
		return ".json"
	case "text/plain":
		return ".txt"
	default:
		return ".bin"
	}
}

func extractZipStream(r io.Reader, destDir string) ([]string, error) {
	tmp, err := os.CreateTemp("", "dossier-pull-*.zip")
	if err != nil {
		return nil, fmt.Errorf("create temp file for zip: %w", err)
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()

	size, err := io.Copy(tmp, r)
	if err != nil {
		return nil, fmt.Errorf("download zip blob: %w", err)
	}

	zr, err := zip.NewReader(tmp, size)
	if err != nil {
		return nil, fmt.Errorf("open zip archive: %w", err)
	}

	var files []string
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		outPath, err := safeJoin(destDir, f.Name)
		if err != nil {
			return nil, err
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %q: %w", f.Name, err)
		}
		err = writeStreamToFile(outPath, rc)
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		files = append(files, cleanRelPath(f.Name))
	}
	return files, nil
}

func extractTarStream(r io.Reader, destDir string) ([]string, error) {
	tr := tar.NewReader(r)
	var files []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar header: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		outPath, err := safeJoin(destDir, hdr.Name)
		if err != nil {
			return nil, err
		}
		if err := writeStreamToFile(outPath, tr); err != nil {
			return nil, err
		}
		files = append(files, cleanRelPath(hdr.Name))
	}
	return files, nil
}

func safeJoin(baseDir, relPath string) (string, error) {
	cleaned := cleanRelPath(relPath)
	if cleaned == "" || cleaned == "." {
		return "", fmt.Errorf("invalid archive entry path %q", relPath)
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absBase, filepath.FromSlash(cleaned))
	if target != absBase && !strings.HasPrefix(target, absBase+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry %q escapes destination directory", relPath)
	}
	return target, nil
}

func writeStreamToFile(outPath string, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("create parent dir for %q: %w", outPath, err)
	}
	f, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("create %q: %w", outPath, err)
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %q: %w", outPath, err)
	}
	return f.Close()
}
