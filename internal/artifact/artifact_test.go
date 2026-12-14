package artifact_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ohseeeye/dossier/internal/artifact"
	"github.com/ohseeeye/oci"
	"github.com/ohseeeye/oci/ocimem"
	"github.com/ohseeeye/oci/ociserver"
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

func startTestRegistry(t *testing.T) (string, *artifact.RegistryPool) {
	t.Helper()
	ociSrv, err := ociserver.New(ocimem.New(), nil)
	if err != nil {
		t.Fatalf("ociserver.New: %v", err)
	}
	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure:      true,
		NoCache:       true,
		BaseTransport: handlerTransport{h: ociSrv},
	})
	return "registry.test", pool
}

func TestPushPullSingleFileTagless(t *testing.T) {
	ctx := context.Background()
	host, pool := startTestRegistry(t)
	reg, err := pool.ForHost(host)
	if err != nil {
		t.Fatalf("ForHost: %v", err)
	}

	srcDir := t.TempDir()
	diagramPath := filepath.Join(srcDir, "flow.mmd")
	diagramBody := "graph TD\n  A[Agent] --> B[OCI Registry]\n"
	if err := os.WriteFile(diagramPath, []byte(diagramBody), 0o644); err != nil {
		t.Fatal(err)
	}

	// Push tagless (digest-only).
	ref, err := artifact.ParseRef(host + "/diagrams/flow")
	if err != nil {
		t.Fatal(err)
	}
	pushRes, err := artifact.Push(ctx, reg, diagramPath, ref, artifact.PushOptions{})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if pushRes.MediaType != artifact.MediaTypeMermaid {
		t.Fatalf("got media type %q, want %q", pushRes.MediaType, artifact.MediaTypeMermaid)
	}
	if pushRes.Digest == "" {
		t.Fatal("expected non-empty digest")
	}

	// Verify OCI 1.1 empty config + custom artifactType.
	digestRef, err := artifact.ParseRef(pushRes.DigestRef)
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, err := artifact.FetchManifest(ctx, reg, digestRef)
	if err != nil {
		t.Fatalf("FetchManifest: %v", err)
	}
	if manifest.ArtifactType != artifact.ArtifactType {
		t.Fatalf("got artifactType %q, want %q", manifest.ArtifactType, artifact.ArtifactType)
	}
	if manifest.Config == nil || manifest.Config.MediaType != artifact.MediaTypeEmptyConfig {
		t.Fatalf("unexpected config descriptor: %+v", manifest.Config)
	}

	// Pull by digest.
	outDir := t.TempDir()
	pullRes, err := artifact.Pull(ctx, reg, digestRef, outDir)
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if len(pullRes.Files) != 1 || pullRes.Files[0] != "flow.mmd" {
		t.Fatalf("unexpected pulled files: %v", pullRes.Files)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "flow.mmd"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != diagramBody {
		t.Fatalf("content mismatch: got %q, want %q", got, diagramBody)
	}
}

func TestPushPullDirectoryBundle(t *testing.T) {
	ctx := context.Background()
	host, pool := startTestRegistry(t)
	reg, err := pool.ForHost(host)
	if err != nil {
		t.Fatalf("ForHost: %v", err)
	}

	srcDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(srcDir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "index.md"), []byte("# Home\nSee [Guide](docs/guide.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "docs", "guide.md"), []byte("# Guide\nDetails here.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ref, err := artifact.ParseRef(host + "/docs/site:v1")
	if err != nil {
		t.Fatal(err)
	}
	pushRes, err := artifact.Push(ctx, reg, srcDir, ref, artifact.PushOptions{
		Entrypoint: "index.md",
	})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if pushRes.MediaType != oci.MediaTypeImageLayerGzip {
		t.Fatalf("got mediaType %q, want %q", pushRes.MediaType, oci.MediaTypeImageLayerGzip)
	}
	if pushRes.FileCount != 2 {
		t.Fatalf("got fileCount %d, want 2", pushRes.FileCount)
	}

	// Verify deterministic tar.gz blob digest on repeat push.
	manifest1, _, err := artifact.FetchManifest(ctx, reg, ref)
	if err != nil {
		t.Fatal(err)
	}
	ref2, err := artifact.ParseRef(host + "/docs/site:v2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := artifact.Push(ctx, reg, srcDir, ref2, artifact.PushOptions{Entrypoint: "index.md"}); err != nil {
		t.Fatalf("second Push: %v", err)
	}
	manifest2, _, err := artifact.FetchManifest(ctx, reg, ref2)
	if err != nil {
		t.Fatal(err)
	}
	if manifest1.Layers[0].Digest != manifest2.Layers[0].Digest {
		t.Fatalf("expected deterministic tar.gz layer digest, got %s vs %s", manifest1.Layers[0].Digest, manifest2.Layers[0].Digest)
	}

	outDir := t.TempDir()
	pullRes, err := artifact.Pull(ctx, reg, ref, outDir)
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if len(pullRes.Files) != 2 {
		t.Fatalf("expected 2 files, got %v", pullRes.Files)
	}

	got, err := os.ReadFile(filepath.Join(outDir, "docs", "guide.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "# Guide\nDetails here.\n" {
		t.Fatalf("unexpected guide content: %q", got)
	}
}

func TestParseRefDefaultsToDockerHub(t *testing.T) {
	tests := []struct {
		raw      string
		wantHost string
		wantRepo string
		wantTag  string
	}{
		{"jscarter3/dossier:mermaid", "docker.io", "jscarter3/dossier", "mermaid"},
		{"jscarter3/dossier", "docker.io", "jscarter3/dossier", ""},
		{"alpine:latest", "docker.io", "library/alpine", "latest"},
		{"docker.io/jscarter3/dossier:v1", "docker.io", "jscarter3/dossier", "v1"},
		{"index.docker.io/jscarter3/dossier:v1", "docker.io", "jscarter3/dossier", "v1"},
		{"ghcr.io/ohseeeye/dossier:v1", "ghcr.io", "ohseeeye/dossier", "v1"},
		{"localhost:5000/demo/site:v1", "localhost:5000", "demo/site", "v1"},
	}

	for _, tc := range tests {
		ref, err := artifact.ParseRef(tc.raw)
		if err != nil {
			t.Fatalf("ParseRef(%q): %v", tc.raw, err)
		}
		if ref.Host != tc.wantHost || ref.Repository != tc.wantRepo || ref.Tag != tc.wantTag {
			t.Errorf("ParseRef(%q) = %s/%s:%s, want %s/%s:%s",
				tc.raw, ref.Host, ref.Repository, ref.Tag, tc.wantHost, tc.wantRepo, tc.wantTag)
		}
	}

	// Custom default registry applies only when host is omitted.
	ref, err := artifact.ParseRefWithDefault("ohseeeye/docs:v1", "ghcr.io")
	if err != nil {
		t.Fatalf("ParseRefWithDefault: %v", err)
	}
	if ref.Host != "ghcr.io" || ref.Repository != "ohseeeye/docs" || ref.Tag != "v1" {
		t.Fatalf("got %s/%s:%s, want ghcr.io/ohseeeye/docs:v1", ref.Host, ref.Repository, ref.Tag)
	}

	// Explicit host overrides default registry.
	ref, err = artifact.ParseRefWithDefault("docker.io/jscarter3/dossier:v1", "ghcr.io")
	if err != nil {
		t.Fatalf("ParseRefWithDefault explicit: %v", err)
	}
	if ref.Host != "docker.io" || ref.Repository != "jscarter3/dossier" {
		t.Fatalf("got %s/%s, want docker.io/jscarter3/dossier", ref.Host, ref.Repository)
	}
}

func TestRegistryPoolLoadAuth(t *testing.T) {
	t.Run("valid docker hub config", func(t *testing.T) {
		t.Setenv("DOCKER_AUTH_CONFIG", `{"auths":{"https://index.docker.io/v1/":{"username":"alice","password":"tok"}}}`)
		pool := artifact.NewRegistryPool(artifact.ClientOptions{})
		st := pool.LoadAuth()
		if st.Err != nil {
			t.Fatalf("unexpected error: %v", st.Err)
		}
		if st.Source != "DOCKER_AUTH_CONFIG" || !st.DockerHubAuthed {
			t.Fatalf("unexpected auth status: %+v", st)
		}
	})

	t.Run("valid non-dockerhub config", func(t *testing.T) {
		t.Setenv("DOCKER_AUTH_CONFIG", `{"auths":{"ghcr.io":{"username":"alice","password":"tok"}}}`)
		pool := artifact.NewRegistryPool(artifact.ClientOptions{})
		st := pool.LoadAuth()
		if st.Err != nil {
			t.Fatalf("unexpected error: %v", st.Err)
		}
		if st.Source != "DOCKER_AUTH_CONFIG" || st.DockerHubAuthed {
			t.Fatalf("expected DockerHubAuthed=false, got %+v", st)
		}
	})

	t.Run("malformed DOCKER_AUTH_CONFIG surfaces error", func(t *testing.T) {
		t.Setenv("DOCKER_AUTH_CONFIG", `{not-valid-json`)
		pool := artifact.NewRegistryPool(artifact.ClientOptions{})
		st := pool.LoadAuth()
		if st.Err == nil {
			t.Fatalf("expected parse error for malformed DOCKER_AUTH_CONFIG, got %+v", st)
		}
	})
}

func TestFetchManifestDockerHubUsesOCISpecEndpoints(t *testing.T) {
	ctx := context.Background()
	ociSrv, err := ociserver.New(ocimem.New(), nil)
	if err != nil {
		t.Fatalf("ociserver.New: %v", err)
	}
	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure:      true,
		NoCache:       true,
		BaseTransport: handlerTransport{h: ociSrv},
	})
	reg, err := pool.ForHost("docker.io")
	if err != nil {
		t.Fatalf("ForHost: %v", err)
	}

	srcDir := t.TempDir()
	docPath := filepath.Join(srcDir, "note.md")
	if err := os.WriteFile(docPath, []byte("# Hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tagRef, err := artifact.ParseRef("ohseeeye/dossier:v1")
	if err != nil {
		t.Fatal(err)
	}
	pushRes, err := artifact.Push(ctx, reg, docPath, tagRef, artifact.PushOptions{})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}

	if _, desc, err := artifact.FetchManifest(ctx, reg, tagRef); err != nil {
		t.Fatalf("FetchManifest by tag: %v", err)
	} else if desc.Digest != pushRes.Digest {
		t.Fatalf("tag digest mismatch: got %s, want %s", desc.Digest, pushRes.Digest)
	}

	digestRef, err := artifact.ParseRef(pushRes.DigestRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, desc, err := artifact.FetchManifest(ctx, reg, digestRef); err != nil {
		t.Fatalf("FetchManifest by digest: %v", err)
	} else if desc.Digest != pushRes.Digest {
		t.Fatalf("digest mismatch: got %s, want %s", desc.Digest, pushRes.Digest)
	}
}
