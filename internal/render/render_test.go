package render_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ohseeeye/dossier/internal/bundle"
	"github.com/ohseeeye/dossier/internal/render"
)

func TestRenderMarkdownRelativeLinksAndMermaid(t *testing.T) {
	md := []byte("# Docs\n\nSee [Architecture](./arch.md#overview), [Section](#docs), [External](https://example.com), and https://spam.example.org/backlink.\n\n![Logo](../assets/logo.png)\n\n```mermaid\ngraph LR\n  A --> B\n```\n")

	res, err := render.RenderMarkdown(md, "docs/index.md", "/ghcr.io/me/repo:v1/-", "/_raw/ghcr.io/me/repo:v1/-")
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	if !res.HasMermaid {
		t.Fatal("expected HasMermaid to be true")
	}
	if !strings.Contains(res.HTML, `<a href="/ghcr.io/me/repo:v1/-/docs/arch.md#overview">Architecture</a>`) {
		t.Fatalf("relative markdown link not rewritten properly (and should not have ugc rel):\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<a href="#docs">Section</a>`) {
		t.Fatalf("anchor link should not have ugc rel:\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<a href="https://example.com" rel="ugc nofollow noopener noreferrer">External</a>`) {
		t.Fatalf("external link should include rel=\"ugc nofollow noopener noreferrer\":\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<a href="https://spam.example.org/backlink" rel="ugc nofollow noopener noreferrer">https://spam.example.org/backlink</a>`) {
		t.Fatalf("autolinked external URL should include rel=\"ugc nofollow noopener noreferrer\":\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `src="/_raw/ghcr.io/me/repo:v1/-/assets/logo.png"`) {
		t.Fatalf("relative image not rewritten to raw base:\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<div class="mermaid">`) {
		t.Fatalf("mermaid block missing:\n%s", res.HTML)
	}
}

func TestRenderEngineHTMLIframeAndMermaid(t *testing.T) {
	eng, err := render.NewEngine()
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	// HTML artifact renders inside a sandboxed iframe.
	var htmlBuf bytes.Buffer
	vc := render.ViewContext{
		Meta:        bundle.Metadata{Title: "demo", Ref: "ghcr.io/me/app:v1"},
		Files:       []bundle.FileEntry{{Path: "index.html", MediaType: "text/html"}},
		CurrentPath: "index.html",
		ViewBase:    "/ghcr.io/me/app:v1/-",
		RawBase:     "/_raw/ghcr.io/me/app:v1/-",
	}
	if err := eng.RenderFile(&htmlBuf, vc, vc.Files[0], nil); err != nil {
		t.Fatalf("RenderFile html: %v", err)
	}
	out := htmlBuf.String()
	if !strings.Contains(out, `<iframe`) || !strings.Contains(out, `sandbox="allow-scripts allow-forms allow-popups"`) {
		t.Fatalf("expected sandboxed iframe in HTML output:\n%s", out)
	}
	if !strings.Contains(out, `src="/_raw/ghcr.io/me/app:v1/-/index.html"`) {
		t.Fatalf("expected raw iframe src:\n%s", out)
	}
	if !strings.Contains(out, `<meta name="robots" content="noindex, nofollow, noarchive, nosnippet">`) {
		t.Fatalf("expected noindex robots meta tag in rendered artifact layout:\n%s", out)
	}

	// Home page stays indexable (no noindex meta tag).
	var homeBuf bytes.Buffer
	if err := eng.RenderHome(&homeBuf, ""); err != nil {
		t.Fatalf("RenderHome: %v", err)
	}
	if strings.Contains(homeBuf.String(), `name="robots"`) {
		t.Fatalf("home page should remain indexable without noindex meta tag")
	}

	// Standalone Mermaid artifact includes mermaid ESM script.
	var mmdBuf bytes.Buffer
	vcMmd := render.ViewContext{
		Meta:        bundle.Metadata{Title: "flow.mmd", Ref: "ghcr.io/me/flow@sha256:abc"},
		Files:       []bundle.FileEntry{{Path: "flow.mmd", MediaType: "text/vnd.mermaid"}},
		CurrentPath: "flow.mmd",
		ViewBase:    "/ghcr.io/me/flow@sha256:abc/-",
		RawBase:     "/_raw/ghcr.io/me/flow@sha256:abc/-",
	}
	if err := eng.RenderFile(&mmdBuf, vcMmd, vcMmd.Files[0], []byte("sequenceDiagram\nA->>B: Hi\n")); err != nil {
		t.Fatalf("RenderFile mermaid: %v", err)
	}
	if !strings.Contains(mmdBuf.String(), "mermaid.esm.min.mjs") {
		t.Fatalf("expected mermaid CDN import in output")
	}
}
