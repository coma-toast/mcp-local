package agents

import (
	"testing"

	"github.com/coma-toast/mcp-local/internal/mgr/config"
)

func TestDefaultTargets(t *testing.T) {
	targets := DefaultTargets()
	if !targets.OpenCode {
		t.Error("DefaultTargets should have OpenCode=true")
	}
	if !targets.Cursor {
		t.Error("DefaultTargets should have Cursor=true")
	}
	if !targets.Claude {
		t.Error("DefaultTargets should have Claude=true")
	}
	if !targets.Antigravity {
		t.Error("DefaultTargets should have Antigravity=true")
	}
}

func TestTargetsFromConfig_WithAgentsConfig(t *testing.T) {
	cfg := config.ManagerConfig{
		Agents: &config.AgentsConfig{
			OpenCode:    true,
			Cursor:      false,
			Claude:      true,
			Antigravity: true,
		},
	}
	targets := TargetsFromConfig(cfg)
	if !targets.OpenCode {
		t.Error("Should respect OpenCode from config")
	}
	if targets.Cursor {
		t.Error("Should respect Cursor=false from config")
	}
	if !targets.Claude {
		t.Error("Should respect Claude from config")
	}
	if !targets.Antigravity {
		t.Error("Should respect Antigravity from config")
	}
}

func TestTargetsFromConfig_NoAgentsKey(t *testing.T) {
	targets := TargetsFromConfig(config.ManagerConfig{})
	if !targets.OpenCode || !targets.Cursor || !targets.Claude || !targets.Antigravity {
		t.Error("Should default to all true when no agents config specified")
	}
}

func TestTargetsFromConfig_AllFalseMeansNone(t *testing.T) {
	targets := TargetsFromConfig(config.ManagerConfig{Agents: &config.AgentsConfig{}})
	if len(targets.Hosts()) != 0 {
		t.Errorf("agents: with every host false should register nowhere, got %v", targets.Hosts())
	}
}

func TestTargetsFromConfig_PartialAgentsConfig(t *testing.T) {
	// When at least one agent is explicitly set, others should default to false
	cfg := config.ManagerConfig{
		Agents: &config.AgentsConfig{
			OpenCode: true,
			// Cursor, Claude, and Antigravity not set = false
		},
	}
	targets := TargetsFromConfig(cfg)
	if !targets.OpenCode {
		t.Error("Should respect OpenCode=true")
	}
	if targets.Cursor {
		t.Error("Should default Cursor to false when any agent is explicitly configured")
	}
	if targets.Claude {
		t.Error("Should default Claude to false when any agent is explicitly configured")
	}
	if targets.Antigravity {
		t.Error("Should default Antigravity to false when any agent is explicitly configured")
	}
}
