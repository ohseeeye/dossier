package artifact

import (
	"fmt"
	"mime"
	"path/filepath"
	"strings"

	"github.com/ohseeeye/oci"
	"github.com/ohseeeye/oci/pkg/dockerhub"
	"github.com/ohseeeye/oci/pkg/ocidigest"
	"github.com/ohseeeye/oci/pkg/ociref"
)

const (
	// ArtifactType is the OCI 1.1 artifactType for dossier artifacts.
	ArtifactType = "application/vnd.dossier.artifact.v1"

	// MediaTypeEmptyConfig is the OCI 1.1 empty JSON config media type.
	MediaTypeEmptyConfig = "application/vnd.oci.empty.v1+json"

	// MediaTypeZip is the media type for multi-file directory bundles.
	MediaTypeZip = "application/zip"

	// MediaTypeMermaid is the media type for standalone Mermaid diagrams.
	MediaTypeMermaid = "text/vnd.mermaid"

	// Standard OCI and dossier manifest/layer annotations.
	AnnotationTitle      = "org.opencontainers.image.title"
	AnnotationCreated    = "org.opencontainers.image.created"
	AnnotationEntrypoint = "dev.dossier.entrypoint"
	AnnotationKind       = "dev.dossier.kind"

	KindFile   = "file"
	KindBundle = "bundle"
)

// EmptyConfigBytes is the canonical OCI 1.1 empty JSON config payload.
var EmptyConfigBytes = []byte("{}")

// EmptyConfigDescriptor returns the OCI 1.1 empty config descriptor.
func EmptyConfigDescriptor() oci.Descriptor {
	return oci.Descriptor{
		MediaType: MediaTypeEmptyConfig,
		Digest:    ocidigest.FromBytes(EmptyConfigBytes),
		Size:      int64(len(EmptyConfigBytes)),
		Data:      EmptyConfigBytes,
	}
}

// ParseRef parses an OCI reference ([HOST[:PORT]/]REPO[:TAG][@DIGEST]).
// When no registry host is provided, it defaults to docker.io using Docker-style
// host inference (via ociref.ParseRelativeDocker).
func ParseRef(raw string) (ociref.Reference, error) {
	return ParseRefWithDefault(raw, "")
}

// ParseRefWithDefault parses an OCI reference, applying defaultRegistry when raw
// does not explicitly include a registry host. If defaultRegistry is empty or a
// Docker Hub alias, Docker-style host inference (docker.io) is used.
func ParseRefWithDefault(raw, defaultRegistry string) (ociref.Reference, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ociref.Reference{}, fmt.Errorf("parse reference %q: empty reference", raw)
	}
	// If the reference already includes an explicit registry host, preserve it
	// (normalizing Docker Hub host aliases via ParseRelativeDocker).
	if _, err := ociref.Parse(trimmed); err == nil {
		ref, err := ociref.ParseRelativeDocker(trimmed)
		if err != nil {
			return ociref.Reference{}, fmt.Errorf("parse reference %q: %w", raw, err)
		}
		return ref, nil
	}

	defReg := strings.TrimRight(strings.TrimSpace(defaultRegistry), "/")
	if defReg != "" && !dockerhub.IsHost(defReg) {
		combined := defReg + "/" + strings.TrimLeft(trimmed, "/")
		ref, err := ociref.Parse(combined)
		if err != nil {
			return ociref.Reference{}, fmt.Errorf("parse reference %q with default registry %q: %w", raw, defReg, err)
		}
		return ref, nil
	}

	ref, err := ociref.ParseRelativeDocker(trimmed)
	if err != nil {
		return ociref.Reference{}, fmt.Errorf("parse reference %q: %w", raw, err)
	}
	return ref, nil
}

// FormatDigestRef formats a host/repo@digest reference string.
func FormatDigestRef(ref ociref.Reference, digest oci.Digest) string {
	return fmt.Sprintf("%s/%s@%s", ref.Host, ref.Repository, digest)
}

// MediaTypeForFilename returns a clean, parameter-free OCI-compatible media type
// based on the file extension.
func MediaTypeForFilename(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".md", ".markdown":
		return "text/markdown"
	case ".mmd", ".mermaid":
		return MediaTypeMermaid
	case ".html", ".htm":
		return "text/html"
	case ".css":
		return "text/css"
	case ".js", ".mjs":
		return "text/javascript"
	case ".json":
		return "application/json"
	case ".yaml", ".yml":
		return "application/yaml"
	case ".xml":
		return "application/xml"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".avif":
		return "image/avif"
	case ".ico":
		return "image/x-icon"
	case ".pdf":
		return "application/pdf"
	case ".txt", ".log", ".diff", ".patch", ".csv", ".tsv":
		return "text/plain"
	case ".zip":
		return MediaTypeZip
	case ".tar":
		return oci.MediaTypeImageLayer
	case ".gz", ".tgz":
		if strings.HasSuffix(strings.ToLower(name), ".tar.gz") || ext == ".tgz" {
			return oci.MediaTypeImageLayerGzip
		}
		return "application/gzip"
	}

	if mt := mime.TypeByExtension(ext); mt != "" {
		if idx := strings.IndexByte(mt, ';'); idx >= 0 {
			mt = strings.TrimSpace(mt[:idx])
		}
		if mt != "" {
			return mt
		}
	}
	return "application/octet-stream"
}

// IsZipMediaType reports whether the media type represents a zip archive.
func IsZipMediaType(mt string) bool {
	mt = baseMediaType(mt)
	return mt == MediaTypeZip || mt == "application/x-zip-compressed" || strings.HasSuffix(mt, "+zip")
}

// IsTarMediaType reports whether the media type represents an uncompressed tar archive.
func IsTarMediaType(mt string) bool {
	mt = baseMediaType(mt)
	return mt == oci.MediaTypeImageLayer ||
		mt == oci.MediaTypeDockerLayer ||
		mt == "application/x-tar" ||
		strings.HasSuffix(mt, ".tar")
}

// IsTarGzipMediaType reports whether the media type represents a gzip-compressed tar archive.
func IsTarGzipMediaType(mt string) bool {
	mt = baseMediaType(mt)
	return mt == oci.MediaTypeImageLayerGzip ||
		mt == oci.MediaTypeDockerLayerGzip ||
		strings.HasSuffix(mt, ".tar+gzip") ||
		strings.HasSuffix(mt, ".tar.gzip") ||
		mt == "application/gzip"
}

func baseMediaType(mt string) string {
	if idx := strings.IndexByte(mt, ';'); idx >= 0 {
		mt = mt[:idx]
	}
	return strings.ToLower(strings.TrimSpace(mt))
}
