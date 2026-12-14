<p align="center">
  <img src="./assets/logo.svg" alt="dossier logo" width="96" height="96">
</p>

<h1 align="center">dossier</h1>

<p align="center">
  <strong>An open-source, AI-provider-agnostic way to push, pull, and render shareable artifacts via any OCI-compatible registry.</strong>
</p>

<p align="center">
  Built in Go on top of <a href="https://github.com/ohseeeye/oci"><code>github.com/ohseeeye/oci</code></a> · Live viewer at <a href="https://dossier.ohseeeye.com"><code>dossier.ohseeeye.com</code></a>
</p>

---

## Why Dossier?

AI agents and coding assistants are increasingly producing rich, multi-file artifacts — architecture docs, Mermaid diagrams, interactive HTML reports, data summaries, and visual explainers. Today, sharing those outputs usually means either getting locked into a single AI vendor's hosted "canvas/artifact" link, pasting broken Markdown into chat, or standing up yet another bespoke file-hosting service.

**`dossier`** takes a different approach by treating **OCI registries** as the universal storage layer for shareable artifacts:

- **AI-provider agnostic:** Wire `dossier push` into any agent, CLI workflow, CI job, or human terminal. Whether an artifact came from Gemini, Claude, Codex, a local script, or your own editor, it publishes and renders the exact same way.
- **Reuse existing storage and access controls:** Organizations already run and govern OCI registries (Docker Hub, GitHub Container Registry, Google Artifact Registry, Amazon ECR, Harbor, Zot, or air-gapped mirrors). Instead of introducing a new SaaS storage tier and permission model, `dossier` reuses your existing registries, `~/.docker/config.json` credential stores, retention policies, and private network boundaries.
- **You own the formats (zero lock-in):** Every artifact is a plain, standards-compliant **OCI 1.1 image manifest** with an empty config and a single standard content blob — either the raw file itself (for single-file pushes) or a deterministic `application/vnd.oci.image.layer.v1.tar+gzip` archive (for directories). You can pull and inspect artifacts with `dossier pull`, `oras`, `crane`, `ociui`, or any other OCI-compatible tool, and you can self-host your own viewer anywhere.
- **Immutable & unlisted sharing by digest:** Every push produces a content-addressed `@sha256:...` digest reference. Share a digest permalink to guarantee recipients see the exact bytes you published — or push tagless (on registries that allow untagged manifests) for lightweight capability-style sharing.

---

## Artifact Format (OCI 1.1)

`dossier` uses pure OCI 1.1 image manifests with no proprietary config blob:

- **`mediaType`:** `application/vnd.oci.image.manifest.v1+json`
- **`artifactType`:** `application/vnd.dossier.artifact.v1`
- **`config`:** `application/vnd.oci.empty.v1+json` (`{}`)
- **`layers`:** a single content blob:
  - **Single file:** stored as a raw blob with its detected media type (e.g. `text/markdown`, `text/vnd.mermaid`, `text/html`, `image/svg+xml`, `image/png`) and `org.opencontainers.image.title` set to the filename.
  - **Directory bundle:** packed into a deterministic `application/vnd.oci.image.layer.v1.tar+gzip` archive preserving relative paths. *(The viewer and `pull` command also support reading `.tar` and `.zip` single-blob artifacts, using HTTP Range requests for selective `.zip` reads.)*
- **Annotations:**
  - `org.opencontainers.image.title` — human-friendly artifact title / filename
  - `org.opencontainers.image.created` — RFC 3339 push timestamp
  - `dev.dossier.kind` — `file` or `bundle`
  - `dev.dossier.entrypoint` — optional explicit entrypoint path inside a bundle

---

## Built-In Renderers

When serving an artifact (via `dossier preview` or `dossier serve`), `dossier` automatically picks the right renderer:

- **Markdown (`.md`):** Server-side GFM via `goldmark` with automatic relative link rewriting between `.md` pages and sibling images, inline ```` ```mermaid ```` diagram rendering, and a file-tree sidebar for multi-file bundles. Entrypoint auto-detection checks `dev.dossier.entrypoint` → `index.html` → `index.md` → `README.md` → first root document → directory explorer.
- **Mermaid (`.mmd` / `.mermaid`):** Full-width SVG canvas with Mermaid ESM, dark/light theme matching, interactive zoom (`−` / `100%` / `Fit` / `+`), click-drag panning, and a source toggle.
- **HTML (`.html` / `index.html` bundles):** Rendered inside a sandboxed `<iframe>` (`allow-scripts allow-forms allow-popups`, no `allow-same-origin`) with relative CSS/JS/image asset serving from `/_raw/`.
- **Images (PNG, JPEG, GIF, WebP, SVG, AVIF):** Centered viewer with a transparency checkerboard backdrop and sandboxed raw SVG delivery.
- **Code, Diffs & Directory Explorer:** Line-numbered code and `.diff`/`.patch` viewer, copy button, and browsable file listing (`?view=files`).

---

## Security Model

Because a hosted `dossier` server renders untrusted user- and agent-supplied content, defense-in-depth is built in:

- **Strict `artifactType` validation:** Manifests without `artifactType: application/vnd.dossier.artifact.v1` (such as regular container images or image indexes) are rejected with `415 Unsupported Media Type` before any layer blobs are downloaded.
- **HTTP `CSP: sandbox` + path-scoped CSP on `/_raw/`:** Even direct top-level navigation to `/_raw/` is forced into an opaque origin (`null`), with `script-src` / `connect-src` / `img-src` scoped strictly to that artifact's `/_raw/<ref>/-/` prefix. Non-HTML raw assets (including SVGs) have scripts completely disabled.
- **Optional two-domain split-origin isolation:** Set `DOSSIER_UI_ORIGIN` and `DOSSIER_RAW_ORIGIN` to serve the UI and `/_raw/` from two distinct custom domains mapped to the same Cloud Run service for full browser cross-site process isolation — with no wildcard certificates or load balancer required.
- **SSRF protection (`DOSSIER_BLOCK_PRIVATE_IPS=true`):** Enabled by default in the container image; validates resolved socket IPs post-DNS in `net.Dialer.Control` to block loopback, RFC1918 private ranges, CGNAT, and cloud metadata (`169.254.169.254`) on both initial requests and registry redirects.

---

## How to Use (Humans & AI Agents)

### 1. Install the CLI

**Option A — Prebuilt binaries (macOS, Linux, Windows):**

Download the archive for your OS/architecture from [GitHub Releases](https://github.com/ohseeeye/dossier/releases/latest) (each release archive includes the `dossier` binary and `skills/dossier/SKILL.md`), extract it, and place `dossier` on your `PATH`.

**Option B — Install with Go:**

```bash
go install github.com/ohseeeye/dossier/cmd/dossier@latest
```

**Option C — Build from source:**

```bash
git clone https://github.com/ohseeeye/dossier.git
cd dossier
go build -o ./dossier ./cmd/dossier
```

Verify the install:

```bash
dossier version
dossier --help
```

*(Server container images are also published on tagged releases to `ghcr.io/ohseeeye/dossier:latest`.)*

### 2. Configure defaults (`~/.config/dossier/config.json` & ENV)

`dossier` supports both a persistent JSON config file and environment variables, using this precedence:

```text
CLI flags  >  Environment variables  >  ~/.config/dossier/config.json  >  Built-in defaults
```

Config file location: `$DOSSIER_CONFIG`, otherwise `$XDG_CONFIG_HOME/dossier/config.json`, otherwise `~/.config/dossier/config.json`.

| Config Key | JSON Field | Env Var Override | Default | Purpose |
| --- | --- | --- | --- | --- |
| `default-repo` | `default_repo` | `DOSSIER_DEFAULT_REPO` | *(unset)* | Target repo used when `[ref]` is omitted on `dossier push` |
| `default-registry` | `default_registry` | `DOSSIER_DEFAULT_REGISTRY` | `docker.io` | Registry prepended when a reference omits a host |
| `base-url` | `base_url` | `DOSSIER_BASE_URL` | `https://dossier.ohseeeye.com` | Viewer base URL printed after `dossier push` |

Manage the config file with `dossier config`:

```bash
dossier config set default-repo youruser/dossier          # omit [ref] on push
dossier config set default-registry ghcr.io               # optional (default: docker.io)
dossier config set base-url https://dossier.ohseeeye.com  # optional (already the default)
dossier config show                                       # inspect effective values & sources
dossier config unset default-registry                     # revert a key back to default
```

Example `~/.config/dossier/config.json`:

```json
{
  "default_repo": "youruser/dossier",
  "default_registry": "docker.io",
  "base_url": "https://dossier.ohseeeye.com"
}
```

> Using `~/.config/dossier/config.json` is especially helpful for AI agents launched from IDEs or desktop apps that don't always inherit `~/.zshrc` exports.

### 3. Push a file, directory, or stdin

```bash
# Push a directory using default-repo (auto-generates a unique tag + prints shareable URL)
dossier push ./examples/corn-markdown

# Push using default-repo with an explicit tag or JSON output (great for AI agents)
dossier push --tag corn-md ./examples/corn-markdown
dossier push --json ./examples/corn-markdown

# Push to an explicit repository and tag (packed as deterministic tar.gz)
dossier push ./examples/corn-markdown youruser/dossier:corn-md

# Pipe a quick Mermaid diagram or Markdown note straight from stdin
cat ./examples/mermaid/flow.mmd | dossier push --json - --name flow.mmd

# Push tagless (digest-only, on registries that allow untagged manifests)
dossier push --tagless ./examples/mermaid/flow.mmd ghcr.io/youruser/diagrams

# Override the default entrypoint for a directory bundle
dossier push --entrypoint guide/intro.md ./docs ghcr.io/youruser/docs:latest
```

`dossier push` prints the clickable viewer URL first so you can copy and share it right away:

```text
https://dossier.ohseeeye.com/youruser/dossier:corn-md

Pushed:    docker.io/youruser/dossier:corn-md
Digest:    docker.io/youruser/dossier@sha256:...
DigestURL: https://dossier.ohseeeye.com/youruser/dossier@sha256:...
MediaType: application/vnd.oci.image.layer.v1.tar+gzip (1260207 bytes, 6 file(s))
Preview:   dossier preview youruser/dossier:corn-md
```

With `--json`, `push` outputs structured fields (`reference`, `digest`, `digestRef`, `url`, `digestUrl`, `mediaType`, `fileCount`) so AI agents and scripts can capture links without parsing prose.

### 4. Pull an artifact

```bash
dossier pull youruser/dossier:corn-md ./out
dossier pull --json ghcr.io/youruser/diagrams@sha256:... ./out
```

### 5. Preview or serve locally

```bash
# Preview a local file or directory (reloads live on browser refresh)
./dossier preview --open ./examples/corn-markdown

# Preview or serve a remote OCI artifact
./dossier preview --open youruser/dossier:corn-md
./dossier serve --open youruser/dossier:corn-html

# Start the viewer server and open any /<registry>/<repo>[:tag|@digest] URL
./dossier serve --addr 127.0.0.1:8080
```

### 6. Give AI Agents the `dossier` Skill

This repository includes a portable Agent Skill at [`skills/dossier/SKILL.md`](./skills/dossier/SKILL.md) following the open Agent Skills format (supported by Antigravity, Claude Code, Codex, Cursor, Gemini CLI, and others).

Copy or symlink `skills/dossier/` into your agent's skills directory — for example:

```bash
# Antigravity / Gemini CLI / Claude Code / Codex (pick your agent's skills root)
cp -r ./skills/dossier ~/.gemini/antigravity/skills/dossier
# or ~/.claude/skills/dossier
# or ~/.agents/skills/dossier
```

Once installed (along with `DOSSIER_DEFAULT_REPO` and `DOSSIER_BASE_URL`), you can simply ask any agent: *"Write up an architecture summary with a Mermaid diagram and push it as a dossier"* — and it will structure relative links properly, run `dossier push --json`, and hand you back a live shareable link.

---

## Deploying to Cloud Run

`Taskfile.yml` loads `IMAGE` from a gitignored `.env` file (or CLI override) and includes tasks for linting, testing, building, and cross-compiling `linux/amd64` container images for Cloud Run:

```bash
# Optional: create a local gitignored .env
echo 'IMAGE=us-central1-docker.pkg.dev/<proj>/<repo>/dossier' > .env

task check          # go vet + gofmt + go test -race
task build          # build local ./dossier binary
task docker:push    # build & push linux/amd64 image using IMAGE from .env
```

### Single-Domain Mode (Default)
Leave `DOSSIER_UI_ORIGIN` and `DOSSIER_RAW_ORIGIN` unset. The container binds `:$PORT` (`8080`), enables `DOSSIER_BLOCK_PRIVATE_IPS=true`, and serves hardened single-domain views with HTTP `CSP: sandbox`.

You can also deploy the single-domain server in one click with [ZopDay](https://zop.dev/zopday/app/deploy?repo=https://github.com/ohseeeye/dossier&name=dossier&port=8080&utm_source=github&utm_medium=one_click&utm_content=dossier), to managed ZopCloud or to your own AWS or GCP account. ZopDay builds the `Dockerfile` from this repository; leave `DOSSIER_UI_ORIGIN`, `DOSSIER_RAW_ORIGIN` and `DOCKER_AUTH_CONFIG` unset, as above.

### Two-Domain Split-Origin Mode (Recommended for Public Hosting)
Map two static custom domains to the same Cloud Run service (e.g. `dossier.example.com` for the UI and `dossier-content.net` for `/_raw/`) and set:

```bash
gcloud run services update dossier \
  --region us-central1 \
  --set-env-vars DOSSIER_UI_ORIGIN=https://dossier.example.com,DOSSIER_RAW_ORIGIN=https://dossier-content.net
```

You can also test split-origin mode locally with zero DNS config using `*.localhost`:

```bash
./dossier serve \
  --addr 127.0.0.1:8080 \
  --ui-origin http://ui.localhost:8080 \
  --raw-origin http://raw.localhost:8080 \
  ./examples/corn-html
```

---

## URL Structure

- `/` — landing page & OCI reference opener
- `/<ref>` — resolves the artifact entrypoint and redirects to `/<ref>/-/<entrypoint>` (`<ref>` may omit `docker.io/` for Docker Hub)
- `/<ref>/-/<path>` — renders a specific file in the viewer (`?view=files` opens the file listing)
- `/_raw/<ref>/-/<path>` — serves raw file bytes (used for images and HTML iframe assets)
- `/_local/<path>` — previews the local target passed to `dossier preview` or `dossier serve`
- `/_healthz` — health check endpoint (`200 OK`)
