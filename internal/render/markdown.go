package render

import (
	"bytes"
	"html"
	"net/url"
	"path"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// MarkdownResult holds rendered HTML and metadata from a Markdown document.
type MarkdownResult struct {
	HTML       string
	HasMermaid bool
}

// RenderMarkdown converts Markdown source to safe HTML with GFM extensions,
// rewrites relative links (to viewBase) and relative images (to rawBase),
// and renders fenced ```mermaid blocks for Mermaid.js.
func RenderMarkdown(src []byte, currentPath, viewBase, rawBase string) (MarkdownResult, error) {
	currentDir := path.Dir(currentPath)
	if currentDir == "." {
		currentDir = ""
	}

	var hasMermaid bool

	md := goldmark.New(
		goldmark.WithExtensions(
			extension.GFM,
			extension.Typographer,
		),
		goldmark.WithParserOptions(
			parser.WithAutoHeadingID(),
			parser.WithASTTransformers(
				util.Prioritized(&relativeLinkTransformer{
					currentDir: currentDir,
					viewBase:   strings.TrimRight(viewBase, "/"),
					rawBase:    strings.TrimRight(rawBase, "/"),
				}, 100),
			),
		),
		goldmark.WithRendererOptions(
			gmhtml.WithHardWraps(),
			renderer.WithNodeRenderers(
				util.Prioritized(&mermaidFenceRenderer{
					hasMermaid: &hasMermaid,
				}, 100),
			),
		),
	)

	var buf bytes.Buffer
	if err := md.Convert(src, &buf); err != nil {
		return MarkdownResult{}, err
	}
	return MarkdownResult{
		HTML:       buf.String(),
		HasMermaid: hasMermaid,
	}, nil
}

type relativeLinkTransformer struct {
	currentDir string
	viewBase   string
	rawBase    string
}

var externalLinkRel = []byte("ugc nofollow noopener noreferrer")

func (t *relativeLinkTransformer) Transform(node *ast.Document, _ text.Reader, _ parser.Context) {
	_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.Image:
			if rewritten, ok := t.rewriteDest(string(v.Destination), t.rawBase); ok {
				v.Destination = []byte(rewritten)
			}
		case *ast.Link:
			dest := string(v.Destination)
			if rewritten, ok := t.rewriteDest(dest, t.viewBase); ok {
				v.Destination = []byte(rewritten)
			} else if isExternalDest(dest) {
				v.SetAttributeString("rel", externalLinkRel)
			}
		case *ast.AutoLink:
			if v.AutoLinkType == ast.AutoLinkURL {
				v.SetAttributeString("rel", externalLinkRel)
			}
		}
		return ast.WalkContinue, nil
	})
}

func isExternalDest(dest string) bool {
	dest = strings.TrimSpace(dest)
	if dest == "" || strings.HasPrefix(dest, "#") {
		return false
	}
	if strings.HasPrefix(dest, "//") {
		return true
	}
	u, err := url.Parse(dest)
	if err != nil {
		return false
	}
	return u.Scheme != "" || u.Host != ""
}

func (t *relativeLinkTransformer) rewriteDest(dest, base string) (string, bool) {
	dest = strings.TrimSpace(dest)
	if dest == "" || strings.HasPrefix(dest, "#") || base == "" {
		return "", false
	}

	u, err := url.Parse(dest)
	if err != nil {
		return "", false
	}
	if u.Scheme != "" || u.Host != "" || strings.HasPrefix(dest, "//") {
		return "", false
	}

	var resolved string
	if strings.HasPrefix(u.Path, "/") {
		resolved = strings.TrimPrefix(path.Clean(u.Path), "/")
	} else {
		resolved = strings.TrimPrefix(path.Clean("/"+path.Join(t.currentDir, u.Path)), "/")
	}

	out := base + "/" + escapePathSegments(resolved)
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		out += "#" + u.Fragment
	}
	return out, true
}

func escapePathSegments(p string) string {
	if p == "" {
		return ""
	}
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

type mermaidFenceRenderer struct {
	hasMermaid *bool
}

func (r *mermaidFenceRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, r.renderFencedCodeBlock)
}

func (r *mermaidFenceRenderer) renderFencedCodeBlock(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n := node.(*ast.FencedCodeBlock)
	lang := strings.ToLower(strings.TrimSpace(string(n.Language(source))))

	if lang == "mermaid" {
		if !entering {
			return ast.WalkContinue, nil
		}
		*r.hasMermaid = true
		_, _ = w.WriteString(`<div class="mermaid-block"><div class="mermaid">`)
		lines := n.Lines()
		for i := 0; i < lines.Len(); i++ {
			line := lines.At(i)
			_, _ = w.WriteString(html.EscapeString(string(line.Value(source))))
		}
		_, _ = w.WriteString(`</div></div>` + "\n")
		return ast.WalkSkipChildren, nil
	}

	// Default fenced code block rendering.
	if entering {
		_, _ = w.WriteString("<pre><code")
		if lang != "" {
			_, _ = w.WriteString(` class="language-` + html.EscapeString(lang) + `"`)
		}
		_, _ = w.WriteString(">")
		lines := n.Lines()
		for i := 0; i < lines.Len(); i++ {
			line := lines.At(i)
			_, _ = w.WriteString(html.EscapeString(string(line.Value(source))))
		}
		_, _ = w.WriteString("</code></pre>\n")
		return ast.WalkSkipChildren, nil
	}
	return ast.WalkContinue, nil
}
