package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ohseeeye/dossier/internal/artifact"
)

func TestResolvePushRef(t *testing.T) {
	// Default repo with no tag auto-generates a valid slugged tag.
	ref, err := resolvePushRef("jscarter3/dossier", "docker.io", "/tmp/corn-markdown", "", false, true)
	if err != nil {
		t.Fatalf("resolvePushRef default repo: %v", err)
	}
	if ref.Host != "docker.io" || ref.Repository != "jscarter3/dossier" {
		t.Fatalf("unexpected host/repo: %+v", ref)
	}
	if !strings.HasPrefix(ref.Tag, "corn-markdown-") {
		t.Fatalf("expected auto-tag starting with corn-markdown-, got %q", ref.Tag)
	}

	// Custom default registry applies when ref omits host.
	ref, err = resolvePushRef("ohseeeye/dossiers", "ghcr.io", "/tmp/report.md", "v1", false, true)
	if err != nil {
		t.Fatalf("resolvePushRef default registry: %v", err)
	}
	if ref.Host != "ghcr.io" || ref.Repository != "ohseeeye/dossiers" || ref.Tag != "v1" {
		t.Fatalf("unexpected ghcr ref: %+v", ref)
	}

	// Default repo with --tagless strips tag.
	ref, err = resolvePushRef("ghcr.io/org/dossiers:ignored", "docker.io", "/tmp/doc.md", "", true, true)
	if err != nil {
		t.Fatalf("resolvePushRef tagless: %v", err)
	}
	if ref.Tag != "" {
		t.Fatalf("expected empty tag with --tagless, got %q", ref.Tag)
	}

	// Explicit ref without tag stays tagless.
	ref, err = resolvePushRef("ghcr.io/org/dossiers", "docker.io", "/tmp/doc.md", "", false, false)
	if err != nil {
		t.Fatalf("resolvePushRef explicit tagless: %v", err)
	}
	if ref.Tag != "" {
		t.Fatalf("expected empty tag for explicit tagless ref, got %q", ref.Tag)
	}

	// --tag overrides tag cleanly.
	ref, err = resolvePushRef("jscarter3/dossier", "docker.io", "/tmp/doc.md", "v2", false, true)
	if err != nil {
		t.Fatalf("resolvePushRef --tag: %v", err)
	}
	if ref.Tag != "v2" {
		t.Fatalf("expected tag v2, got %q", ref.Tag)
	}
}

func TestBuildShareURLs(t *testing.T) {
	ref, err := artifact.ParseRef("jscarter3/dossier:corn-md")
	if err != nil {
		t.Fatal(err)
	}
	digestRef := "docker.io/jscarter3/dossier@sha256:abcdef"
	shareURL, digestURL := buildShareURLs("https://dossier.example.com/", ref, digestRef)
	if shareURL != "https://dossier.example.com/docker.io/jscarter3/dossier:corn-md" {
		t.Fatalf("unexpected shareURL: %q", shareURL)
	}
	if digestURL != "https://dossier.example.com/docker.io/jscarter3/dossier@sha256:abcdef" {
		t.Fatalf("unexpected digestURL: %q", digestURL)
	}

	ghcrRef, err := artifact.ParseRef("ghcr.io/ohseeeye/docs:v1")
	if err != nil {
		t.Fatal(err)
	}
	shareURL, digestURL = buildShareURLs("https://dossier.example.com", ghcrRef, "ghcr.io/ohseeeye/docs@sha256:1234")
	if shareURL != "https://dossier.example.com/ghcr.io/ohseeeye/docs:v1" {
		t.Fatalf("unexpected ghcr shareURL: %q", shareURL)
	}
	if digestURL != "https://dossier.example.com/ghcr.io/ohseeeye/docs@sha256:1234" {
		t.Fatalf("unexpected ghcr digestURL: %q", digestURL)
	}
}

func TestWriteStdinToTempFile(t *testing.T) {
	p, cleanup, err := writeStdinToTempFile("diagram.mmd", strings.NewReader("graph TD\nA-->B\n"))
	if err != nil {
		t.Fatalf("writeStdinToTempFile: %v", err)
	}
	defer cleanup()

	if filepath.Base(p) != "diagram.mmd" {
		t.Fatalf("got basename %q, want diagram.mmd", filepath.Base(p))
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "graph TD\nA-->B\n" {
		t.Fatalf("unexpected stdin temp file contents: %q", got)
	}
}
