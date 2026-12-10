# Architecture & Packaging

[← Back to Home](./index.md) · [Security Notes →](./notes/security.md)

## Single-Blob OCI 1.1 Layout

Every `dossier` artifact uses an **OCI 1.1 image manifest** with:

- `artifactType`: `application/vnd.dossier.artifact.v1`
- `config`: `application/vnd.oci.empty.v1+json` (`{}`)
- `layers`: **1 single blob**
  - Single file push → raw file blob with its native media type (`text/markdown`, `text/vnd.mermaid`, `image/svg+xml`, etc.) and `org.opencontainers.image.title` set to the filename.
  - Directory push → deterministic `application/vnd.oci.image.layer.v1.tar+gzip` archive preserving relative paths.

## Why `tar.gz` for Multi-File Bundles?

Using the standard OCI `tar+gzip` layer media type means every `dossier` bundle is natively understood by the broader OCI ecosystem (`ociui`, `crane`, `oras`, Docker Hub, GHCR, GAR) while preserving deterministic digests across repeat pushes. The viewer also supports reading `.zip` bundles over HTTP Range requests (`GetBlobRange`) for backward compatibility.
