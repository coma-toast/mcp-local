package asttools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/coma-toast/mcp-local/internal/mgr/config"
	"github.com/coma-toast/mcp-local/internal/mgr/safefile"
)

func TestWriteToolsJSON_disabledTool(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tools.json")
	tools := []config.ToolConfig{
		{Name: "execute_code", Enabled: false, Tier: "complete"},
		{Name: "index_files", Enabled: true},
	}
	if err := WriteToolsJSON(path, tools); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]fileEntry
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m["execute_code"].Enabled {
		t.Fatal("execute_code should be disabled")
	}
	if _, ok := m["index_files"]; ok {
		t.Fatal("enabled tool with no overrides should be omitted")
	}
}

func TestWriteToolsJSON_tierOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tools.json")
	tools := []config.ToolConfig{
		{Name: "index_files", Enabled: true, Tier: "core", Description: "promoted"},
	}
	if err := WriteToolsJSON(path, tools); err != nil {
		t.Fatal(err)
	}
	var m map[string]fileEntry
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m["index_files"].Tier != "core" || m["index_files"].Description != "promoted" {
		t.Fatalf("got %+v", m["index_files"])
	}
}

func TestApplyStartEnv_setsTierAndToolsConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tools.json")
	svc := config.ServiceConfig{
		Name:       "ast-context-cache",
		ActiveTier: "extended",
		Tools: []config.ToolConfig{
			{Name: "execute_code", Enabled: false},
		},
	}
	_ = path
	svc.ToolsConfigPath = path
	env, err := ApplyStartEnv([]string{}, svc)
	if err != nil {
		t.Fatal(err)
	}
	var hasTier, hasDragonflyConfig, hasASTConfig bool
	for _, e := range env {
		if e == "AST_MCP_TIER=extended" {
			hasTier = true
		}
		if e == "DRAGONFLY_MCP_TOOLS_CONFIG="+path {
			hasDragonflyConfig = true
		}
		if e == "AST_MCP_TOOLS_CONFIG="+path {
			hasASTConfig = true
		}
	}
	if !hasTier || !hasDragonflyConfig || !hasASTConfig {
		t.Fatalf("env: %v", env)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("tools.json not written")
	}
}

func TestDefaultToolsConfigPath(t *testing.T) {
	t.Run("defaults to ~/.dragonfly/tools.json when neither exists", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		want := filepath.Join(home, ".dragonfly", "tools.json")
		if got := DefaultToolsConfigPath(); got != want {
			t.Fatalf("DefaultToolsConfigPath() = %q, want %q", got, want)
		}
	})

	t.Run("falls back to existing ~/.astcache/tools.json", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		legacy := filepath.Join(home, ".astcache", "tools.json")
		if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacy, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := DefaultToolsConfigPath(); got != legacy {
			t.Fatalf("DefaultToolsConfigPath() = %q, want %q", got, legacy)
		}
	})

	t.Run("prefers ~/.dragonfly/tools.json when both exist", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		primary := filepath.Join(home, ".dragonfly", "tools.json")
		legacy := filepath.Join(home, ".astcache", "tools.json")
		for _, p := range []string{primary, legacy} {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got := DefaultToolsConfigPath(); got != primary {
			t.Fatalf("DefaultToolsConfigPath() = %q, want %q", got, primary)
		}
	})
}

func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "asttools-home-*")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

func readEntries(t *testing.T, path string) map[string]map[string]interface{} {
	t.Helper()
	var m map[string]map[string]interface{}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestWriteToolsJSON_mergesWithDashboardEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.json")
	orig := `{"dash_tool": {"enabled": false, "note": "x"}, "execute_code": {"enabled": true, "extra": 1}}` + "\n"
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteToolsJSON(path, []config.ToolConfig{{Name: "execute_code", Enabled: false}, {Name: "index_files", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	m := readEntries(t, path)
	if m["dash_tool"]["note"] != "x" || m["dash_tool"]["enabled"] != false {
		t.Errorf("dashboard entry lost: %v", m)
	}
	if m["execute_code"]["enabled"] != false || m["execute_code"]["extra"] != float64(1) {
		t.Errorf("override not merged: %v", m["execute_code"])
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
	backups, _ := filepath.Glob(filepath.Join(safefile.BackupDir(), "*", safefile.BackupName(path)))
	if len(backups) != 1 {
		t.Errorf("backups = %v", backups)
	}
}

func TestWriteToolsJSON_noOverridesKeepsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.json")
	orig := `{"dash_tool": {"enabled": false}}` + "\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteToolsJSON(path, []config.ToolConfig{{Name: "dash_tool", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != orig {
		t.Errorf("file changed or deleted: %q, %v", b, err)
	}
}

func TestWriteToolsJSON_droppedOverrideRemovesOwnEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.json")
	if err := WriteToolsJSON(path, []config.ToolConfig{{Name: "execute_code", Enabled: false}}); err != nil {
		t.Fatal(err)
	}
	if err := WriteToolsJSON(path, []config.ToolConfig{{Name: "execute_code", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	if m := readEntries(t, path); len(m) != 0 {
		t.Errorf("re-enabled tool still overridden: %v", m)
	}
}
