package skillsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkill(t *testing.T, root, dirName, content string) string {
	t.Helper()
	dir := filepath.Join(root, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func callSkillsMCP(t *testing.T, idx *Index, lines ...string) []map[string]any {
	t.Helper()
	srv := NewServer("test", idx)
	var out bytes.Buffer
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	if err := srv.Serve(context.Background(), in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var resps []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("unmarshal %q: %v", line, err)
		}
		resps = append(resps, m)
	}
	return resps
}

func toolText(t *testing.T, resp map[string]any) (string, bool) {
	t.Helper()
	if resp["error"] != nil {
		t.Fatalf("unexpected RPC error: %v", resp["error"])
	}
	res := resp["result"].(map[string]any)
	isErr, _ := res["isError"].(bool)
	content := res["content"].([]any)[0].(map[string]any)
	return content["text"].(string), isErr
}

func TestSkillsMCP_PrecedenceSymlinksAndModes(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "project-skills")
	globalDir := filepath.Join(tmp, "global-skills")
	externalTarget := filepath.Join(tmp, "external-target")

	// Project skill overrides global skill of the same name.
	writeSkill(t, projectDir, "deploy", "---\nname: deploy\ndescription: Project deploy override\n---\n# Overview\nProject deploy steps.\n\n## Rollback\nRun rollback.\n")
	writeSkill(t, globalDir, "deploy", "---\nname: deploy\ndescription: Global deploy\n---\nGlobal body.\n")

	// Symlinked skill in globalDir.
	writeSkill(t, externalTarget, "db-migrate", "---\nname: db-migrate\ndescription: Run database migrations safely\n---\n# Steps\n```bash\n# not a heading\necho ok\n```\n\n## Verification\nCheck schema version.\n")
	if err := os.MkdirAll(filepath.Join(externalTarget, "db-migrate", "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(externalTarget, "db-migrate", "references", "checklist.md"), []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(globalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(externalTarget, "db-migrate"), filepath.Join(globalDir, "db-migrate")); err != nil {
		t.Fatal(err)
	}

	idx := NewIndex([]string{projectDir, globalDir})

	resps := callSkillsMCP(t, idx,
		`{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search_skills","arguments":{"query":"migrations"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_skill","arguments":{"name":"deploy","mode":"outline"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"get_skill","arguments":{"name":"db-migrate","section":"Verification"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"get_skill_file","arguments":{"name":"db-migrate","path":"references/checklist.md","start_line":2,"end_line":3}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"get_skill_file","arguments":{"name":"db-migrate","path":"../escape.txt"}}}`,
	)

	if len(resps) != 7 {
		t.Fatalf("got %d responses, want 7", len(resps))
	}

	// tools/list should expose exactly 3 tools.
	toolsRes := resps[1]["result"].(map[string]any)["tools"].([]any)
	if len(toolsRes) != 3 {
		t.Fatalf("got %d tools, want 3", len(toolsRes))
	}

	// search_skills("migrations") -> db-migrate
	txt, isErr := toolText(t, resps[2])
	if isErr || !strings.Contains(txt, `"db-migrate"`) {
		t.Errorf("search_skills = (%v, %s)", isErr, txt)
	}

	// get_skill("deploy", outline) -> project override & headings without body
	txt, isErr = toolText(t, resps[3])
	if isErr || !strings.Contains(txt, "Project deploy override") || !strings.Contains(txt, "## Rollback") || strings.Contains(txt, "Run rollback.") {
		t.Errorf("get_skill outline = (%v, %s)", isErr, txt)
	}

	// get_skill("db-migrate", section="Verification") -> only Verification section; code fence '# not a heading' ignored
	txt, isErr = toolText(t, resps[4])
	if isErr || !strings.Contains(txt, "Check schema version.") || strings.Contains(txt, "not a heading") {
		t.Errorf("get_skill section = (%v, %s)", isErr, txt)
	}

	// get_skill_file with line slice
	txt, isErr = toolText(t, resps[5])
	if isErr || txt != "line2\nline3" {
		t.Errorf("get_skill_file slice = (%v, %q)", isErr, txt)
	}

	// get_skill_file path traversal rejected
	txt, isErr = toolText(t, resps[6])
	if !isErr || !strings.Contains(txt, "invalid relative path") {
		t.Errorf("path traversal should fail, got (%v, %q)", isErr, txt)
	}
}
