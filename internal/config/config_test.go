package config

import (
	"os"
	"testing"
)

func TestLoadEnablesCodeModeByDefaultAndSupportsOptOut(t *testing.T) {
	t.Setenv("LLM_BASE_URL", "http://localhost/v1")
	t.Setenv("LLM_MODEL", "test-model")
	t.Setenv("CYAN_MINT_CODE_MODE", "true")
	if err := os.Unsetenv("CYAN_MINT_CODE_MODE"); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil || !cfg.CodeMode {
		t.Fatalf("default CodeMode = %v, error = %v", cfg.CodeMode, err)
	}

	t.Setenv("CYAN_MINT_CODE_MODE", "false")
	cfg, err = Load()
	if err != nil || cfg.CodeMode {
		t.Fatalf("explicit opt-out CodeMode = %v, error = %v", cfg.CodeMode, err)
	}
}
