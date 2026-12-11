package artifact

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/ohseeeye/oci"
	"github.com/ohseeeye/oci/ociclient"
	"github.com/ohseeeye/oci/ocimem"
	"github.com/ohseeeye/oci/ocimiddleware"
	"github.com/ohseeeye/oci/pkg/dockerhub"
	"github.com/ohseeeye/oci/pkg/ociauth"
)

// ClientOptions configures registry client creation.
type ClientOptions struct {
	// Insecure forces plain HTTP for all registries.
	// When BlockPrivateIPs is false, loopback hosts (localhost, 127.0.0.1, ::1)
	// use HTTP automatically.
	Insecure bool

	// BlockPrivateIPs enables SSRF protection by blocking loopback, private
	// (RFC1918), link-local (including cloud metadata 169.254.169.254), and
	// internal (.internal/.local/.localhost) registry endpoints and redirects.
	BlockPrivateIPs bool

	// NoCache disables the in-memory pull-through cache wrapper.
	NoCache bool

	// AuthConfig overrides the loaded Docker credential config.
	// When nil, ociauth.Load(nil) is used automatically.
	AuthConfig ociauth.Config

	// BaseTransport overrides the underlying HTTP RoundTripper.
	BaseTransport http.RoundTripper

	// UserAgent overrides the User-Agent header sent to registries.
	UserAgent string

	// CustomRegistry, when non-nil, overrides client creation for a given host.
	// Primarily useful for tests or embedded registries.
	CustomRegistry func(host string) (oci.Registry, error)
}

// AuthStatus describes how registry authentication was initialized without
// exposing any credential values.
type AuthStatus struct {
	Source          string // e.g. "DOCKER_AUTH_CONFIG", "docker config file", "custom", or "none"
	DockerHubAuthed bool
	Err             error
}

// RegistryPool lazily creates and reuses OCI registry clients per host,
// wiring Docker credential stores (ociauth) and optional read-through caching.
type RegistryPool struct {
	opts ClientOptions

	mu         sync.Mutex
	authConfig ociauth.Config
	authLoaded bool
	authStatus AuthStatus
	registries map[string]oci.Registry
}

// NewRegistryPool creates a new pool of OCI registry clients.
func NewRegistryPool(opts ClientOptions) *RegistryPool {
	return &RegistryPool{
		opts:       opts,
		registries: make(map[string]oci.Registry),
	}
}

// LoadAuth eagerly initializes registry authentication credentials and returns
// a non-sensitive diagnostic summary suitable for startup logging.
func (p *RegistryPool) LoadAuth() AuthStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ensureAuthLocked()
	return p.authStatus
}

func (p *RegistryPool) ensureAuthLocked() {
	if p.authLoaded {
		return
	}
	p.authLoaded = true

	if p.opts.AuthConfig != nil {
		p.authConfig = p.opts.AuthConfig
		p.authStatus = AuthStatus{
			Source:          "custom",
			DockerHubAuthed: hasDockerHubCreds(p.authConfig),
		}
		return
	}

	source := "docker config file"
	if strings.TrimSpace(os.Getenv("DOCKER_AUTH_CONFIG")) != "" {
		source = "DOCKER_AUTH_CONFIG"
	}

	cf, err := ociauth.Load(nil)
	if err != nil {
		p.authStatus = AuthStatus{
			Source: source,
			Err:    err,
		}
		slog.Warn("failed to load registry auth config; falling back to anonymous pulls",
			"source", source,
			"error", err,
		)
		return
	}

	p.authConfig = dockerHubFallbackConfig{Config: cf}
	p.authStatus = AuthStatus{
		Source:          source,
		DockerHubAuthed: hasDockerHubCreds(p.authConfig),
	}
}

func hasDockerHubCreds(cfg ociauth.Config) bool {
	if cfg == nil {
		return false
	}
	var zero ociauth.ConfigEntry
	for _, h := range dockerhub.Hosts() {
		if entry, err := cfg.EntryForRegistry(h); err == nil && entry != zero {
			return true
		}
	}
	return false
}

// ForHost returns an oci.Registry client configured for host.
func (p *RegistryPool) ForHost(host string) (oci.Registry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if reg, ok := p.registries[host]; ok {
		return reg, nil
	}

	if p.opts.CustomRegistry != nil {
		reg, err := p.opts.CustomRegistry(host)
		if err != nil {
			return nil, err
		}
		p.registries[host] = reg
		return reg, nil
	}

	if p.opts.BlockPrivateIPs && isBlockedHostname(host) {
		return nil, fmt.Errorf("%w: %s", ErrBlockedAddress, host)
	}

	p.ensureAuthLocked()

	baseRT := p.opts.BaseTransport
	if p.opts.BlockPrivateIPs {
		if ht, ok := baseRT.(*http.Transport); ok || baseRT == nil {
			baseRT = NewSafeTransport(ht)
		}
	}

	transport := ociauth.NewStdTransport(ociauth.StdTransportParams{
		Config:    p.authConfig,
		Transport: baseRT,
	})

	ua := p.opts.UserAgent
	if ua == "" {
		ua = "dossier/0.1"
	}

	useInsecure := p.opts.Insecure || (!p.opts.BlockPrivateIPs && isLoopbackHost(host))
	client, err := ociclient.New(host, &ociclient.Options{
		Transport: transport,
		Insecure:  useInsecure,
		UserAgent: ua,
	})
	if err != nil {
		return nil, fmt.Errorf("create registry client for %q: %w", host, err)
	}

	var reg oci.Registry = client
	if !p.opts.NoCache {
		cacheBackend := ocimem.NewWithConfig(&ocimem.Config{
			AllowSparseManifests: true,
		})
		cached, err := ocimiddleware.Cache(client, cacheBackend, nil)
		if err != nil {
			return nil, fmt.Errorf("wrap registry cache for %q: %w", host, err)
		}
		reg = cached
	}

	p.registries[host] = reg
	return reg, nil
}

// dockerHubFallbackConfig wraps an ociauth.Config so Docker Hub credential helpers
// (like docker-credential-desktop / osxkeychain) that store credentials under
// Docker's canonical IndexServer URL ("https://index.docker.io/v1/") are found.
type dockerHubFallbackConfig struct {
	ociauth.Config
}

func (c dockerHubFallbackConfig) EntryForRegistry(host string) (ociauth.ConfigEntry, error) {
	var zero ociauth.ConfigEntry
	entry, err := c.Config.EntryForRegistry(host)
	if err != nil || entry != zero {
		return entry, err
	}
	if dockerhub.IsHost(host) {
		for _, legacyKey := range []string{
			"https://index.docker.io/v1/",
			"https://index.docker.io/v1",
		} {
			entry, err = c.Config.EntryForRegistry(legacyKey)
			if err == nil && entry != zero {
				return entry, nil
			}
		}
	}
	return zero, nil
}

// isLoopbackHost reports whether host (or host:port) refers to localhost/loopback.
func isLoopbackHost(hostPort string) bool {
	host := hostPort
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
