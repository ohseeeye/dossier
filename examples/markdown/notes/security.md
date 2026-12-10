# Security Notes

[← Back to Home](../index.md) · [← Architecture](../architecture.md)

## Rendering Untrusted Artifacts

1. **Markdown**: Rendered server-side with `goldmark` in safe mode (raw HTML/scripts omitted).
2. **HTML Bundles**: Rendered inside `<iframe sandbox="allow-scripts allow-forms allow-popups">` (no `allow-same-origin`), isolating artifact JavaScript into an opaque origin.
3. **Raw SVGs**: Served from `/_raw/` with `Content-Security-Policy: sandbox` and `X-Content-Type-Options: nosniff`.
4. **Digest Permalinks**: Referencing an artifact by `@sha256:...` guarantees immutable, content-addressed delivery and enables aggressive `Cache-Control: immutable` caching.
