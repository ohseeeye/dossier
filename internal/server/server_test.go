package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ohseeeye/dossier/internal/artifact"
	"github.com/ohseeeye/dossier/internal/server"
	"github.com/ohseeeye/oci"
	"github.com/ohseeeye/oci/ocimem"
	"github.com/ohseeeye/oci/ociserver"
	"github.com/ohseeeye/oci/pkg/ocidigest"
)

type handlerTransport struct {
	h http.Handler
}

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestEndToEndRegistryRendering(t *testing.T) {
	ctx := context.Background()

	// Exercise the full OCI HTTP distribution stack in-process.
	ociSrv, err := ociserver.New(ocimem.New(), nil)
	if err != nil {
		t.Fatalf("ociserver.New: %v", err)
	}
	host := "registry.test"

	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure:      true,
		BaseTransport: handlerTransport{h: ociSrv},
	})
	reg, err := pool.ForHost(host)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Push a multi-file Markdown bundle with a sibling image and relative link.
	mdDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(mdDir, "index.md"), []byte("# Home\n\nRead [Second](./second.md) and see ![Pic](./pixel.svg)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mdDir, "second.md"), []byte("# Second Page\n\nHello from page two!\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mdDir, "pixel.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"></svg>`), 0o644); err != nil {
		t.Fatal(err)
	}

	mdRef, err := artifact.ParseRef(host + "/team/docs:v1")
	if err != nil {
		t.Fatal(err)
	}
	mdPush, err := artifact.Push(ctx, reg, mdDir, mdRef, artifact.PushOptions{})
	if err != nil {
		t.Fatalf("push md bundle: %v", err)
	}

	// 2. Push an HTML bundle tagless (digest-only).
	htmlDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(htmlDir, "index.html"), []byte(`<!doctype html><link rel="stylesheet" href="app.css"><h1>Hello App</h1>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(htmlDir, "app.css"), []byte(`body { color: navy; }`), 0o644); err != nil {
		t.Fatal(err)
	}

	htmlRef, err := artifact.ParseRef(host + "/team/webapp")
	if err != nil {
		t.Fatal(err)
	}
	htmlPush, err := artifact.Push(ctx, reg, htmlDir, htmlRef, artifact.PushOptions{})
	if err != nil {
		t.Fatalf("push html bundle: %v", err)
	}

	handler, err := server.New(server.Config{Pool: pool})
	if err != nil {
		t.Fatal(err)
	}

	// Visiting /<host>/team/docs:v1 redirects to /<host>/team/docs:v1/-/index.md.
	rec := get(handler, "/"+host+"/team/docs:v1")
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect, got %d: %s", rec.Code, rec.Body.String())
	}
	wantLoc := "/" + host + "/team/docs:v1/-/index.md"
	if gotLoc := rec.Header().Get("Location"); gotLoc != wantLoc {
		t.Fatalf("got redirect Location %q, want %q", gotLoc, wantLoc)
	}

	// Follow redirect to render index.md and verify rewritten links + image.
	rec = get(handler, wantLoc)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET index.md status %d: %s", rec.Code, body)
	}
	if !strings.Contains(body, `href="/`+host+`/team/docs:v1/-/second.md"`) {
		t.Fatalf("expected rewritten link to second.md in body:\n%s", body)
	}
	if !strings.Contains(body, `src="/_raw/`+mdPush.DigestRef+`/-/pixel.svg"`) {
		t.Fatalf("expected rewritten digest-pinned raw image src in body:\n%s", body)
	}

	// Fetch linked second.md and raw pixel.svg.
	rec = get(handler, "/"+host+"/team/docs:v1/-/second.md")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Hello from page two!") {
		t.Fatalf("unexpected second.md response (%d):\n%s", rec.Code, rec.Body.String())
	}

	rec = get(handler, "/_raw/"+host+"/team/docs:v1/-/pixel.svg")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<svg") {
		t.Fatalf("unexpected svg response (%d): %s", rec.Code, rec.Body.String())
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox;") || strings.Contains(csp, "allow-scripts") {
		t.Fatalf("expected script-free sandbox CSP on raw SVG, got %q", csp)
	}

	// Fetch digest-only HTML bundle and verify redirect -> iframe + raw relative CSS asset.
	rec = get(handler, "/"+htmlPush.DigestRef)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected redirect for digest HTML bundle, got %d", rec.Code)
	}
	rec = get(handler, rec.Header().Get("Location"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `sandbox="allow-scripts allow-forms allow-popups"`) {
		t.Fatalf("expected sandboxed iframe for digest HTML bundle (%d):\n%s", rec.Code, rec.Body.String())
	}
	if xfo := rec.Header().Get("X-Frame-Options"); xfo != "SAMEORIGIN" {
		t.Fatalf("expected SAMEORIGIN X-Frame-Options on viewer, got %q", xfo)
	}

	// Direct request to /_raw/<ref>/-/index.html must enforce HTTP CSP sandbox + path-scoped origin.
	htmlRawReq := httptest.NewRequest(http.MethodGet, "/_raw/"+htmlPush.DigestRef+"/-/index.html", nil)
	htmlRawReq.Host = "share.example.com"
	htmlRawReq.Header.Set("X-Forwarded-Proto", "https")
	htmlRawReq.Header.Set("Origin", "null")
	htmlRawRec := httptest.NewRecorder()
	handler.ServeHTTP(htmlRawRec, htmlRawReq)
	if htmlRawRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for raw index.html, got %d", htmlRawRec.Code)
	}
	wantScope := "https://share.example.com/_raw/" + htmlPush.DigestRef + "/-/"
	gotCSP := htmlRawRec.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"sandbox allow-scripts allow-forms allow-popups",
		"default-src 'none'",
		"script-src 'unsafe-inline' " + wantScope,
		"connect-src " + wantScope,
		"form-action 'none'",
		"frame-ancestors 'self'",
	} {
		if !strings.Contains(gotCSP, want) {
			t.Fatalf("raw HTML CSP missing %q:\nfull CSP: %s", want, gotCSP)
		}
	}
	if oac := htmlRawRec.Header().Get("Origin-Agent-Cluster"); oac != "?1" {
		t.Fatalf("expected Origin-Agent-Cluster ?1, got %q", oac)
	}
	if rp := htmlRawRec.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		t.Fatalf("expected Referrer-Policy no-referrer, got %q", rp)
	}
	if acao := htmlRawRec.Header().Get("Access-Control-Allow-Origin"); acao != "null" {
		t.Fatalf("expected Access-Control-Allow-Origin null for opaque iframe, got %q", acao)
	}

	// External Origin must NOT receive CORS access to /_raw/.
	evilReq := httptest.NewRequest(http.MethodGet, "/_raw/"+htmlPush.DigestRef+"/-/app.css", nil)
	evilReq.Header.Set("Origin", "https://evil.example")
	evilRec := httptest.NewRecorder()
	handler.ServeHTTP(evilRec, evilReq)
	if acao := evilRec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
		t.Fatalf("expected no CORS header for external origin, got %q", acao)
	}
	if evilRec.Code != http.StatusOK || !strings.Contains(evilRec.Body.String(), "navy") {
		t.Fatalf("expected raw app.css (%d): %s", evilRec.Code, evilRec.Body.String())
	}
	if cc := evilRec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("expected immutable Cache-Control for digest asset, got %q", cc)
	}
}

func TestLocalPreviewHandler(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "diagram.mmd"), []byte("graph TD\n  X --> Y\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	h, err := server.New(server.Config{LocalPath: dir})
	if err != nil {
		t.Fatal(err)
	}

	// "/" redirects to "/_local/" -> "/_local/diagram.mmd".
	rec := get(h, "/")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/_local/" {
		t.Fatalf("expected redirect to /_local/, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = get(h, "/_local/")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/_local/diagram.mmd" {
		t.Fatalf("expected redirect to /_local/diagram.mmd, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = get(h, "/_local/diagram.mmd")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "mermaid.esm.min.mjs") || !strings.Contains(body, "X --&gt; Y") {
		t.Fatalf("expected rendered mermaid page:\n%s", body)
	}
}

func TestSplitOriginIsolation(t *testing.T) {
	// Config validation checks.
	if _, err := server.New(server.Config{UIOrigin: "https://share.example.com"}); err == nil {
		t.Fatal("expected error when only UIOrigin is set")
	}
	if _, err := server.New(server.Config{
		UIOrigin:  "https://share.example.com",
		RawOrigin: "https://share.example.com",
	}); err == nil {
		t.Fatal("expected error when UIOrigin and RawOrigin share the same host")
	}

	ctx := context.Background()
	ociSrv, err := ociserver.New(ocimem.New(), nil)
	if err != nil {
		t.Fatalf("ociserver.New: %v", err)
	}
	regHost := "registry.test"
	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure:      true,
		BaseTransport: handlerTransport{h: ociSrv},
	})
	reg, err := pool.ForHost(regHost)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>Hi</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "doc.md"), []byte("# Doc\n![Img](./pic.svg)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pic.svg"), []byte("<svg></svg>"), 0o644); err != nil {
		t.Fatal(err)
	}

	refStr := regHost + "/org/demo:v1"
	ref, err := artifact.ParseRef(refStr)
	if err != nil {
		t.Fatal(err)
	}
	pushRes, err := artifact.Push(ctx, reg, dir, ref, artifact.PushOptions{})
	if err != nil {
		t.Fatal(err)
	}

	h, err := server.New(server.Config{
		Pool:      pool,
		UIOrigin:  "https://share.example.com",
		RawOrigin: "https://share-content.net",
	})
	if err != nil {
		t.Fatalf("server.New split-origin: %v", err)
	}

	reqOnHost := func(host, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Health check works on both hosts.
	if rec := reqOnHost("share.example.com", "/_healthz"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on UI /_healthz, got %d", rec.Code)
	}
	if rec := reqOnHost("share-content.net", "/_healthz"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on raw /_healthz, got %d", rec.Code)
	}

	// Raw routes MUST be blocked on the UI host.
	if rec := reqOnHost("share.example.com", "/_raw/"+refStr+"/-/index.html"); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /_raw/ on UI host, got %d", rec.Code)
	}

	// Viewer routes MUST be blocked on the raw host.
	if rec := reqOnHost("share-content.net", "/"+refStr+"/-/index.html"); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for viewer route on raw host, got %d", rec.Code)
	}
	if rec := reqOnHost("share-content.net", "/"); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for / on raw host, got %d", rec.Code)
	}

	// Viewer HTML page on UI host points iframe src to RawOrigin pinned to digest.
	rec := reqOnHost("share.example.com", "/"+refStr+"/-/index.html")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on UI host, got %d: %s", rec.Code, rec.Body.String())
	}
	wantIframeSrc := `src="https://share-content.net/_raw/` + pushRes.DigestRef + `/-/index.html"`
	if !strings.Contains(rec.Body.String(), wantIframeSrc) {
		t.Fatalf("expected iframe src %s in body:\n%s", wantIframeSrc, rec.Body.String())
	}

	// Markdown relative image on UI host points to RawOrigin pinned to digest.
	rec = reqOnHost("share.example.com", "/"+refStr+"/-/doc.md")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on doc.md, got %d", rec.Code)
	}
	wantImgSrc := `src="https://share-content.net/_raw/` + pushRes.DigestRef + `/-/pic.svg"`
	if !strings.Contains(rec.Body.String(), wantImgSrc) {
		t.Fatalf("expected markdown img src %s in body:\n%s", wantImgSrc, rec.Body.String())
	}

	// Raw HTML on RawOrigin sets frame-ancestors to UIOrigin and path-scopes CSP to RawOrigin.
	rec = reqOnHost("share-content.net", "/_raw/"+refStr+"/-/index.html")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on raw host, got %d", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	wantScope := "https://share-content.net/_raw/" + refStr + "/-/"
	for _, want := range []string{
		"sandbox allow-scripts allow-forms allow-popups",
		"script-src 'unsafe-inline' " + wantScope,
		"connect-src " + wantScope,
		"frame-ancestors https://share.example.com",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("split-origin raw HTML CSP missing %q:\n%s", want, csp)
		}
	}

	// Raw SVG on RawOrigin sets script-free sandbox CSP and frame-ancestors UIOrigin.
	rec = reqOnHost("share-content.net", "/_raw/"+refStr+"/-/pic.svg")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for raw svg on raw host, got %d", rec.Code)
	}
	svgCSP := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(svgCSP, "frame-ancestors https://share.example.com") || strings.Contains(svgCSP, "allow-scripts") {
		t.Fatalf("unexpected raw SVG CSP in split-origin mode: %q", svgCSP)
	}
}

func TestRejectsNonDossierArtifacts(t *testing.T) {
	ctx := context.Background()
	mem := ocimem.New()
	ociSrv, err := ociserver.New(mem, nil)
	if err != nil {
		t.Fatalf("ociserver.New: %v", err)
	}
	regHost := "registry.test"
	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure:      true,
		BaseTransport: handlerTransport{h: ociSrv},
	})

	// Push a standard container image manifest (no artifactType) and a foreign artifactType manifest.
	cfgBytes := []byte(`{"architecture":"amd64","os":"linux"}`)
	cfgDesc := oci.Descriptor{
		MediaType: oci.MediaTypeImageConfig,
		Digest:    ocidigest.FromBytes(cfgBytes),
		Size:      int64(len(cfgBytes)),
	}
	layerBytes := []byte("not a dossier artifact")
	layerDesc := oci.Descriptor{
		MediaType: oci.MediaTypeImageLayer,
		Digest:    ocidigest.FromBytes(layerBytes),
		Size:      int64(len(layerBytes)),
	}

	pushForeign := func(repo, tag, artifactType string) {
		t.Helper()
		if _, err := mem.PushBlob(ctx, repo, cfgDesc, strings.NewReader(string(cfgBytes))); err != nil {
			t.Fatal(err)
		}
		if _, err := mem.PushBlob(ctx, repo, layerDesc, strings.NewReader(string(layerBytes))); err != nil {
			t.Fatal(err)
		}
		m := oci.IndexOrManifest{
			SchemaVersion: 2,
			MediaType:     oci.MediaTypeImageManifest,
			ArtifactType:  artifactType,
			Config:        &cfgDesc,
			Layers:        []oci.Descriptor{layerDesc},
		}
		mb, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mem.PushManifest(ctx, repo, mb, oci.MediaTypeImageManifest, &oci.PushManifestParameters{
			Digest: ocidigest.FromBytes(mb),
			Tags:   []string{tag},
		}); err != nil {
			t.Fatal(err)
		}
	}

	pushForeign("library/ubuntu", "latest", "")
	pushForeign("charts/mychart", "v1", "application/vnd.cncf.helm.config.v1+json")

	h, err := server.New(server.Config{Pool: pool})
	if err != nil {
		t.Fatal(err)
	}

	// Container image with no artifactType renders a 415 error page on viewer route.
	rec := get(h, "/"+regHost+"/library/ubuntu:latest")
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for container image, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"Unsupported Artifact Type", "(none)", artifact.ArtifactType} {
		if !strings.Contains(body, want) {
			t.Fatalf("error page missing %q:\n%s", want, body)
		}
	}

	// Foreign artifactType renders a 415 error page showing the unexpected artifactType.
	rec = get(h, "/"+regHost+"/charts/mychart:v1")
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for foreign artifactType, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "application/vnd.cncf.helm.config.v1&#43;json") {
		t.Fatalf("expected foreign artifactType in error page:\n%s", rec.Body.String())
	}

	// Raw route also rejects non-dossier artifacts with 415 plain text.
	rec = get(h, "/_raw/"+regHost+"/library/ubuntu:latest/-/anything")
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 on raw route, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("expected text/plain error on raw route, got %q", ct)
	}
}

func TestServerSSRFBlockedReturns403(t *testing.T) {
	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		BlockPrivateIPs: true,
	})
	h, err := server.New(server.Config{Pool: pool})
	if err != nil {
		t.Fatal(err)
	}

	rec := get(h, "/169.254.169.254/compute/v1:latest")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for metadata IP on viewer route, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Registry Address Blocked") {
		t.Fatalf("expected blocked error page:\n%s", rec.Body.String())
	}

	rec = get(h, "/metadata.google.internal/compute/v1:latest")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for metadata.google.internal on viewer route, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = get(h, "/_raw/localhost:8080/org/repo:v1/-/index.html")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for localhost on raw route, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHostlessRefDefaultsToDockerHub(t *testing.T) {
	ctx := context.Background()
	mem := ocimem.New()
	ociSrv, err := ociserver.New(mem, nil)
	if err != nil {
		t.Fatalf("ociserver.New: %v", err)
	}

	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure:      true,
		BaseTransport: handlerTransport{h: ociSrv},
	})
	reg, err := pool.ForHost("foo.bar")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	mmdPath := filepath.Join(dir, "flow.mmd")
	if err := os.WriteFile(mmdPath, []byte("graph LR\n  A --> B\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ref, err := artifact.ParseRefWithDefault("jscarter3/dossier:mermaid", "foo.bar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := artifact.Push(ctx, reg, mmdPath, ref, artifact.PushOptions{}); err != nil {
		t.Fatal(err)
	}

	h, err := server.New(server.Config{Pool: pool, DefaultRegistry: "foo.bar"})
	if err != nil {
		t.Fatal(err)
	}

	// Hostless URL /jscarter3/dossier:mermaid resolves against docker.io.
	rec := get(h, "/jscarter3/dossier:mermaid")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/jscarter3/dossier:mermaid/-/flow.mmd" {
		t.Fatalf("expected redirect to /jscarter3/dossier:mermaid/-/flow.mmd, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = get(h, rec.Header().Get("Location"))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for hostless mermaid view, got %d", rec.Code)
	}
	for _, want := range []string{"mmd-zoom-in", "mmd-zoom-fit", "useMaxWidth: false"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("expected %q in mermaid page", want)
		}
	}

	// Tagless/digestless path returns 400 with X-Robots-Tag rather than querying registry.
	if rec := get(h, "/jscarter3/dossier"); rec.Code != http.StatusBadRequest || rec.Header().Get("X-Robots-Tag") != "noindex, nofollow, noarchive, nosnippet" {
		t.Fatalf("expected 400 with X-Robots-Tag when tag and digest are both missing, got %d %q", rec.Code, rec.Header().Get("X-Robots-Tag"))
	}

	// robots.txt allows "/" and artifact viewer paths (so crawlers observe X-Robots-Tag: noindex)
	// while disallowing /_raw/, /_local/, and /_healthz.
	robotsRec := get(h, "/robots.txt")
	if robotsRec.Code != http.StatusOK ||
		!strings.Contains(robotsRec.Body.String(), "Allow: /\n") ||
		!strings.Contains(robotsRec.Body.String(), "Disallow: /_raw/\n") {
		t.Fatalf("unexpected /robots.txt response: %d %q", robotsRec.Code, robotsRec.Body.String())
	}

	// Home page stays indexable (no X-Robots-Tag) and includes description, logo, and GitHub link.
	homeRec := get(h, "/")
	if homeRec.Code != http.StatusOK ||
		homeRec.Header().Get("X-Robots-Tag") != "" ||
		!strings.Contains(homeRec.Body.String(), "https://github.com/ohseeeye/dossier") ||
		!strings.Contains(homeRec.Body.String(), "/_assets/logo.svg") {
		t.Fatalf("expected indexable home page with GitHub link and logo, got %d X-Robots-Tag=%q", homeRec.Code, homeRec.Header().Get("X-Robots-Tag"))
	}

	// Favicon and logo asset routes return SVG.
	for _, assetPath := range []string{"/favicon.svg", "/_assets/logo.svg"} {
		rec := get(h, assetPath)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "image/svg+xml") || !strings.Contains(rec.Body.String(), "<svg") {
			t.Fatalf("unexpected %s response: %d %q", assetPath, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
}

type countingTransport struct {
	h            http.Handler
	headManifest atomic.Int32
	getManifest  atomic.Int32
	getBlob      atomic.Int32
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p := req.URL.Path
	switch {
	case strings.Contains(p, "/manifests/") && req.Method == http.MethodHead:
		t.headManifest.Add(1)
	case strings.Contains(p, "/manifests/") && req.Method == http.MethodGet:
		t.getManifest.Add(1)
	case strings.Contains(p, "/blobs/") && req.Method == http.MethodGet:
		t.getBlob.Add(1)
	}
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func TestTaggedMultiFilePullCountAndCaching(t *testing.T) {
	ctx := context.Background()
	mem := ocimem.New()
	ociSrv, err := ociserver.New(mem, nil)
	if err != nil {
		t.Fatalf("ociserver.New: %v", err)
	}

	// Push a multi-file HTML bundle directly into ocimem.
	dir := t.TempDir()
	for name, content := range map[string]string{
		"index.html": `<link rel="stylesheet" href="style.css"><script src="app.js"></script><img src="a.svg"><img src="b.svg">`,
		"style.css":  `body { color: gold; }`,
		"app.js":     `console.log("ok");`,
		"a.svg":      `<svg></svg>`,
		"b.svg":      `<svg></svg>`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	host := "registry.test"
	ref, err := artifact.ParseRef(host + "/org/site:v1")
	if err != nil {
		t.Fatal(err)
	}
	pushRes, err := artifact.Push(ctx, mem, dir, ref, artifact.PushOptions{})
	if err != nil {
		t.Fatal(err)
	}

	ct := &countingTransport{h: ociSrv}
	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure:      true,
		BaseTransport: ct,
	})
	h, err := server.New(server.Config{
		Pool:   pool,
		TagTTL: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a full browser load of a tagged 5-file HTML page (7 HTTP requests)
	// followed by a second visitor hitting the exact same tagged URL.
	paths := []string{
		"/" + host + "/org/site:v1",
		"/" + host + "/org/site:v1/-/index.html",
		"/_raw/" + pushRes.DigestRef + "/-/index.html",
		"/_raw/" + pushRes.DigestRef + "/-/style.css",
		"/_raw/" + pushRes.DigestRef + "/-/app.js",
		"/_raw/" + pushRes.DigestRef + "/-/a.svg",
		"/_raw/" + pushRes.DigestRef + "/-/b.svg",
		// Second visitor loading by tag
		"/" + host + "/org/site:v1",
		"/" + host + "/org/site:v1/-/index.html",
	}
	for _, p := range paths {
		rec := get(h, p)
		if rec.Code != http.StatusOK && rec.Code != http.StatusFound {
			t.Fatalf("GET %s returned %d: %s", p, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("X-Robots-Tag"); got != "noindex, nofollow, noarchive, nosnippet" {
			t.Fatalf("GET %s missing expected X-Robots-Tag, got %q", p, got)
		}
	}

	if got := ct.headManifest.Load(); got != 1 {
		t.Fatalf("expected 1 HEAD /manifests call, got %d", got)
	}
	if got := ct.getManifest.Load(); got != 1 {
		t.Fatalf("expected 1 GET /manifests call across 9 requests, got %d", got)
	}
	if got := ct.getBlob.Load(); got != 1 {
		t.Fatalf("expected 1 GET /blobs call across 9 requests, got %d", got)
	}

	// Even with tag TTL disabled (forcing upstream HEAD on every tag request),
	// GET /manifests must remain 1 as long as the tag still points to the cached digest.
	hNoTTL, err := server.New(server.Config{
		Pool:   pool,
		TagTTL: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		rec := get(hNoTTL, "/"+host+"/org/site:v1/-/index.html")
		if rec.Code != http.StatusOK {
			t.Fatalf("iteration %d: got %d", i, rec.Code)
		}
	}
	if got := ct.getManifest.Load(); got != 1 {
		t.Fatalf("expected GET /manifests to stay at 1 after HEAD rechecks, got %d", got)
	}
	if got := ct.headManifest.Load(); got != 4 {
		t.Fatalf("expected 4 total HEAD /manifests calls (1 + 3 rechecks), got %d", got)
	}
}

func TestServerCustomDefaultRegistry(t *testing.T) {
	ctx := context.Background()
	internalMem := ocimem.New()
	otherMem := ocimem.New()

	dir := t.TempDir()
	internalFile := filepath.Join(dir, "report.md")
	if err := os.WriteFile(internalFile, []byte("# Internal Report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	otherFile := filepath.Join(dir, "note.md")
	if err := os.WriteFile(otherFile, []byte("# Other Registry Note\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	internalRef, err := artifact.ParseRef("registry.internal.test/team/report:v1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := artifact.Push(ctx, internalMem, internalFile, internalRef, artifact.PushOptions{}); err != nil {
		t.Fatal(err)
	}

	otherRef, err := artifact.ParseRef("other.registry.test/org/note:v2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := artifact.Push(ctx, otherMem, otherFile, otherRef, artifact.PushOptions{}); err != nil {
		t.Fatal(err)
	}

	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		CustomRegistry: func(host string) (oci.Registry, error) {
			switch host {
			case "registry.internal.test":
				return internalMem, nil
			case "other.registry.test":
				return otherMem, nil
			default:
				return nil, fmt.Errorf("unexpected registry host %q", host)
			}
		},
	})

	h, err := server.New(server.Config{
		Pool:            pool,
		DefaultRegistry: "registry.internal.test",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Hostless view URL resolves against DefaultRegistry (registry.internal.test).
	rec := get(h, "/team/report:v1")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/team/report:v1/-/report.md" {
		t.Fatalf("expected redirect to /team/report:v1/-/report.md, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = get(h, rec.Header().Get("Location"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Internal Report") {
		t.Fatalf("expected rendered Internal Report, got %d: %s", rec.Code, rec.Body.String())
	}

	// Hostless raw URL also resolves against DefaultRegistry.
	rawRec := get(h, "/_raw/team/report:v1/-/report.md")
	if rawRec.Code != http.StatusOK || !strings.Contains(rawRec.Body.String(), "# Internal Report") {
		t.Fatalf("expected raw Internal Report, got %d: %s", rawRec.Code, rawRec.Body.String())
	}

	// Explicit-host URL still resolves against its explicit registry.
	otherRec := get(h, "/other.registry.test/org/note:v2/-/note.md")
	if otherRec.Code != http.StatusOK || !strings.Contains(otherRec.Body.String(), "Other Registry Note") {
		t.Fatalf("expected rendered Other Registry Note, got %d: %s", otherRec.Code, otherRec.Body.String())
	}
}
