package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ohseeeye/dossier/internal/artifact"
	"github.com/ohseeeye/dossier/internal/server"
	"github.com/ohseeeye/oci/pkg/ociref"
)

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		printUsage()
		return nil
	}

	switch args[0] {
	case "push":
		return runPush(args[1:])
	case "pull":
		return runPull(args[1:])
	case "preview":
		return runViewer("preview", args[1:])
	case "serve":
		return runViewer("serve", args[1:])
	case "version", "--version", "-v":
		fmt.Printf("dossier %s\n", version)
		return nil
	case "-h", "--help", "help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `dossier - share and render artifacts via OCI registries

Usage:
  dossier <command> [flags] [arguments]

Commands:
  push     Pack a file, directory, or stdin as an OCI 1.1 artifact and push it
  pull     Pull and extract an OCI artifact to a local directory
  preview  Start a local web viewer for a local path, OCI ref, or any ref URL
  serve    Run the HTTP viewer server (Cloud Run / $PORT and split-origin ready)
  version  Print the dossier CLI version

Supported content types (auto-rendered):
  Markdown (.md, multi-file with relative links & embedded Mermaid),
  Mermaid (.mmd/.mermaid), HTML (.html or directory with index.html),
  Images (PNG/JPEG/GIF/WebP/SVG/AVIF), Code & Diffs, and Directory Explorer.

Environment variables:
  DOSSIER_DEFAULT_REPO       Default repository when [ref] is omitted on push
                             (e.g. "youruser/dossier" or "ghcr.io/org/dossiers")
  DOSSIER_BASE_URL           Viewer base URL for printing shareable links
                             (e.g. "https://dossier.example.com")
  DOSSIER_UI_ORIGIN          Public UI origin for two-domain split-origin serve
  DOSSIER_RAW_ORIGIN         Dedicated raw content origin for split-origin serve
  DOSSIER_BLOCK_PRIVATE_IPS  Block private/loopback/metadata registry IPs (true/false)

Examples:
  dossier push ./report youruser/dossier:q4-report
  dossier push --json ./report                     # uses DOSSIER_DEFAULT_REPO
  cat diagram.mmd | dossier push - --name flow.mmd youruser/dossier:flow
  dossier pull youruser/dossier:q4-report ./out
  dossier preview --open ./report

Run "dossier <command> -h" for command-specific flags and examples.
`)
}

type pushJSONOutput struct {
	Reference    string `json:"reference"`
	Tag          string `json:"tag,omitempty"`
	Digest       string `json:"digest"`
	DigestRef    string `json:"digestRef"`
	URL          string `json:"url,omitempty"`
	DigestURL    string `json:"digestUrl,omitempty"`
	ArtifactType string `json:"artifactType"`
	MediaType    string `json:"mediaType"`
	Kind         string `json:"kind"`
	BlobSize     int64  `json:"blobSize"`
	FileCount    int    `json:"fileCount"`
}

func runPush(args []string) error {
	fs := flag.NewFlagSet("push", flag.ContinueOnError)
	entrypoint := fs.String("entrypoint", "", "explicit entrypoint path inside a directory bundle (e.g. docs/intro.md)")
	title := fs.String("title", "", "artifact title annotation")
	tagFlag := fs.String("tag", "", "override or specify tag (useful with DOSSIER_DEFAULT_REPO)")
	tagless := fs.Bool("tagless", false, "push tagless by digest only (omit auto-generated tag)")
	stdinName := fs.String("name", "", "filename when reading from stdin \"-\" (e.g. diagram.mmd or report.md)")
	baseURL := fs.String("base-url", os.Getenv("DOSSIER_BASE_URL"), "viewer base URL for share links (env DOSSIER_BASE_URL)")
	jsonOut := fs.Bool("json", false, "emit machine-readable JSON output")
	insecure := fs.Bool("insecure", false, "use plain HTTP for non-localhost registries")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `Usage: dossier push [flags] <path|-> [registry/repo[:tag]]

Pack a local file, directory (as deterministic tar.gz), or stdin ("-") into an
OCI 1.1 artifact (artifactType: %s) and push it to an OCI registry.

If [ref] is omitted, DOSSIER_DEFAULT_REPO is used and a unique tag is generated
unless --tag or --tagless is passed. If no registry host is given, docker.io is assumed.

Flags:
`, artifact.ArtifactType)
		fs.PrintDefaults()
		fmt.Fprintf(os.Stderr, `
Examples:
  dossier push ./docs youruser/dossier:design-v1
  dossier push --json ./docs
  dossier push --tag my-doc --json ./report.md
  cat arch.mmd | dossier push - --name arch.mmd youruser/dossier:arch
  dossier push ./diagram.mmd ghcr.io/youruser/diagrams   # tagless digest push
`)
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		fs.Usage()
		return errors.New("push requires <path|-> and an optional [ref] (or DOSSIER_DEFAULT_REPO)")
	}
	if *tagFlag != "" && *tagless {
		return errors.New("--tag and --tagless cannot be used together")
	}

	srcPath := fs.Arg(0)
	var cleanupStdin func()
	if srcPath == "-" {
		if strings.TrimSpace(*stdinName) == "" {
			return errors.New("pushing from stdin \"-\" requires --name (e.g. --name diagram.mmd)")
		}
		tmpPath, cleanup, err := writeStdinToTempFile(*stdinName, os.Stdin)
		if err != nil {
			return err
		}
		srcPath = tmpPath
		cleanupStdin = cleanup
		defer cleanupStdin()
	}

	usedDefaultRepo := false
	var refStr string
	if fs.NArg() == 2 {
		refStr = fs.Arg(1)
	} else {
		refStr = strings.TrimSpace(os.Getenv("DOSSIER_DEFAULT_REPO"))
		if refStr == "" {
			fs.Usage()
			return errors.New("no target reference given and DOSSIER_DEFAULT_REPO is not set")
		}
		usedDefaultRepo = true
	}

	ref, err := resolvePushRef(refStr, srcPath, *tagFlag, *tagless, usedDefaultRepo)
	if err != nil {
		return err
	}

	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure: *insecure,
		NoCache:  true,
	})
	reg, err := pool.ForHost(ref.Host)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := artifact.Push(ctx, reg, srcPath, ref, artifact.PushOptions{
		Entrypoint: *entrypoint,
		Title:      *title,
	})
	if err != nil {
		return err
	}

	shareURL, digestURL := buildShareURLs(*baseURL, ref, res.DigestRef)

	if *jsonOut {
		payload := pushJSONOutput{
			Reference:    ref.String(),
			Tag:          ref.Tag,
			Digest:       res.Digest.String(),
			DigestRef:    res.DigestRef,
			URL:          shareURL,
			DigestURL:    digestURL,
			ArtifactType: artifact.ArtifactType,
			MediaType:    res.MediaType,
			Kind:         res.Kind,
			BlobSize:     res.BlobSize,
			FileCount:    res.FileCount,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(payload)
	}

	if ref.Tag != "" {
		fmt.Printf("Pushed:    %s\n", ref)
	} else {
		fmt.Printf("Pushed:    (tagless)\n")
	}
	fmt.Printf("Digest:    %s\n", res.DigestRef)
	fmt.Printf("MediaType: %s (%d bytes, %d file(s))\n", res.MediaType, res.BlobSize, res.FileCount)
	if shareURL != "" {
		fmt.Printf("URL:       %s\n", shareURL)
	}
	if digestURL != "" && digestURL != shareURL {
		fmt.Printf("DigestURL: %s\n", digestURL)
	}
	if ref.Tag != "" {
		fmt.Printf("Preview:   dossier preview %s\n", shortRef(ref))
	} else {
		fmt.Printf("Preview:   dossier preview %s\n", res.DigestRef)
	}
	return nil
}

type pullJSONOutput struct {
	Reference    string   `json:"reference"`
	Digest       string   `json:"digest"`
	ArtifactType string   `json:"artifactType"`
	MediaType    string   `json:"mediaType"`
	OutputDir    string   `json:"outputDir"`
	Files        []string `json:"files"`
}

func runPull(args []string) error {
	fs := flag.NewFlagSet("pull", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "emit machine-readable JSON output")
	insecure := fs.Bool("insecure", false, "use plain HTTP for non-localhost registries")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `Usage: dossier pull [flags] <registry/repo[:tag|@digest]> [dest-dir]

Download and extract an OCI artifact into [dest-dir] (defaults to current directory).
If no registry host is given, docker.io is assumed.

Flags:
`)
		fs.PrintDefaults()
		fmt.Fprintf(os.Stderr, `
Examples:
  dossier pull youruser/dossier:design-v1 ./out
  dossier pull --json ghcr.io/youruser/docs@sha256:... ./out
`)
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		fs.Usage()
		return errors.New("pull requires <ref> and an optional [dest-dir]")
	}

	ref, err := artifact.ParseRef(fs.Arg(0))
	if err != nil {
		return err
	}
	destDir := "."
	if fs.NArg() == 2 {
		destDir = fs.Arg(1)
	}

	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure: *insecure,
		NoCache:  true,
	})
	reg, err := pool.ForHost(ref.Host)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := artifact.Pull(ctx, reg, ref, destDir)
	if err != nil {
		return err
	}

	if *jsonOut {
		payload := pullJSONOutput{
			Reference:    ref.String(),
			Digest:       res.Digest.String(),
			ArtifactType: res.ArtifactType,
			MediaType:    res.MediaType,
			OutputDir:    res.OutputDir,
			Files:        res.Files,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(payload)
	}

	fmt.Printf("Pulled:    %s (%s)\n", ref, res.Digest)
	fmt.Printf("Output:    %s\n", res.OutputDir)
	for _, f := range res.Files {
		fmt.Printf("  - %s\n", f)
	}
	return nil
}

func runViewer(cmdName string, args []string) error {
	defaultAddr := "127.0.0.1:8080"
	if cmdName == "serve" {
		if port := os.Getenv("PORT"); port != "" {
			defaultAddr = ":" + port
		}
	}

	fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	addr := fs.String("addr", defaultAddr, "address to listen on (serve honors $PORT)")
	uiOrigin := fs.String("ui-origin", os.Getenv("DOSSIER_UI_ORIGIN"), "public UI origin for split-origin mode (env DOSSIER_UI_ORIGIN)")
	rawOrigin := fs.String("raw-origin", os.Getenv("DOSSIER_RAW_ORIGIN"), "dedicated raw content origin for split-origin mode (env DOSSIER_RAW_ORIGIN)")
	blockPrivateIPs := fs.Bool("block-private-ips", envBool("DOSSIER_BLOCK_PRIVATE_IPS"), "block loopback, private, and link-local/metadata registry IPs (env DOSSIER_BLOCK_PRIVATE_IPS)")
	insecure := fs.Bool("insecure", false, "use plain HTTP for non-localhost registries")
	openBrowser := fs.Bool("open", false, "open the preview URL in the default browser")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `Usage: dossier %s [flags] [local-path | registry/repo[:tag|@digest]]

Start the HTTP viewer server. Given a local path, previews live files on reload.
Given an OCI reference, fetches and renders it. With no argument, serves any
/<registry>/<repo>[:tag|@digest] URL (defaulting hostless refs to docker.io).

Flags:
`, cmdName)
		fs.PrintDefaults()
		fmt.Fprintf(os.Stderr, `
Examples:
  dossier %s --open ./docs
  dossier %s --open youruser/dossier:design-v1
  dossier %s --addr 127.0.0.1:8080
`, cmdName, cmdName, cmdName)
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 1 {
		fs.Usage()
		return fmt.Errorf("%s accepts at most one target argument", cmdName)
	}

	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		Insecure:        *insecure,
		BlockPrivateIPs: *blockPrivateIPs,
	})

	cfg := server.Config{
		Pool:      pool,
		UIOrigin:  *uiOrigin,
		RawOrigin: *rawOrigin,
	}

	targetPath := "/"
	if fs.NArg() == 1 {
		target := fs.Arg(0)
		if _, err := os.Stat(target); err == nil {
			cfg.LocalPath = target
			targetPath = "/_local/"
		} else {
			ref, parseErr := artifact.ParseRef(target)
			if parseErr != nil || (ref.Tag == "" && ref.Digest == "") {
				return fmt.Errorf("target %q is neither an existing local path nor a valid OCI reference with a :tag or @digest", target)
			}
			cfg.DefaultRef = target
			targetPath = "/" + target
		}
	}

	handler, err := server.New(cfg)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen on %q: %w", *addr, err)
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	previewURL := fmt.Sprintf("http://%s%s", ln.Addr().String(), targetPath)
	if cfg.UIOrigin != "" {
		previewURL = cfg.UIOrigin + targetPath
	}
	fmt.Printf("dossier listening on http://%s\n", ln.Addr().String())
	if cfg.UIOrigin != "" {
		fmt.Printf("Split-origin mode: UI=%s Raw=%s\n", cfg.UIOrigin, cfg.RawOrigin)
	}
	if *blockPrivateIPs {
		fmt.Printf("SSRF protection enabled: blocking private, loopback, and link-local IPs\n")
	}
	fmt.Printf("Open: %s\n", previewURL)

	if *openBrowser {
		_ = launchBrowser(previewURL)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

func resolvePushRef(refStr, srcPath, tagFlag string, tagless, usedDefaultRepo bool) (ociref.Reference, error) {
	ref, err := artifact.ParseRef(refStr)
	if err != nil {
		return ociref.Reference{}, err
	}
	if ref.Digest != "" {
		return ociref.Reference{}, errors.New("push target must not include a @digest; omit :tag or pass --tagless to push by digest")
	}
	if tagless {
		ref.Tag = ""
		return ref, nil
	}
	if tagFlag != "" {
		if !ociref.IsValidTag(tagFlag) {
			return ociref.Reference{}, fmt.Errorf("invalid tag %q", tagFlag)
		}
		ref.Tag = tagFlag
		return ref, nil
	}
	if usedDefaultRepo && ref.Tag == "" {
		ref.Tag = generateAutoTag(srcPath)
	}
	return ref, nil
}

func generateAutoTag(srcPath string) string {
	base := filepath.Base(filepath.Clean(srcPath))
	if ext := filepath.Ext(base); ext != "" && ext != base {
		base = strings.TrimSuffix(base, ext)
	}
	var b strings.Builder
	for _, r := range strings.ToLower(base) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.' || r == ' ':
			if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
				b.WriteByte('-')
			}
		}
		if b.Len() >= 32 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "artifact"
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return slug + "-" + hex.EncodeToString(rnd[:])
}

func buildShareURLs(baseURL string, ref ociref.Reference, digestRef string) (shareURL, digestURL string) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return "", ""
	}
	shortDigest := strings.TrimPrefix(digestRef, "docker.io/")
	digestURL = base + "/" + shortDigest
	if ref.Tag != "" {
		shareURL = base + "/" + shortRef(ref)
	} else {
		shareURL = digestURL
	}
	return shareURL, digestURL
}

func shortRef(ref ociref.Reference) string {
	s := ref.String()
	if ref.Host == "docker.io" && !strings.HasPrefix(ref.Repository, "library/") {
		return strings.TrimPrefix(s, "docker.io/")
	}
	return s
}

func writeStdinToTempFile(name string, r io.Reader) (string, func(), error) {
	cleanName := filepath.Base(strings.TrimSpace(name))
	if cleanName == "" || cleanName == "." || cleanName == string(filepath.Separator) {
		return "", nil, fmt.Errorf("invalid --name %q", name)
	}
	dir, err := os.MkdirTemp("", "dossier-stdin-*")
	if err != nil {
		return "", nil, fmt.Errorf("create temp dir for stdin: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	target := filepath.Join(dir, cleanName)
	f, err := os.Create(target)
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("create temp file for stdin: %w", err)
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, fmt.Errorf("read stdin: %w", err)
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return target, cleanup, nil
}

func envBool(key string) bool {
	v, err := strconv.ParseBool(os.Getenv(key))
	return err == nil && v
}

func launchBrowser(u string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", u).Start()
	case "linux":
		return exec.Command("xdg-open", u).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	default:
		return nil
	}
}
