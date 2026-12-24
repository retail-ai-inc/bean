package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestLoadLimiterConfig(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "env.json")
	body := `{"limiter":{"on":true,"rate":100,"burst":20,"discovery":{"type":"static","timeout":"17ms","targets":["127.0.0.1:9090"]},"localFallback":{"maxPossibleReplicas":20}}}`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Limiter.On || cfg.Limiter.Discovery.Timeout != "17ms" || cfg.Limiter.LocalFallback.MaxPossibleReplicas != 20 || cfg.Limiter.Discovery.Type != "static" {
		t.Fatalf("wrong config: %+v", cfg.Limiter)
	}
	if err := cfg.Limiter.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Limiter.Discovery.Targets = []string{"http://127.0.0.1:9090"}
	if err := cfg.Limiter.Validate(); err == nil {
		t.Fatal("removed protocol accepted")
	}
}

func TestLoadConfigRejectsLegacyLimiterSection(t *testing.T) {
	for _, body := range []string{
		`{"rateLimitClient":{"on":true}}`,
		`{"rateLimitClient":{"on":true},"limiter":{"on":true}}`,
	} {
		viper.Reset()
		t.Cleanup(viper.Reset)
		path := filepath.Join(t.TempDir(), "env.json")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		// A failed migration must not leave a previously loaded config usable.
		Bean = &Config{}
		cfg, err := LoadConfig(path)
		if err == nil || !strings.Contains(err.Error(), "renamed to limiter") || cfg != nil || Bean != nil {
			t.Fatalf("legacy config was not rejected safely: cfg=%+v global=%+v err=%v", cfg, Bean, err)
		}
	}
}
