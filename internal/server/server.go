package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/ohseeeye/dossier/internal/artifact"
	"github.com/ohseeeye/dossier/internal/bundle"
	"github.com/ohseeeye/dossier/internal/render"
	"github.com/ohseeeye/oci"
	"github.com/ohseeeye/oci/pkg/ociref"
)

const (
	maxInlineRenderSize     = 8 << 20 // 8 MiB cap for Markdown/Mermaid/Code inline rendering
	defaultTagTTL           = 60 * time.Second
	defaultMaxCachedBundles = 64
	artifactRobotsTag       = "noindex, nofollow, noarchive, nosnippet"
)

// Config configures the dossier HTTP viewer server.
type Config struct {
	// Pool provides OCI registry clients. If nil, a default RegistryPool is created.
	Pool *artifact.RegistryPool

	// LocalPath, when non-empty, enables previewing a local file or directory at /_local/.
	LocalPath string

	// DefaultRef, when non-empty, redirects "/" to this OCI reference.
	DefaultRef string

	// DefaultRegistry is used when an incoming URL omits an explicit registry
	// host (e.g. "/team/report:v1"). Empty defaults to "docker.io".
	DefaultRegistry string

	// UIOrigin and RawOrigin optionally split the viewer UI and raw artifact
	// content across two separate origins (e.g. "https://share.example.com" and
	// "https://share-content.net" mapped to the same Cloud Run service).
	// Both must be set together and use distinct hosts. When empty, both viewer
	// and raw routes are served from the same host.
	UIOrigin  string
	RawOrigin string

	// TagTTL controls how long a tag -> digest resolution (via HEAD) is cached
	// in memory before re-checking upstream. Zero defaults to 60s; negative disables
	// TTL caching (still using HEAD ResolveTag + digest caching).
	TagTTL time.Duration

	// MaxCachedBundles caps the number of unpacked OCI bundles kept in memory.
	// Zero defaults to 64.
	MaxCachedBundles int
}

type tagCacheEntry struct {
	digest    oci.Digest
	expiresAt time.Time
}

// Server is an http.Handler that renders local or OCI-backed dossier artifacts.
type Server struct {
	pool             *artifact.RegistryPool
	engine           *render.Engine
	localPath        string
	defaultRef       string
	defaultRegistry  string
	uiOrigin         string
	uiHost           string
	rawOrigin        string
	rawHost          string
	tagTTL           time.Duration
	maxCachedBundles int
	now              func() time.Time

	mu          sync.RWMutex
	bundleCache map[string]bundle.Bundle
	bundleOrder []string
	tagCache    map[string]tagCacheEntry

	tagGroup    flightGroup[oci.Digest]
	bundleGroup flightGroup[bundle.Bundle]
}

// New constructs a new dossier HTTP handler.
func New(cfg Config) (*Server, error) {
	if (cfg.UIOrigin == "") != (cfg.RawOrigin == "") {
		return nil, errors.New("UIOrigin and RawOrigin must both be set when enabling split-origin mode")
	}

	var uiOrigin, uiHost, rawOrigin, rawHost string
	if cfg.UIOrigin != "" {
		var err error
		uiOrigin, uiHost, err = parseOrigin(cfg.UIOrigin)
		if err != nil {
			return nil, fmt.Errorf("invalid UIOrigin: %w", err)
		}
		rawOrigin, rawHost, err = parseOrigin(cfg.RawOrigin)
		if err != nil {
			return nil, fmt.Errorf("invalid RawOrigin: %w", err)
		}
		if uiHost == rawHost {
			return nil, fmt.Errorf("UIOrigin and RawOrigin must use distinct hosts (both resolved to %q)", uiHost)
		}
	}

	eng, err := render.NewEngine()
	if err != nil {
		return nil, err
	}
	pool := cfg.Pool
	if pool == nil {
		pool = artifact.NewRegistryPool(artifact.ClientOptions{})
	}
	tagTTL := cfg.TagTTL
	if tagTTL == 0 {
		tagTTL = defaultTagTTL
	} else if tagTTL < 0 {
		tagTTL = 0
	}
	maxBundles := cfg.MaxCachedBundles
	if maxBundles <= 0 {
		maxBundles = defaultMaxCachedBundles
	}

	return &Server{
		pool:             pool,
		engine:           eng,
		localPath:        cfg.LocalPath,
		defaultRef:       strings.TrimLeft(cfg.DefaultRef, "/"),
		defaultRegistry:  strings.TrimRight(strings.TrimSpace(cfg.DefaultRegistry), "/"),
		uiOrigin:         uiOrigin,
		uiHost:           uiHost,
		rawOrigin:        rawOrigin,
		rawHost:          rawHost,
		tagTTL:           tagTTL,
		maxCachedBundles: maxBundles,
		now:              time.Now,
		bundleCache:      make(map[string]bundle.Bundle),
		tagCache:         make(map[string]tagCacheEntry),
	}, nil
}

// ServeHTTP dispatches viewer, raw asset, local preview, and landing routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	reqPath := r.URL.Path
	if reqPath == "/_healthz" {
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "ok\n")
		}
		return
	}
	if reqPath == "/favicon.svg" || reqPath == "/_assets/logo.svg" {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(render.LogoSVG())
		}
		return
	}
	if reqPath == "/favicon.ico" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if reqPath == "/robots.txt" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			if s.rawHost != "" && strings.ToLower(strings.TrimSpace(r.Host)) == s.rawHost {
				_, _ = io.WriteString(w, "User-agent: *\nDisallow: /\n")
			} else {
				// Allow crawlers to fetch "/" (indexable) and artifact viewer URLs
				// so they observe the X-Robots-Tag: noindex, nofollow header and
				// drop any externally linked artifact URLs from search indexes.
				// Disallow raw/internal endpoints to save crawl budget.
				_, _ = io.WriteString(w, "User-agent: *\nAllow: /\nDisallow: /_raw/\nDisallow: /_local/\nDisallow: /_healthz\n")
			}
		}
		return
	}

	isRawRoute := reqPath == "/_raw/_local" || strings.HasPrefix(reqPath, "/_raw/")

	// In split-origin mode, strictly isolate raw artifact routes to RawOrigin
	// and viewer UI routes away from RawOrigin.
	if s.rawHost != "" {
		reqHost := strings.ToLower(strings.TrimSpace(r.Host))
		if isRawRoute && reqHost != s.rawHost {
			http.NotFound(w, r)
			return
		}
		if !isRawRoute && reqHost == s.rawHost {
			http.NotFound(w, r)
			return
		}
	}

	switch {
	case reqPath == "/" || reqPath == "":
		s.handleHome(w, r)
	case reqPath == "/_raw/_local" || strings.HasPrefix(reqPath, "/_raw/_local/"):
		s.handleLocalRaw(w, r)
	case reqPath == "/_local" || strings.HasPrefix(reqPath, "/_local/"):
		s.handleLocalView(w, r)
	case strings.HasPrefix(reqPath, "/_raw/"):
		s.handleOCIRaw(w, r)
	default:
		s.handleOCIView(w, r)
	}
}

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if s.localPath != "" {
		http.Redirect(w, r, "/_local/", http.StatusFound)
		return
	}
	if s.defaultRef != "" {
		http.Redirect(w, r, "/"+s.defaultRef, http.StatusFound)
		return
	}
	setViewerSecurityHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.engine.RenderHome(w, "")
}

func (s *Server) handleLocalView(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", artifactRobotsTag)
	if s.localPath == "" {
		http.NotFound(w, r)
		return
	}
	b, err := bundle.OpenLocal(s.localPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to open local target: %v", err), http.StatusInternalServerError)
		return
	}

	relPath := strings.TrimPrefix(r.URL.Path, "/_local")
	relPath = strings.TrimPrefix(relPath, "/")
	s.serveBundleView(w, r, b, relPath, "/_local", s.rawOrigin+"/_raw/_local", "no-cache")
}

func (s *Server) handleLocalRaw(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", artifactRobotsTag)
	if s.localPath == "" {
		http.NotFound(w, r)
		return
	}
	b, err := bundle.OpenLocal(s.localPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to open local target: %v", err), http.StatusInternalServerError)
		return
	}

	relPath := strings.TrimPrefix(r.URL.Path, "/_raw/_local")
	relPath = strings.TrimPrefix(relPath, "/")
	s.serveBundleRaw(w, r, b, relPath, "/_raw/_local/", false)
}

func (s *Server) handleOCIView(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", artifactRobotsTag)
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	refStr, filePath, hasDelim := splitRefAndPath(trimmed)

	ref, err := artifact.ParseRefWithDefault(refStr, s.defaultRegistry)
	if err != nil || (ref.Tag == "" && ref.Digest == "") {
		setViewerSecurityHeaders(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		msg := fmt.Sprintf("Invalid OCI reference %q: must include a :tag or @digest", refStr)
		if err != nil {
			msg = fmt.Sprintf("Invalid OCI reference %q: %v", refStr, err)
		}
		_ = s.engine.RenderHome(w, msg)
		return
	}

	b, err := s.loadOCIBundle(r.Context(), ref)
	if err != nil {
		s.writeOCIViewError(w, refStr, err)
		return
	}

	viewBase := "/" + refStr + "/-"
	rawRef := refStr
	if digestRef := b.Meta().DigestRef; digestRef != "" {
		rawRef = digestRef
	}
	rawBase := s.rawOrigin + "/_raw/" + rawRef + "/-"

	// When the user visits /<ref> directly (without /-/) and there is a default
	// entrypoint, redirect to /<ref>/-/<entrypoint> so relative links resolve naturally.
	if !hasDelim && filePath == "" && r.URL.Query().Get("view") != "files" {
		if ep := b.Entrypoint(); ep != "" {
			http.Redirect(w, r, viewBase+"/"+escapePath(ep), http.StatusFound)
			return
		}
	}

	cacheControl := "public, max-age=60, s-maxage=300"
	if ref.Digest != "" {
		cacheControl = "public, max-age=3600, s-maxage=86400"
	}
	s.serveBundleView(w, r, b, filePath, viewBase, rawBase, cacheControl)
}

func (s *Server) handleOCIRaw(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", artifactRobotsTag)
	trimmed := strings.TrimPrefix(r.URL.Path, "/_raw/")
	refStr, filePath, _ := splitRefAndPath(trimmed)

	ref, err := artifact.ParseRefWithDefault(refStr, s.defaultRegistry)
	if err != nil || (ref.Tag == "" && ref.Digest == "") {
		http.Error(w, fmt.Sprintf("invalid OCI reference %q: must include a :tag or @digest", refStr), http.StatusBadRequest)
		return
	}

	b, err := s.loadOCIBundle(r.Context(), ref)
	if err != nil {
		var unsupported *bundle.UnsupportedArtifactError
		if errors.As(err, &unsupported) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.Error(w, unsupported.Error(), http.StatusUnsupportedMediaType)
			return
		}
		if errors.Is(err, artifact.ErrBlockedAddress) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, fmt.Sprintf("failed to load artifact %s: %v", refStr, err), http.StatusBadGateway)
		return
	}

	if filePath == "" {
		filePath = b.Entrypoint()
	}
	s.serveBundleRaw(w, r, b, filePath, "/_raw/"+refStr+"/-/", ref.Digest != "")
}

func (s *Server) loadOCIBundle(ctx context.Context, ref ociref.Reference) (bundle.Bundle, error) {
	reg, err := s.pool.ForHost(ref.Host)
	if err != nil {
		return nil, err
	}

	// Step 1: For tagged references without a digest, resolve the tag to its
	// canonical digest using HEAD (ResolveTag) with a short TTL cache and
	// singleflight coalescing. On registries like Docker Hub, HEAD requests do
	// not count against pull rate limits.
	if ref.Digest == "" && ref.Tag != "" {
		if digest, err := s.resolveTagDigest(ctx, reg, ref); err == nil && digest != "" {
			ref.Digest = digest
		} else if err != nil && !errors.Is(err, oci.ErrUnsupported) {
			return nil, err
		}
	}

	// Step 2: Serve immutable digest-pinned bundles directly from memory cache,
	// coalescing concurrent loads via singleflight.
	if ref.Digest != "" {
		cacheKey := ref.Host + "/" + ref.Repository + "@" + ref.Digest.String()
		if cached, ok := s.getCachedBundle(cacheKey); ok {
			return cached, nil
		}
		return s.bundleGroup.Do(cacheKey, func() (bundle.Bundle, error) {
			if cached, ok := s.getCachedBundle(cacheKey); ok {
				return cached, nil
			}
			b, err := bundle.OpenOCI(ctx, reg, ref)
			if err != nil {
				return nil, err
			}
			s.putCachedBundle(cacheKey, b)
			return b, nil
		})
	}

	// Fallback for registries that don't support ResolveTag (HEAD).
	return bundle.OpenOCI(ctx, reg, ref)
}

func (s *Server) resolveTagDigest(ctx context.Context, reg oci.Registry, ref ociref.Reference) (oci.Digest, error) {
	tagKey := ref.Host + "/" + ref.Repository + ":" + ref.Tag

	if s.tagTTL > 0 {
		s.mu.RLock()
		entry, ok := s.tagCache[tagKey]
		s.mu.RUnlock()
		if ok && s.now().Before(entry.expiresAt) {
			return entry.digest, nil
		}
	}

	return s.tagGroup.Do(tagKey, func() (oci.Digest, error) {
		if s.tagTTL > 0 {
			s.mu.RLock()
			entry, ok := s.tagCache[tagKey]
			s.mu.RUnlock()
			if ok && s.now().Before(entry.expiresAt) {
				return entry.digest, nil
			}
		}

		desc, err := reg.ResolveTag(ctx, ref.Repository, ref.Tag)
		if err != nil {
			return "", fmt.Errorf("resolve tag %s: %w", ref, err)
		}
		if desc.Digest == "" {
			return "", oci.ErrUnsupported
		}

		if s.tagTTL > 0 {
			now := s.now()
			s.mu.Lock()
			if len(s.tagCache) >= s.maxCachedBundles*4 {
				for k, v := range s.tagCache {
					if !now.Before(v.expiresAt) {
						delete(s.tagCache, k)
					}
				}
			}
			s.tagCache[tagKey] = tagCacheEntry{
				digest:    desc.Digest,
				expiresAt: now.Add(s.tagTTL),
			}
			s.mu.Unlock()
		}
		return desc.Digest, nil
	})
}

func (s *Server) getCachedBundle(key string) (bundle.Bundle, bool) {
	s.mu.RLock()
	b, ok := s.bundleCache[key]
	s.mu.RUnlock()
	return b, ok
}

func (s *Server) putCachedBundle(key string, b bundle.Bundle) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.bundleCache[key]; exists {
		s.bundleCache[key] = b
		return
	}
	for len(s.bundleCache) >= s.maxCachedBundles && len(s.bundleOrder) > 0 {
		oldest := s.bundleOrder[0]
		s.bundleOrder = s.bundleOrder[1:]
		delete(s.bundleCache, oldest)
	}
	s.bundleCache[key] = b
	s.bundleOrder = append(s.bundleOrder, key)
}

func (s *Server) serveBundleView(w http.ResponseWriter, r *http.Request, b bundle.Bundle, relPath, viewBase, rawBase, cacheControl string) {
	vc := render.ViewContext{
		Meta:        b.Meta(),
		Files:       b.Files(),
		CurrentPath: bundle.NormalizePath(relPath),
		ViewBase:    viewBase,
		RawBase:     rawBase,
		ForceFiles:  r.URL.Query().Get("view") == "files",
	}

	if vc.ForceFiles {
		setViewerSecurityHeaders(w)
		w.Header().Set("Cache-Control", cacheControl)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = s.engine.RenderDirectory(w, vc)
		return
	}

	if vc.CurrentPath == "" {
		if ep := b.Entrypoint(); ep != "" {
			http.Redirect(w, r, strings.TrimRight(viewBase, "/")+"/"+escapePath(ep), http.StatusFound)
			return
		}
		setViewerSecurityHeaders(w)
		w.Header().Set("Cache-Control", cacheControl)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = s.engine.RenderDirectory(w, vc)
		return
	}

	entry, ok := findFile(b.Files(), vc.CurrentPath)
	if !ok {
		// Check if relPath refers to a subdirectory with an index file.
		if subEP := findSubdirEntrypoint(b.Files(), vc.CurrentPath); subEP != "" {
			http.Redirect(w, r, strings.TrimRight(viewBase, "/")+"/"+escapePath(subEP), http.StatusFound)
			return
		}
		http.NotFound(w, r)
		return
	}

	// Avoid downloading large media/HTML payloads during shell page render since
	// images and HTML iframes load their content from RawBase directly.
	initialKind := render.DetectKind(entry.Path, entry.MediaType, nil)
	var content []byte
	if initialKind == render.KindMarkdown || initialKind == render.KindMermaid || initialKind == render.KindCode || initialKind == render.KindBinary {
		rc, _, err := b.Open(r.Context(), entry.Path)
		if err != nil {
			if errors.Is(err, bundle.ErrNotFound) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, fmt.Sprintf("failed to read %q: %v", entry.Path, err), http.StatusBadGateway)
			return
		}
		defer func() { _ = rc.Close() }()

		limit := int64(maxInlineRenderSize)
		if initialKind == render.KindBinary {
			limit = 512 // sniff header only
		}
		content, err = io.ReadAll(io.LimitReader(rc, limit))
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to read %q: %v", entry.Path, err), http.StatusBadGateway)
			return
		}
	}

	setViewerSecurityHeaders(w)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.engine.RenderFile(w, vc, entry, content); err != nil {
		http.Error(w, fmt.Sprintf("render error: %v", err), http.StatusInternalServerError)
	}
}

func (s *Server) serveBundleRaw(w http.ResponseWriter, r *http.Request, b bundle.Bundle, relPath, rawPrefix string, immutable bool) {
	clean := bundle.NormalizePath(relPath)
	if clean == "" {
		clean = b.Entrypoint()
	}

	rc, entry, err := b.Open(r.Context(), clean)
	if errors.Is(err, bundle.ErrNotFound) {
		if subEP := findSubdirEntrypoint(b.Files(), clean); subEP != "" {
			rc, entry, err = b.Open(r.Context(), subEP)
		}
	}
	if err != nil {
		if errors.Is(err, bundle.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, fmt.Sprintf("failed to open %q: %v", clean, err), http.StatusBadGateway)
		return
	}
	defer func() { _ = rc.Close() }()

	ct := entry.MediaType
	if ct == "" || ct == "application/octet-stream" {
		if byExt := mime.TypeByExtension(path.Ext(entry.Path)); byExt != "" {
			ct = byExt
		}
	}
	if strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "charset") {
		ct += "; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	s.setRawSecurityHeaders(w, r, ct, rawPrefix)

	if immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}

	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = io.Copy(w, rc)
}

func (s *Server) writeOCIViewError(w http.ResponseWriter, refStr string, err error) {
	setViewerSecurityHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	var unsupported *bundle.UnsupportedArtifactError
	if errors.As(err, &unsupported) {
		gotType := unsupported.GotArtifactType
		if gotType == "" {
			gotType = "(none)"
		}
		details := []render.ErrorDetail{
			{Label: "Reference", Value: refStr},
			{Label: "Expected", Value: unsupported.ExpectedArtifactType},
			{Label: "Found", Value: gotType},
		}
		if unsupported.GotMediaType != "" {
			details = append(details, render.ErrorDetail{Label: "MediaType", Value: unsupported.GotMediaType})
		}
		w.WriteHeader(http.StatusUnsupportedMediaType)
		_ = s.engine.RenderError(w, render.ErrorPageData{
			StatusCode: http.StatusUnsupportedMediaType,
			Title:      "Unsupported Artifact Type",
			Message:    "This OCI reference is not a dossier artifact and will not be rendered.",
			Details:    details,
			Hint:       "Push compatible artifacts with: dossier push <path> <ref>",
		})
		return
	}

	if errors.Is(err, artifact.ErrBlockedAddress) {
		w.WriteHeader(http.StatusForbidden)
		_ = s.engine.RenderError(w, render.ErrorPageData{
			StatusCode: http.StatusForbidden,
			Title:      "Registry Address Blocked",
			Message:    "Requests to loopback, private network, or link-local registry addresses are blocked by this server.",
			Details: []render.ErrorDetail{
				{Label: "Reference", Value: refStr},
			},
		})
		return
	}

	w.WriteHeader(http.StatusBadGateway)
	_ = s.engine.RenderError(w, render.ErrorPageData{
		StatusCode: http.StatusBadGateway,
		Title:      "Could Not Load Artifact",
		Message:    err.Error(),
		Details: []render.ErrorDetail{
			{Label: "Reference", Value: refStr},
		},
	})
}

func setViewerSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'; base-uri 'self'; object-src 'none'")
}

func (s *Server) setRawSecurityHeaders(w http.ResponseWriter, r *http.Request, contentType, rawPrefix string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Origin-Agent-Cluster", "?1")
	w.Header().Add("Vary", "Origin")

	// Allow relative fetch() from sandboxed iframes (which send Origin: null)
	// without granting arbitrary external websites CORS read access.
	if r.Header.Get("Origin") == "null" {
		w.Header().Set("Access-Control-Allow-Origin", "null")
	}

	frameAncestors := "'self'"
	if s.uiOrigin != "" {
		frameAncestors = s.uiOrigin
	}

	baseCT := strings.ToLower(strings.TrimSpace(contentType))
	if idx := strings.IndexByte(baseCT, ';'); idx >= 0 {
		baseCT = strings.TrimSpace(baseCT[:idx])
	}

	if baseCT == "text/html" || baseCT == "application/xhtml+xml" {
		scope := s.buildArtifactScopeURL(r, rawPrefix)
		w.Header().Set("Content-Security-Policy", buildHTMLSandboxCSP(scope, frameAncestors))
		return
	}

	// Non-HTML raw assets (SVGs, images, JS, CSS, JSON, etc.) are forced into an
	// opaque sandboxed origin with scripts disabled even if opened directly in a tab.
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; frame-ancestors "+frameAncestors)
}

func buildHTMLSandboxCSP(scope, frameAncestors string) string {
	withScope := func(base string) string {
		if scope == "" {
			if base == "" {
				return "'none'"
			}
			return base
		}
		if base == "" {
			return scope
		}
		return base + " " + scope
	}
	return strings.Join([]string{
		"sandbox allow-scripts allow-forms allow-popups",
		"default-src 'none'",
		"script-src " + withScope("'unsafe-inline'"),
		"style-src " + withScope("'unsafe-inline'"),
		"img-src " + withScope("data: blob:"),
		"font-src " + withScope("data:"),
		"media-src " + withScope(""),
		"connect-src " + withScope(""),
		"form-action 'none'",
		"frame-ancestors " + frameAncestors,
	}, "; ")
}

func (s *Server) buildArtifactScopeURL(r *http.Request, rawPrefix string) string {
	if !isSafeCSPToken(rawPrefix) {
		return ""
	}
	if !strings.HasPrefix(rawPrefix, "/") {
		rawPrefix = "/" + rawPrefix
	}
	if !strings.HasSuffix(rawPrefix, "/") {
		rawPrefix += "/"
	}
	if s.rawOrigin != "" {
		return s.rawOrigin + rawPrefix
	}

	host := strings.TrimSpace(r.Host)
	if host == "" || !isSafeCSPToken(host) {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if fwd := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); fwd != "" {
		first, _, _ := strings.Cut(fwd, ",")
		switch strings.ToLower(strings.TrimSpace(first)) {
		case "https":
			scheme = "https"
		case "http":
			scheme = "http"
		}
	}
	return scheme + "://" + host + rawPrefix
}

func parseOrigin(raw string) (origin, host string, err error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", err
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", fmt.Errorf("origin %q must use http or https scheme", raw)
	}
	if u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", "", fmt.Errorf("origin %q must be scheme://host[:port] with no path or query", raw)
	}
	host = strings.ToLower(u.Host)
	origin = scheme + "://" + host
	if !isSafeCSPToken(origin) {
		return "", "", fmt.Errorf("origin %q contains invalid characters", raw)
	}
	return origin, host, nil
}

func isSafeCSPToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7f || c == ';' || c == ',' || c == '\'' || c == '"' {
			return false
		}
	}
	return true
}

// splitRefAndPath splits "<oci-ref>/-/<filepath>" into refStr, filePath, and hasDelimiter.
func splitRefAndPath(p string) (string, string, bool) {
	if idx := strings.Index(p, "/-/"); idx >= 0 {
		return p[:idx], p[idx+3:], true
	}
	if strings.HasSuffix(p, "/-") {
		return strings.TrimSuffix(p, "/-"), "", true
	}
	return strings.TrimSuffix(p, "/"), "", false
}

func findFile(files []bundle.FileEntry, target string) (bundle.FileEntry, bool) {
	for _, f := range files {
		if f.Path == target {
			return f, true
		}
	}
	return bundle.FileEntry{}, false
}

func findSubdirEntrypoint(files []bundle.FileEntry, dir string) string {
	prefix := strings.Trim(dir, "/") + "/"
	candidates := []string{"index.html", "index.htm", "index.md", "readme.md"}
	for _, want := range candidates {
		for _, f := range files {
			if strings.HasPrefix(f.Path, prefix) {
				rest := strings.TrimPrefix(f.Path, prefix)
				if !strings.Contains(rest, "/") && strings.EqualFold(rest, want) {
					return f.Path
				}
			}
		}
	}
	return ""
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}
