package artifact_test

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/ohseeeye/dossier/internal/artifact"
)

func TestIsRestrictedIP(t *testing.T) {
	tests := []struct {
		ip      string
		blocked bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"::ffff:127.0.0.1", true},
		{"169.254.169.254", true},        // GCP/AWS metadata
		{"::ffff:169.254.169.254", true}, // IPv4-mapped metadata
		{"10.0.0.1", true},
		{"172.16.0.1", true},
		{"192.168.1.10", true},
		{"100.64.0.1", true}, // CGNAT / internal cloud
		{"0.0.0.0", true},
		{"fe80::1", true},
		{"fc00::1", true},
		{"8.8.8.8", false},
		{"1.1.1.1", false},
		{"140.82.121.4", false}, // github.com
		{"2606:4700:4700::1111", false},
	}

	for _, tc := range tests {
		addr, err := netip.ParseAddr(tc.ip)
		if err != nil {
			t.Fatalf("ParseAddr(%q): %v", tc.ip, err)
		}
		if got := artifact.IsRestrictedIP(addr); got != tc.blocked {
			t.Errorf("IsRestrictedIP(%q) = %v, want %v", tc.ip, got, tc.blocked)
		}
	}
}

func TestRegistryPoolBlocksPrivateHosts(t *testing.T) {
	pool := artifact.NewRegistryPool(artifact.ClientOptions{
		BlockPrivateIPs: true,
	})

	blockedHosts := []string{
		"localhost:5000",
		"sub.localhost:8080",
		"127.0.0.1:5000",
		"[::1]:5000",
		"169.254.169.254",
		"metadata.google.internal",
		"10.1.2.3:5000",
		"registry.local",
	}

	for _, host := range blockedHosts {
		_, err := pool.ForHost(host)
		if !errors.Is(err, artifact.ErrBlockedAddress) {
			t.Errorf("ForHost(%q) error = %v, want ErrBlockedAddress", host, err)
		}
	}
}
