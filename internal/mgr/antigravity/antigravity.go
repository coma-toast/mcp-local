package antigravity

import (
	"os"
	"path/filepath"

	"github.com/coma-toast/mcp-local/internal/mgr/config"
	"github.com/coma-toast/mcp-local/internal/mgr/jsonagent"
)

func ConfigPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "config", "mcp_config.json")
}

// managedKeys are rewritten on register; legacy "serverUrl" is cleared when migrating to "url",
// while other user keys (e.g. "disabled") are preserved.
var managedKeys = []string{"url", "serverUrl", "headers", "command", "args", "env"}

// Agent edits Antigravity's global MCP config file.
func Agent() jsonagent.Agent { return newAgent() }

func newAgent() jsonagent.Agent {
	return jsonagent.New(ConfigPath(), "mcpServers", entryToAntigravity, managedKeys...)
}

func entryToAntigravity(entry config.AgentEntry) map[string]interface{} {
	if entry.Type == "remote" {
		obj := map[string]interface{}{"url": entry.URL}
		if len(entry.Headers) > 0 {
			obj["headers"] = entry.Headers
		}
		return obj
	}
	obj := map[string]interface{}{
		"command": entry.Command[0],
	}
	if len(entry.Command) > 1 {
		obj["args"] = entry.Command[1:]
	}
	if len(entry.Environment) > 0 {
		obj["env"] = entry.Environment
	}
	return obj
}

func RegisterRemote(name, url string) error {
	return newAgent().RegisterRemote(name, url, nil)
}

func RegisterLocal(name string, command []string, env map[string]string) error {
	return newAgent().RegisterLocal(name, command, env, "env", "args")
}

// Deregister removes the named entry; found is false when nothing was there.
func Deregister(name string) (bool, error) {
	return newAgent().Deregister(name)
}

func RegisterServices(services []config.ServiceConfig) error {
	return newAgent().RegisterServices(services)
}
