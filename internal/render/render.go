package render

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/ohseeeye/dossier/internal/artifact"
	"github.com/ohseeeye/dossier/internal/bundle"
)

//go:embed templates/*.html templates/logo.svg
var templateFS embed.FS

//go:embed templates/logo.svg
var logoSVG []byte

// LogoSVG returns the embedded dossier SVG logo bytes.
func LogoSVG() []byte {
	return logoSVG
}

// ContentKind identifies which renderer handles a file.
type ContentKind string

const (
	KindMarkdown ContentKind = "markdown"
	KindMermaid  ContentKind = "mermaid"
	KindHTML     ContentKind = "html"
	KindImage    ContentKind = "image"
	KindCode     ContentKind = "code"
	KindBinary   ContentKind = "binary"
	KindDir      ContentKind = "dir"
)

// ViewContext supplies URLs and metadata needed to render an artifact view.
type ViewContext struct {
	Meta        bundle.Metadata
	Files       []bundle.FileEntry
	CurrentPath string
	ViewBase    string // e.g. "/ghcr.io/org/repo:v1/-" or "/_local"
	RawBase     string // e.g. "/_raw/ghcr.io/org/repo:v1/-" or "/_raw/_local"
	ForceFiles  bool   // true when ?view=files is requested
}

type pageData struct {
	Title        string
	Meta         bundle.Metadata
	CurrentPath  string
	ViewBase     string
	RawBase      string
	RawURL       string
	FilesURL     string
	PullCommand  string
	ShowSidebar  bool
	FullBleed    bool
	SidebarFiles []sidebarFile
	Kind         ContentKind
	HasMermaid   bool

	// Content-specific payloads
	MarkdownHTML template.HTML
	MermaidSrc   string
	CodeText     string
	CodeLines    []codeLine
	IsDiff       bool
	FileEntry    bundle.FileEntry
	DirEntries   []dirEntry
	ErrorMessage string
}

type sidebarFile struct {
	Path   string
	URL    string
	Active bool
}

type dirEntry struct {
	Path      string
	Size      string
	MediaType string
	ViewURL   string
	RawURL    string
}

type codeLine struct {
	Number int
	Text   string
	Class  string
}

// ErrorDetail is a single key/value line shown on the error page.
type ErrorDetail struct {
	Label string
	Value string
}

// ErrorPageData configures the simple error page.
type ErrorPageData struct {
	StatusCode int
	Title      string
	Message    string
	Details    []ErrorDetail
	Hint       string
}

// Engine compiles embedded HTML templates and renders bundle views.
type Engine struct {
	layout *template.Template
	home   *template.Template
	errTpl *template.Template
}

// NewEngine initializes the rendering engine from embedded templates.
func NewEngine() (*Engine, error) {
	layout, err := template.ParseFS(templateFS, "templates/layout.html")
	if err != nil {
		return nil, fmt.Errorf("parse layout template: %w", err)
	}
	home, err := template.ParseFS(templateFS, "templates/home.html")
	if err != nil {
		return nil, fmt.Errorf("parse home template: %w", err)
	}
	errTpl, err := template.ParseFS(templateFS, "templates/error.html")
	if err != nil {
		return nil, fmt.Errorf("parse error template: %w", err)
	}
	return &Engine{
		layout: layout,
		home:   home,
		errTpl: errTpl,
	}, nil
}

// RenderHome renders the landing page with an OCI reference opener form.
func (e *Engine) RenderHome(w io.Writer, errMsg string) error {
	return e.home.Execute(w, map[string]any{
		"Error": errMsg,
	})
}

// RenderError renders a small, self-contained HTML error page.
func (e *Engine) RenderError(w io.Writer, data ErrorPageData) error {
	return e.errTpl.Execute(w, data)
}

// RenderDirectory renders the file explorer view for a bundle.
func (e *Engine) RenderDirectory(w io.Writer, vc ViewContext) error {
	data := buildBasePageData(vc, KindDir)
	data.ShowSidebar = false
	for _, f := range vc.Files {
		data.DirEntries = append(data.DirEntries, dirEntry{
			Path:      f.Path,
			Size:      formatBytes(f.Size),
			MediaType: f.MediaType,
			ViewURL:   joinURL(vc.ViewBase, f.Path),
			RawURL:    joinURL(vc.RawBase, f.Path),
		})
	}
	return e.layout.Execute(w, data)
}

// RenderFile renders a specific file from a bundle using the appropriate renderer.
func (e *Engine) RenderFile(w io.Writer, vc ViewContext, entry bundle.FileEntry, content []byte) error {
	kind := DetectKind(entry.Path, entry.MediaType, content)
	data := buildBasePageData(vc, kind)
	data.FileEntry = entry
	data.RawURL = joinURL(vc.RawBase, entry.Path)

	switch kind {
	case KindMarkdown:
		res, err := RenderMarkdown(content, entry.Path, vc.ViewBase, vc.RawBase)
		if err != nil {
			return err
		}
		data.MarkdownHTML = template.HTML(res.HTML)
		data.HasMermaid = res.HasMermaid

	case KindMermaid:
		data.MermaidSrc = string(content)
		data.HasMermaid = true

	case KindHTML:
		data.FullBleed = true

	case KindImage:
		// Rendered via <img src="{{.RawURL}}"> in layout.

	case KindCode:
		text := string(content)
		data.CodeText = text
		ext := strings.ToLower(path.Ext(entry.Path))
		data.IsDiff = ext == ".diff" || ext == ".patch"
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		data.CodeLines = make([]codeLine, 0, len(lines))
		for i, line := range lines {
			cls := ""
			if data.IsDiff {
				switch {
				case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
					cls = "diff-add"
				case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
					cls = "diff-del"
				case strings.HasPrefix(line, "@@"):
					cls = "diff-hunk"
				}
			}
			data.CodeLines = append(data.CodeLines, codeLine{
				Number: i + 1,
				Text:   line,
				Class:  cls,
			})
		}

	case KindBinary:
		// Download card rendered in layout.
	}

	var buf bytes.Buffer
	if err := e.layout.Execute(&buf, data); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// DetectKind classifies a file into a renderer kind based on extension, media type, and content sniffing.
func DetectKind(filePath, mediaType string, sample []byte) ContentKind {
	ext := strings.ToLower(path.Ext(filePath))
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if idx := strings.IndexByte(mt, ';'); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}

	switch {
	case ext == ".md" || ext == ".markdown" || mt == "text/markdown":
		return KindMarkdown
	case ext == ".mmd" || ext == ".mermaid" || mt == artifact.MediaTypeMermaid:
		return KindMermaid
	case ext == ".html" || ext == ".htm" || mt == "text/html":
		return KindHTML
	case strings.HasPrefix(mt, "image/") || isImageExt(ext):
		return KindImage
	}

	if isTextExt(ext) || strings.HasPrefix(mt, "text/") ||
		mt == "application/json" || mt == "application/yaml" ||
		mt == "application/xml" || mt == "application/javascript" {
		return KindCode
	}

	// Sniff content if media type was generic.
	if len(sample) > 0 {
		sniffed := http.DetectContentType(sample)
		if strings.HasPrefix(sniffed, "image/") {
			return KindImage
		}
		if utf8.Valid(sample) && !bytes.ContainsRune(sample, 0) {
			return KindCode
		}
	}
	if len(sample) == 0 {
		return KindCode
	}
	return KindBinary
}

func buildBasePageData(vc ViewContext, kind ContentKind) pageData {
	title := vc.Meta.Title
	if vc.CurrentPath != "" && vc.CurrentPath != title {
		title = path.Base(vc.CurrentPath) + " — " + title
	}
	if title == "" {
		title = "dossier"
	}

	pullCmd := ""
	if !vc.Meta.IsLocal {
		ref := vc.Meta.Ref
		if ref == "" {
			ref = vc.Meta.DigestRef
		}
		if ref != "" {
			pullCmd = "dossier pull " + ref
		}
	}

	var sidebar []sidebarFile
	for _, f := range vc.Files {
		sidebar = append(sidebar, sidebarFile{
			Path:   f.Path,
			URL:    joinURL(vc.ViewBase, f.Path),
			Active: f.Path == vc.CurrentPath,
		})
	}

	filesURL := strings.TrimRight(vc.ViewBase, "/") + "/?view=files"

	return pageData{
		Title:        title,
		Meta:         vc.Meta,
		CurrentPath:  vc.CurrentPath,
		ViewBase:     vc.ViewBase,
		RawBase:      vc.RawBase,
		FilesURL:     filesURL,
		PullCommand:  pullCmd,
		ShowSidebar:  len(vc.Files) > 1 && kind != KindHTML,
		SidebarFiles: sidebar,
		Kind:         kind,
	}
}

func joinURL(base, relPath string) string {
	base = strings.TrimRight(base, "/")
	relPath = strings.TrimLeft(relPath, "/")
	if relPath == "" {
		return base + "/"
	}
	return base + "/" + escapePathSegments(relPath)
}

func isImageExt(ext string) bool {
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".avif", ".ico", ".bmp":
		return true
	}
	return false
}

func isTextExt(ext string) bool {
	switch ext {
	case ".txt", ".go", ".py", ".js", ".ts", ".tsx", ".jsx", ".css", ".scss",
		".json", ".yaml", ".yml", ".toml", ".xml", ".sh", ".bash", ".zsh",
		".sql", ".rs", ".java", ".c", ".h", ".cpp", ".hpp", ".rb", ".php",
		".diff", ".patch", ".csv", ".tsv", ".env", ".ini", ".conf", ".dockerfile",
		".makefile", ".tf", ".hcl", ".proto", ".graphql", ".log":
		return true
	}
	return false
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
