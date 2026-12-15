package config

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestExpandPath(t *testing.T) {
	home, _ := os.UserHomeDir()

	tests := []struct {
		input    string
		expected string
	}{
		{"${HOME}/foo", home + "/foo"},
		{"~/bar", home + "/bar"},
		{"/absolute/path", "/absolute/path"},
		{"relative/path", "relative/path"},
	}

	for _, tt := range tests {
		got := ExpandPath(tt.input)
		if got != tt.expected {
			t.Errorf("ExpandPath(%q) = %q, want %q", tt.input, got, tt.expected)
		}
	}
}

func TestExpandService(t *testing.T) {
	home, _ := os.UserHomeDir()
	svc := ServiceConfig{
		Command:      "~/bin/mcp",
		HealthURL:    "${HOME}/health",
		DashboardURL: "~/dash",
		MCPURL:       "${HOME}/mcp",
		Log:          "~/logs/mcp.log",
		Deps:         []string{"${HOME}/dep1", "~/dep2"},
		Env:          map[string]string{"PATH": "${HOME}/bin"},
	}
	ExpandService(&svc)

	if svc.Command != home+"/bin/mcp" {
		t.Errorf("Command = %q, want %q", svc.Command, home+"/bin/mcp")
	}
	if svc.HealthURL != home+"/health" {
		t.Errorf("HealthURL = %q, want %q", svc.HealthURL, home+"/health")
	}
	if svc.Env["PATH"] != home+"/bin" {
		t.Errorf("Env[PATH] = %q, want %q", svc.Env["PATH"], home+"/bin")
	}
}

func TestServiceToEntry_HTTP(t *testing.T) {
	svc := ServiceConfig{
		Name:    "test-svc",
		Port:    8080,
		MCPType: "http",
	}
	entry, err := ServiceToEntry(svc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Type != "remote" {
		t.Errorf("Type = %q, want remote", entry.Type)
	}
	if entry.URL != "http://localhost:8080/mcp" {
		t.Errorf("URL = %q, want http://localhost:8080/mcp", entry.URL)
	}
}

func TestServiceToEntry_HTTPWithMCPURL(t *testing.T) {
	svc := ServiceConfig{
		Name:   "test-svc",
		Port:   8080,
		MCPURL: "http://example.com/custom",
	}
	entry, err := ServiceToEntry(svc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.URL != "http://example.com/custom" {
		t.Errorf("URL = %q, want http://example.com/custom", entry.URL)
	}
}

func TestServiceToEntry_Stdio(t *testing.T) {
	svc := ServiceConfig{
		Name:    "test-svc",
		Command: "/usr/local/bin/mcp",
		Args:    []string{"--config", "cfg.yaml"},
		MCPType: "stdio",
		Env:     map[string]string{"KEY": "VAL"},
	}
	entry, err := ServiceToEntry(svc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Type != "local" {
		t.Errorf("Type = %q, want local", entry.Type)
	}
	if len(entry.Command) != 3 || entry.Command[0] != "/usr/local/bin/mcp" {
		t.Errorf("Command = %v, want [/usr/local/bin/mcp --config cfg.yaml]", entry.Command)
	}
	if entry.Environment["KEY"] != "VAL" {
		t.Errorf("Environment[KEY] = %q, want VAL", entry.Environment["KEY"])
	}
}

func TestShouldBuildOnStart(t *testing.T) {
	svcDefault := ServiceConfig{Name: "test"}
	if !ShouldBuildOnStart(svcDefault) {
		t.Error("ShouldBuildOnStart should be true by default")
	}

	svcSkip := ServiceConfig{Name: "test", NoBuildOnStart: true}
	if ShouldBuildOnStart(svcSkip) {
		t.Error("ShouldBuildOnStart should be false when NoBuildOnStart=true")
	}
}

func TestUpsertService(t *testing.T) {
	cfg := &ManagerConfig{
		Services: []ServiceConfig{{Name: "a"}, {Name: "b"}},
	}
	cfg.UpsertService(ServiceConfig{Name: "b", Port: 9999})
	if cfg.Services[1].Port != 9999 {
		t.Error("UpsertService should update existing")
	}

	cfg.UpsertService(ServiceConfig{Name: "c"})
	if len(cfg.Services) != 3 {
		t.Error("UpsertService should append new")
	}
}

func TestLoadSaveConfig(t *testing.T) {
	tmpDir := t.TempDir()
	origHome := os.Getenv("HOME")
	os.Setenv("HOME", tmpDir)
	defer os.Setenv("HOME", origHome)

	cfgDir := filepath.Join(tmpDir, ".mcp-local")
	os.MkdirAll(cfgDir, 0755)

	orig := &ManagerConfig{
		Services: []ServiceConfig{{Name: "test", Port: 8080}},
		Agents:   &AgentsConfig{OpenCode: true, Cursor: true},
	}
	if err := SaveConfig(orig); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	loaded, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(loaded.Services) != 1 || loaded.Services[0].Name != "test" {
		t.Errorf("loaded config mismatch: %+v", loaded)
	}
	if !loaded.Agents.OpenCode || !loaded.Agents.Cursor {
		t.Error("agents config not preserved")
	}
}

func TestEffectiveInstaller(t *testing.T) {
	tests := []struct {
		name string
		svc  ServiceConfig
		want string
	}{
		{"dragonfly basename", ServiceConfig{Command: "/home/u/git/dragonfly/dragonfly"}, InstallerDragonfly},
		{"ast-mcp basename", ServiceConfig{Command: "/home/u/git/ast-context-cache/ast-mcp"}, InstallerASTMCP},
		{"other command", ServiceConfig{Command: "/usr/bin/other"}, ""},
		{"explicit native", ServiceConfig{Command: "/x/dragonfly", Installer: InstallerNative}, ""},
		{"explicit native ast-mcp", ServiceConfig{Command: "/x/ast-mcp", Installer: InstallerNative}, ""},
		{"explicit dragonfly", ServiceConfig{Command: "/usr/bin/other", Installer: InstallerDragonfly}, InstallerDragonfly},
		{"explicit ast-mcp", ServiceConfig{Command: "/usr/bin/other", Installer: InstallerASTMCP}, InstallerASTMCP},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.svc.EffectiveInstaller(); got != tt.want {
				t.Errorf("EffectiveInstaller() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIsDragonflyInstaller(t *testing.T) {
	if !IsDragonflyInstaller(InstallerDragonfly) {
		t.Errorf("IsDragonflyInstaller(%q) = false, want true", InstallerDragonfly)
	}
	if !IsDragonflyInstaller(InstallerASTMCP) {
		t.Errorf("IsDragonflyInstaller(%q) = false, want true", InstallerASTMCP)
	}
	for _, inst := range []string{"", InstallerNative, "other"} {
		if IsDragonflyInstaller(inst) {
			t.Errorf("IsDragonflyInstaller(%q) = true, want false", inst)
		}
	}
}

func TestExpandServiceDoesNotPinInstaller(t *testing.T) {
	s := ServiceConfig{Name: "ast-context-cache", Command: "~/bin/ast-mcp"}
	ExpandService(&s)
	if s.Installer != "" {
		t.Errorf("Installer = %q; auto-detection must not be written into the config", s.Installer)
	}
	if s.EffectiveInstaller() != InstallerASTMCP {
		t.Errorf("EffectiveInstaller = %q, want ast-mcp", s.EffectiveInstaller())
	}
}

func TestOwnedPorts(t *testing.T) {
	s := ServiceConfig{Port: 7821, DashboardURL: "http://localhost:7830", HealthURL: "http://127.0.0.1:7821/health",
		MCPURL: "https://example.com:8443/mcp", ExtraPorts: []int{9000, 7830, 0}}
	got := s.OwnedPorts()
	want := []int{7821, 7830, 9000}
	if len(got) != len(want) {
		t.Fatalf("OwnedPorts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("OwnedPorts = %v, want %v", got, want)
		}
	}
	if p := (ServiceConfig{MCPURL: "http://[::1]:7000/mcp"}).OwnedPorts(); len(p) != 1 || p[0] != 7000 {
		t.Errorf("IPv6 loopback URL: %v", p)
	}
	if p := (ServiceConfig{MCPURL: "http://localhost/mcp"}).OwnedPorts(); len(p) != 0 {
		t.Errorf("URL without a port: %v", p)
	}
}

func TestPopularExampleConfigs(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "examples", "popular", "*.service.yaml"))
	if err != nil {
		t.Fatalf("glob popular examples: %v", err)
	}
	if len(files) < 25 {
		t.Fatalf("expected at least 25 popular example files, got %d", len(files))
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		var svcs []ServiceConfig
		if err := yaml.Unmarshal(data, &svcs); err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		if len(svcs) != 1 {
			t.Fatalf("%s: expected 1 service entry, got %d", f, len(svcs))
		}
		svc := svcs[0]
		if svc.Name == "" {
			t.Fatalf("%s: empty service name", f)
		}
		if svc.MCPType != "stdio" && svc.MCPType != "http" && svc.MCPType != "filesystem" {
			t.Fatalf("%s: unexpected type %q", f, svc.MCPType)
		}
		if _, err := ServiceToEntry(svc); err != nil {
			t.Fatalf("%s: ServiceToEntry failed: %v", f, err)
		}
	}
}
