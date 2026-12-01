package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/coma-toast/mcp-local/internal/mgr/config"
)

func setupTestAntigravity(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	cfgDir := filepath.Join(tmpDir, ".gemini", "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(cfgDir, "mcp_config.json")
}

func TestRegisterRemote(t *testing.T) {
	setupTestAntigravity(t)

	if err := RegisterRemote("test-svc", "http://localhost:8080/mcp"); err != nil {
		t.Fatalf("RegisterRemote: %v", err)
	}

	data, _ := os.ReadFile(ConfigPath())
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("parse: %v", err)
	}
	block := m["mcpServers"].(map[string]interface{})
	entry := block["test-svc"].(map[string]interface{})
	if entry["url"] != "http://localhost:8080/mcp" {
		t.Errorf("url = %v, want http://localhost:8080/mcp", entry["url"])
	}
}

func TestRegisterLocal(t *testing.T) {
	setupTestAntigravity(t)

	if err := RegisterLocal("stdio-svc", []string{"/usr/bin/mcp", "--arg"}, map[string]string{"KEY": "VAL"}); err != nil {
		t.Fatalf("RegisterLocal: %v", err)
	}

	data, _ := os.ReadFile(ConfigPath())
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("parse: %v", err)
	}
	block := m["mcpServers"].(map[string]interface{})
	entry := block["stdio-svc"].(map[string]interface{})
	if entry["command"] != "/usr/bin/mcp" {
		t.Errorf("command = %v, want /usr/bin/mcp", entry["command"])
	}
}

func TestRegisterServices(t *testing.T) {
	setupTestAntigravity(t)

	services := []config.ServiceConfig{
		{Name: "http-svc", Port: 8080, MCPType: "http"},
		{Name: "stdio-svc", Command: "/usr/bin/mcp", MCPType: "stdio"},
	}
	if err := RegisterServices(services); err != nil {
		t.Fatalf("RegisterServices: %v", err)
	}

	data, _ := os.ReadFile(ConfigPath())
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("parse: %v", err)
	}
	block := m["mcpServers"].(map[string]interface{})
	if _, ok := block["http-svc"]; !ok {
		t.Error("http-svc not registered")
	}
	if _, ok := block["stdio-svc"]; !ok {
		t.Error("stdio-svc not registered")
	}
}

func TestDeregister(t *testing.T) {
	setupTestAntigravity(t)

	_ = RegisterRemote("to-remove", "http://localhost:9999/mcp")
	if found, err := Deregister("to-remove"); err != nil || !found {
		t.Fatalf("Deregister = %v, %v", found, err)
	}
	if found, err := Deregister("to-remove"); err != nil || found {
		t.Fatalf("second Deregister = %v, %v; want false", found, err)
	}

	data, _ := os.ReadFile(ConfigPath())
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if block, ok := m["mcpServers"]; ok {
		t.Errorf("mcpServers block should be removed once empty, got %v", block)
	}
}

func TestRegisterServices_MigratesServerURLAndKeepsUserKeys(t *testing.T) {
	path := setupTestAntigravity(t)
	if err := os.WriteFile(path, []byte(`{"mcpServers": {"svc": {"serverUrl": "http://old/mcp", "disabled": false}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := config.ServiceConfig{Name: "svc", MCPURL: "https://x/mcp", Headers: map[string]string{"Authorization": "Bearer t"}}
	if err := RegisterServices([]config.ServiceConfig{svc}); err != nil {
		t.Fatal(err)
	}
	var cfg map[string]map[string]map[string]interface{}
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	e := cfg["mcpServers"]["svc"]
	h, _ := e["headers"].(map[string]interface{})
	if e["url"] != "https://x/mcp" || e["serverUrl"] != nil || h["Authorization"] != "Bearer t" || e["disabled"] != false {
		t.Errorf("entry = %v", e)
	}
}
