package bundle_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ohseeeye/dossier/internal/artifact"
	"github.com/ohseeeye/dossier/internal/bundle"
	"github.com/ohseeeye/oci"
	"github.com/ohseeeye/oci/ocimem"
	"github.com/ohseeeye/oci/pkg/ocidigest"
)

func TestOpenOCIPushedTarGzipBundle(t *testing.T) {
	ctx := context.Background()
	reg := ocimem.New()

	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "index.md"), []byte("# Welcome\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "note.txt"), []byte("hello tar.gz"), 0o644); err != nil {
		t.Fatal(err)
	}

	ref, err := artifact.ParseRef("example.com/demo/docs:v1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := artifact.Push(ctx, reg, srcDir, ref, artifact.PushOptions{}); err != nil {
		t.Fatalf("Push: %v", err)
	}

	b, err := bundle.OpenOCI(ctx, reg, ref)
	if err != nil {
		t.Fatalf("OpenOCI: %v", err)
	}
	if b.Entrypoint() != "index.md" {
		t.Fatalf("got entrypoint %q, want index.md", b.Entrypoint())
	}
	if len(b.Files()) != 2 {
		t.Fatalf("got %d files, want 2", len(b.Files()))
	}

	rc, entry, err := b.Open(ctx, "note.txt")
	if err != nil {
		t.Fatalf("Open note.txt: %v", err)
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello tar.gz" {
		t.Fatalf("got %q, want %q", data, "hello tar.gz")
	}
	if entry.MediaType != "text/plain" {
		t.Fatalf("got media type %q, want text/plain", entry.MediaType)
	}
}

func TestOpenOCIZipRangeReads(t *testing.T) {
	ctx := context.Background()
	reg := ocimem.New()

	// Build a zip artifact with a large payload so the zip is larger than
	// tailCacheSize and exercises selective GetBlobRange reads.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	addZip := func(name string, body []byte) {
		t.Helper()
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	addZip("index.md", []byte("# Welcome\n"))
	addZip("big.txt", bytes.Repeat([]byte("abcdefghij0123456789\n"), 8000))
	addZip("note.txt", []byte("hello range read"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	emptyDesc := artifact.EmptyConfigDescriptor()
	if _, err := reg.PushBlob(ctx, "demo/zipdocs", emptyDesc, bytes.NewReader(artifact.EmptyConfigBytes)); err != nil {
		t.Fatal(err)
	}
	blobBytes := zipBuf.Bytes()
	layerDesc := oci.Descriptor{
		MediaType: artifact.MediaTypeZip,
		Digest:    ocidigest.FromBytes(blobBytes),
		Size:      int64(len(blobBytes)),
	}
	if _, err := reg.PushBlob(ctx, "demo/zipdocs", layerDesc, bytes.NewReader(blobBytes)); err != nil {
		t.Fatal(err)
	}
	manifest := oci.IndexOrManifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeImageManifest,
		ArtifactType:  artifact.ArtifactType,
		Config:        &emptyDesc,
		Layers:        []oci.Descriptor{layerDesc},
	}
	mb, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.PushManifest(ctx, "demo/zipdocs", mb, oci.MediaTypeImageManifest, &oci.PushManifestParameters{
		Digest: ocidigest.FromBytes(mb),
		Tags:   []string{"v1"},
	}); err != nil {
		t.Fatal(err)
	}

	ref, err := artifact.ParseRef("example.com/demo/zipdocs:v1")
	if err != nil {
		t.Fatal(err)
	}

	b, err := bundle.OpenOCI(ctx, reg, ref)
	if err != nil {
		t.Fatalf("OpenOCI: %v", err)
	}
	if b.Entrypoint() != "index.md" {
		t.Fatalf("got entrypoint %q, want index.md", b.Entrypoint())
	}
	if len(b.Files()) != 3 {
		t.Fatalf("got %d files, want 3", len(b.Files()))
	}

	rc, entry, err := b.Open(ctx, "note.txt")
	if err != nil {
		t.Fatalf("Open note.txt: %v", err)
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello range read" {
		t.Fatalf("got %q, want %q", data, "hello range read")
	}
	if entry.MediaType != "text/plain" {
		t.Fatalf("got media type %q, want text/plain", entry.MediaType)
	}
}

func TestOpenOCITarGzipCompatibility(t *testing.T) {
	ctx := context.Background()
	reg := ocimem.New()

	var tarBuf bytes.Buffer
	gzw := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gzw)
	content := []byte("<h1>From Tar</h1>")
	if err := tw.WriteHeader(&tar.Header{
		Name: "index.html",
		Mode: 0o644,
		Size: int64(len(content)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}

	emptyDesc := artifact.EmptyConfigDescriptor()
	if _, err := reg.PushBlob(ctx, "demo/tar", emptyDesc, bytes.NewReader(artifact.EmptyConfigBytes)); err != nil {
		t.Fatal(err)
	}

	blobBytes := tarBuf.Bytes()
	layerDesc := oci.Descriptor{
		MediaType: oci.MediaTypeImageLayerGzip,
		Digest:    ocidigest.FromBytes(blobBytes),
		Size:      int64(len(blobBytes)),
	}
	if _, err := reg.PushBlob(ctx, "demo/tar", layerDesc, bytes.NewReader(blobBytes)); err != nil {
		t.Fatal(err)
	}

	manifest := oci.IndexOrManifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeImageManifest,
		ArtifactType:  artifact.ArtifactType,
		Config:        &emptyDesc,
		Layers:        []oci.Descriptor{layerDesc},
	}
	mb, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.PushManifest(ctx, "demo/tar", mb, oci.MediaTypeImageManifest, &oci.PushManifestParameters{
		Digest: ocidigest.FromBytes(mb),
		Tags:   []string{"v1"},
	}); err != nil {
		t.Fatal(err)
	}

	ref, err := artifact.ParseRef("example.com/demo/tar:v1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := bundle.OpenOCI(ctx, reg, ref)
	if err != nil {
		t.Fatalf("OpenOCI tar.gz: %v", err)
	}
	if b.Entrypoint() != "index.html" {
		t.Fatalf("got entrypoint %q, want index.html", b.Entrypoint())
	}
	rc, _, err := b.Open(ctx, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	got, _ := io.ReadAll(rc)
	if !strings.Contains(string(got), "From Tar") {
		t.Fatalf("unexpected tar content: %q", got)
	}
}
