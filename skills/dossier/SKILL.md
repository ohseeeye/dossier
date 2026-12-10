---
name: dossier
description: Publish, share, and pull rich artifacts (Markdown docs, Mermaid diagrams, interactive HTML bundles, images, and code) via any OCI-compatible registry using the dossier CLI. Use whenever the user asks to share a report, diagram, presentation, web page, or generated deliverable as a link or OCI artifact.
---

# Sharing Artifacts with `dossier`

`dossier` packages local files or directories into standard OCI 1.1 artifacts (`application/vnd.dossier.artifact.v1`, empty config, single raw file or deterministic `tar.gz` layer) and pushes them to any OCI registry (Docker Hub, GHCR, GAR, ECR, Zot, etc.) so they can be rendered as web pages or pulled by any user or agent.

## 1. Check Installation & Defaults

First verify `dossier` is available on `PATH`:

```bash
which dossier || go install github.com/ohseeeye/dossier/cmd/dossier@latest
```

Check whether the user has defaults configured:

```bash
dossier config show --json
```

`dossier` reads defaults from CLI flags > environment variables (`DOSSIER_DEFAULT_REPO`, `DOSSIER_DEFAULT_REGISTRY`, `DOSSIER_BASE_URL`) > `~/.config/dossier/config.json` > built-in defaults (`default-registry: docker.io`, `base-url: https://dossier.ohseeeye.com`):
- When `defaultRepo` is set, you can omit `[ref]` on `dossier push` and a unique tag is generated automatically (or pass `--tag <name>`).
- `dossier push --json` always returns `url` and `digestUrl` using `baseUrl` (defaulting to `https://dossier.ohseeeye.com`).

If `defaultRepo` is empty and the user did not specify a target repository, ask the user which registry/repository to push to (and suggest `dossier config set default-repo <repo>` so future pushes are one-shot).

## 2. Structure Artifacts for Clean Rendering

Before pushing, follow these rules so the artifact renders reliably in `dossier`:

- **Use relative paths everywhere:**
  - Markdown images: `![Diagram](./images/arch.png)`
  - Multi-page Markdown links: `[Next Page](./details.md)`
  - HTML assets: `<link rel="stylesheet" href="style.css">`, `<script src="app.js">`, `<img src="images/hero.jpg">`
  - **Never** use root-relative paths like `/style.css` or `/images/hero.jpg` — artifacts are served under a per-reference `/_raw/<ref>/-/` path prefix.
- **Entrypoints:**
  - Single files (`.md`, `.mmd`, `.html`, images, code) render directly.
  - Directories auto-select `index.html` → `index.md` → `README.md` → first root document. Pass `--entrypoint path/to/file` to override.
- **HTML Sandbox Constraints:**
  - HTML bundles run inside a sandboxed `<iframe>` with a strict per-artifact `Content-Security-Policy` (opaque `null` origin, no external network `fetch()`, no `localStorage`, no external CDN scripts).
  - Keep all CSS, JS, and assets **self-contained inside the pushed directory**.
- **Mermaid Diagrams:**
  - Standalone `.mmd` / `.mermaid` files render full-screen with zoom/pan controls.
  - Fenced ```` ```mermaid ```` blocks inside Markdown render automatically.

## 3. Push & Return the Link

Prefer `--json` so you get exact, machine-readable references and URLs:

```bash
# Push a directory bundle using DOSSIER_DEFAULT_REPO (auto-generates a unique tag)
dossier push --json --title "Architecture Review" ./report

# Push to an explicit repository and tag
dossier push --json ./report myuser/dossier:arch-review

# Push a single file directly from stdin without creating temp files
cat <<'EOF' | dossier push --json - --name flow.mmd myuser/dossier:flow
flowchart LR
  Agent --> Registry --> Viewer
EOF

# Push tagless (immutable digest-only; works on registries that allow untagged manifests)
dossier push --json --tagless ./diagram.mmd ghcr.io/myorg/diagrams
```

Parse the JSON output (`url`, `digestUrl`, `reference`, `digestRef`):
- If `url` is present, give the user the clickable `url` (and optionally the immutable `digestUrl`).
- Always include the pull command (`dossier pull <reference>`) or `dossier preview <reference>` if no `DOSSIER_BASE_URL` is configured.

## 4. Pull or Preview Locally

```bash
# Pull an artifact into a local folder
dossier pull --json myuser/dossier:arch-review ./out

# Preview a local directory or remote reference in the browser
dossier preview --open ./report
dossier preview --open myuser/dossier:arch-review
```
