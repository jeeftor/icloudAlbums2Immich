package syncapp

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMCPAllowUnauthenticated validates the opt-in environment flag.
func TestMCPAllowUnauthenticated(t *testing.T) {
	t.Setenv("IMMICH_URL", "http://immich.example.org")
	t.Setenv("IMMICH_API_KEY", "fixture")
	t.Setenv("MCP_ALLOW_UNAUTHENTICATED", "true")
	cfg, err := LoadConfig("")
	if err != nil || !cfg.MCPAllowUnauthenticated {
		t.Fatalf("expected LAN mode: %v", err)
	}
	t.Setenv("MCP_ALLOW_UNAUTHENTICATED", "typo")
	if _, err := LoadConfig(""); err == nil {
		t.Fatal("invalid MCP_ALLOW_UNAUTHENTICATED was accepted")
	}
}

// TestConfigOverride verifies the normal YAML path and explicit JSON replacement.
func TestConfigOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yml")
	t.Setenv("IMMICH_API_KEY", "test-key")
	if err := os.WriteFile(path, []byte(`immich_url: https://immich.example.org
albums:
  - id: classic
    name: Classic
    url: https://www.icloud.com/sharedalbum/#B0123456789abc
`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil || len(cfg.Albums) != 1 || cfg.Albums[0].Mode != "keep" || cfg.Interval != time.Hour || cfg.Port != 8080 {
		t.Fatalf("YAML configuration: %+v, %v", cfg.Albums, err)
	}
	t.Setenv("SYNC_INTERVAL", "0")
	t.Setenv("ALBUMS_JSON", `[{"id":"cloud","name":"CloudKit","url":"https://photos.icloud.com/shared/album/Q12345678901234567890","mode":"mirror"}]`)
	cfg, err = LoadConfig(path)
	if err != nil || len(cfg.Albums) != 1 || cfg.Albums[0].ID != "cloud" || cfg.Albums[0].Mode != "mirror" || cfg.Interval != 0 {
		t.Fatalf("JSON replacement: %+v, %v", cfg.Albums, err)
	}
	t.Setenv("ALBUMS_JSON", "")
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("an explicit empty override must fail")
	}
}
