# Dossier Demo Docs

![Dossier OCI Badge](./assets/badge.svg)

Welcome to a **multi-file Markdown bundle** stored as a single OCI 1.1 `tar.gz` artifact in Docker Hub and rendered on the fly.

## Explore Pages

- [Architecture & Packaging](./architecture.md) — how single blobs & standard OCI `tar.gz` layers work
- [Security Notes](./notes/security.md) — sandboxing, CSP, and digest-only sharing

## Supported Artifact Types

| Content Type | Packaging | Renderer |
| --- | --- | --- |
| Markdown (`.md`) | Single blob or `.tar.gz` bundle | Server-side `goldmark` + relative links + file sidebar |
| Mermaid (`.mmd`) | Single blob or fenced block | Lightweight HTML wrapper + Mermaid ESM |
| HTML (`index.html`) | Single blob or `.tar.gz` bundle | Sandboxed `<iframe>` + relative `/_raw/` assets |
| Images (`.png`, `.svg`, ...) | Single blob or inside bundle | Centered checkerboard viewer |

## Request Lifecycle

```mermaid
sequenceDiagram
    participant U as Browser
    participant S as dossier
    participant R as OCI Registry
    U->>S: GET /jscarter3/dossier:markdown
    S->>R: Fetch OCI 1.1 Manifest
    S->>R: Fetch standard tar.gz layer (cached)
    S-->>U: 302 Redirect -> /.../index.md
    U->>S: GET /.../-/index.md
    S-->>U: Rendered HTML + rewritten relative links
```

## Checklist

- [x] OCI 1.1 empty config (`application/vnd.oci.empty.v1+json`)
- [x] Custom `artifactType` (`application/vnd.dossier.artifact.v1`)
- [x] Standard OCI `tar.gz` layers (with `.zip` read compatibility)
- [x] Relative links between Markdown pages & sibling assets
