package config_test

import (
	"path/filepath"
	"testing"

	"github.com/ohseeeye/dossier/internal/config"
)

func TestConfigLoadSaveAndPrecedence(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "dossier", "config.json")
	t.Setenv(config.EnvConfig, cfgPath)
	t.Setenv(config.EnvDefaultRepo, "")
	t.Setenv(config.EnvDefaultRegistry, "")
	t.Setenv(config.EnvBaseURL, "")

	// Unset env vars completely for clean default check.
	// t.Setenv restores original values automatically; clear BaseURL via unset check below.
	var cfg config.Config
	if err := cfg.Set("default-repo", "jscarter3/dossier"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Set("default-registry", "ghcr.io"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Set("base-url", "https://custom.example.com/"); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, gotPath, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if gotPath != cfgPath {
		t.Fatalf("got path %q, want %q", gotPath, cfgPath)
	}
	if loaded.DefaultRepo != "jscarter3/dossier" || loaded.DefaultRegistry != "ghcr.io" || loaded.BaseURL != "https://custom.example.com" {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}

	// Env overrides config file.
	t.Setenv(config.EnvDefaultRepo, "override/repo")
	t.Setenv(config.EnvBaseURL, "https://env.example.com")
	res, err := config.Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.DefaultRepo != "override/repo" {
		t.Fatalf("expected env DefaultRepo override, got %q", res.DefaultRepo)
	}
	if res.BaseURL != "https://env.example.com" {
		t.Fatalf("expected env BaseURL override, got %q", res.BaseURL)
	}
	if res.DefaultRegistry != "ghcr.io" {
		t.Fatalf("expected config DefaultRegistry ghcr.io, got %q", res.DefaultRegistry)
	}

	// Invalid base-url is rejected.
	if err := cfg.Set("base-url", "not-a-url"); err == nil {
		t.Fatal("expected error for invalid base-url")
	}
}
