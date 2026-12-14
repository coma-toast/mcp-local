package skillsmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/coma-toast/mcp-local/internal/mcpserver"
)

// NewServer creates a stdio MCP server exposing read-only on-demand skill tools.
func NewServer(version string, idx *Index) *mcpserver.Server {
	if idx == nil {
		idx = NewIndex(nil)
	}
	s := mcpserver.New("mcp-local-skills", version)
	RegisterTools(s, idx)
	return s
}

// RegisterTools registers search_skills, get_skill, and get_skill_file on s.
func RegisterTools(s *mcpserver.Server, idx *Index) {
	s.Register(mcpserver.ToolDef{
		Name:        "search_skills",
		Description: "Search indexed agent skills (SKILL.md) by keyword or list available skills. Call this before starting specialized tasks to discover relevant skills without loading them into context.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "Keyword(s) to match against skill names, descriptions, and bodies. Omit or leave empty to list all skills."},
				"limit": map[string]any{"type": "integer", "description": "Maximum number of matches to return (default 20, max 100)."},
			},
		},
	}, func(_ context.Context, raw json.RawMessage) (string, error) {
		var args struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
		}
		total, matches := idx.Search(args.Query, args.Limit)
		return marshalPretty(map[string]any{
			"total":   total,
			"matches": matches,
		})
	})

	s.Register(mcpserver.ToolDef{
		Name:        "get_skill",
		Description: "Load a skill's instructions by name. Use mode='outline' for headings and bundled files, mode='section' (or pass section) to fetch a single section, or mode='full' (default) for the entire SKILL.md body.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":    map[string]any{"type": "string", "description": "Skill name (from search_skills)"},
				"mode":    map[string]any{"type": "string", "enum": []string{"full", "outline", "section"}, "description": "How much of the skill to return (default full; passing section implies section mode)"},
				"section": map[string]any{"type": "string", "description": "Heading title (or substring) to extract when mode='section'"},
			},
			"required": []string{"name"},
		},
	}, func(_ context.Context, raw json.RawMessage) (string, error) {
		var args struct {
			Name    string `json:"name"`
			Mode    string `json:"mode"`
			Section string `json:"section"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		if strings.TrimSpace(args.Name) == "" {
			return "", fmt.Errorf("name is required")
		}
		sk, ok := idx.Get(args.Name)
		if !ok {
			return "", fmt.Errorf("skill %q not found", args.Name)
		}

		mode := strings.ToLower(strings.TrimSpace(args.Mode))
		if mode == "" {
			if strings.TrimSpace(args.Section) != "" {
				mode = "section"
			} else {
				mode = "full"
			}
		}

		switch mode {
		case "outline":
			headings := make([]string, 0, len(sk.Sections))
			for _, sec := range sk.Sections {
				headings = append(headings, strings.Repeat("#", sec.Level)+" "+sec.Title)
			}
			return marshalPretty(map[string]any{
				"name":        sk.Name,
				"description": sk.Description,
				"dir":         sk.Dir,
				"headings":    headings,
				"files":       sk.Files,
			})
		case "section":
			if strings.TrimSpace(args.Section) == "" {
				return "", fmt.Errorf("section is required when mode='section'")
			}
			matched := matchSections(sk.Sections, args.Section)
			if len(matched) == 0 {
				return "", fmt.Errorf("no section matching %q in skill %q", args.Section, sk.Name)
			}
			return marshalPretty(map[string]any{
				"name":     sk.Name,
				"dir":      sk.Dir,
				"sections": matched,
			})
		case "full":
			return marshalPretty(map[string]any{
				"name":        sk.Name,
				"description": sk.Description,
				"dir":         sk.Dir,
				"files":       sk.Files,
				"content":     sk.Body,
			})
		default:
			return "", fmt.Errorf("unsupported mode %q (expected full, outline, or section)", mode)
		}
	})

	s.Register(mcpserver.ToolDef{
		Name:        "get_skill_file",
		Description: "Read a supporting file inside a skill directory (e.g. references/guide.md), optionally sliced by 1-based line range.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":       map[string]any{"type": "string", "description": "Skill name"},
				"path":       map[string]any{"type": "string", "description": "Relative path inside the skill directory"},
				"start_line": map[string]any{"type": "integer", "description": "Optional 1-based start line"},
				"end_line":   map[string]any{"type": "integer", "description": "Optional 1-based end line (inclusive)"},
			},
			"required": []string{"name", "path"},
		},
	}, func(_ context.Context, raw json.RawMessage) (string, error) {
		var args struct {
			Name      string `json:"name"`
			Path      string `json:"path"`
			StartLine int    `json:"start_line"`
			EndLine   int    `json:"end_line"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		if strings.TrimSpace(args.Name) == "" || strings.TrimSpace(args.Path) == "" {
			return "", fmt.Errorf("name and path are required")
		}
		content, err := idx.ReadFile(args.Name, args.Path, args.StartLine, args.EndLine)
		if err != nil {
			return "", err
		}
		return content, nil
	})
}

func matchSections(sections []Section, query string) []Section {
	q := strings.ToLower(strings.TrimSpace(query))
	var exact, partial []Section
	for _, sec := range sections {
		title := strings.ToLower(sec.Title)
		if title == q {
			exact = append(exact, sec)
		} else if strings.Contains(title, q) {
			partial = append(partial, sec)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return partial
}

func marshalPretty(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}
