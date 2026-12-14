// Package skillsmcp indexes local SKILL.md directories and serves them over MCP.
package skillsmcp

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Section represents a markdown heading and its content slice within a SKILL.md body.
type Section struct {
	Level   int    `json:"level"`
	Title   string `json:"title"`
	Content string `json:"content,omitempty"`
}

// Skill holds parsed metadata and content for a single skill directory.
type Skill struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Source      string    `json:"source"`
	Dir         string    `json:"dir"`
	Body        string    `json:"-"`
	Sections    []Section `json:"-"`
	Files       []string  `json:"files,omitempty"`
}

// SearchMatch is a lightweight summary returned by search_skills.
type SearchMatch struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
}

// Index caches skills discovered from configured root directories.
type Index struct {
	mu       sync.Mutex
	dirs     []string
	ttl      time.Duration
	lastScan time.Time
	skills   map[string]Skill
	ordered  []Skill
}

// DefaultDirs returns the standard skill directories in precedence order
// (project-local first, then user-global agent skill directories).
func DefaultDirs(cwd string) []string {
	var dirs []string
	if cwd != "" {
		dirs = append(dirs, filepath.Join(cwd, ".agents", "skills"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".agents", "skills"),
			filepath.Join(home, ".claude", "skills"),
			filepath.Join(home, ".gemini", "config", "skills"),
		)
	}
	return dirs
}

// NewIndex creates a skill index over dirs (falling back to DefaultDirs when empty).
func NewIndex(dirs []string) *Index {
	if len(dirs) == 0 {
		cwd, _ := os.Getwd()
		dirs = DefaultDirs(cwd)
	}
	return &Index{
		dirs: append([]string(nil), dirs...),
		ttl:  5 * time.Second,
	}
}

func (idx *Index) ensureLoaded(force bool) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if !force && idx.skills != nil && time.Since(idx.lastScan) < idx.ttl {
		return
	}
	skills, ordered := scanDirs(idx.dirs)
	idx.skills = skills
	idx.ordered = ordered
	idx.lastScan = time.Now()
}

// Search returns skills matching query (case-insensitive) up to limit.
// An empty query returns all indexed skills sorted by name.
func (idx *Index) Search(query string, limit int) (total int, matches []SearchMatch) {
	idx.ensureLoaded(false)
	idx.mu.Lock()
	ordered := idx.ordered
	idx.mu.Unlock()

	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	q := strings.TrimSpace(strings.ToLower(query))
	if q == "" {
		total = len(ordered)
		n := min(limit, total)
		matches = make([]SearchMatch, 0, n)
		for i := 0; i < n; i++ {
			s := ordered[i]
			matches = append(matches, SearchMatch{Name: s.Name, Description: s.Description, Source: s.Source})
		}
		return total, matches
	}

	terms := strings.Fields(q)
	type scored struct {
		skill Skill
		score int
	}
	var hits []scored
	for _, s := range ordered {
		if sc := scoreSkill(s, q, terms); sc > 0 {
			hits = append(hits, scored{skill: s, score: sc})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].skill.Name < hits[j].skill.Name
	})

	total = len(hits)
	n := min(limit, total)
	matches = make([]SearchMatch, 0, n)
	for i := 0; i < n; i++ {
		s := hits[i].skill
		matches = append(matches, SearchMatch{Name: s.Name, Description: s.Description, Source: s.Source})
	}
	return total, matches
}

// Get returns a single skill by exact name (case-insensitive fallback).
func (idx *Index) Get(name string) (Skill, bool) {
	idx.ensureLoaded(false)
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if s, ok := idx.skills[name]; ok {
		return s, true
	}
	lower := strings.ToLower(name)
	for k, s := range idx.skills {
		if strings.ToLower(k) == lower {
			return s, true
		}
	}
	return Skill{}, false
}

// ReadFile reads a relative file inside the named skill directory, optionally
// slicing 1-based inclusive line numbers [startLine, endLine].
func (idx *Index) ReadFile(skillName, relPath string, startLine, endLine int) (string, error) {
	s, ok := idx.Get(skillName)
	if !ok {
		return "", fmt.Errorf("skill %q not found", skillName)
	}
	cleaned := filepath.Clean(relPath)
	if cleaned == "." || cleaned == "" || filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("invalid relative path %q", relPath)
	}
	full := filepath.Join(s.Dir, cleaned)
	rel, err := filepath.Rel(s.Dir, full)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("path %q escapes skill directory", relPath)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	text := string(data)
	if startLine <= 0 && endLine <= 0 {
		return text, nil
	}
	lines := strings.Split(text, "\n")
	if startLine <= 0 {
		startLine = 1
	}
	if endLine <= 0 || endLine > len(lines) {
		endLine = len(lines)
	}
	if startLine > endLine || startLine > len(lines) {
		return "", nil
	}
	return strings.Join(lines[startLine-1:endLine], "\n"), nil
}

func scanDirs(dirs []string) (map[string]Skill, []Skill) {
	skills := make(map[string]Skill)
	seenDirs := make(map[string]bool)
	for _, root := range dirs {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		if seenDirs[absRoot] {
			continue
		}
		seenDirs[absRoot] = true

		entries, err := os.ReadDir(absRoot)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			skillDir := filepath.Join(absRoot, entry.Name())
			skillFile := filepath.Join(skillDir, "SKILL.md")
			info, err := os.Stat(skillFile)
			if err != nil || info.IsDir() {
				continue
			}
			raw, err := os.ReadFile(skillFile)
			if err != nil {
				continue
			}
			s := parseSkill(entry.Name(), absRoot, skillDir, string(raw))
			if _, exists := skills[s.Name]; exists {
				continue // earlier directory wins
			}
			skills[s.Name] = s
		}
	}
	ordered := make([]Skill, 0, len(skills))
	for _, s := range skills {
		ordered = append(ordered, s)
	}
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].Name < ordered[j].Name
	})
	return skills, ordered
}

func parseSkill(dirName, source, skillDir, raw string) Skill {
	name, desc, body := parseFrontmatter(raw)
	if name == "" {
		name = dirName
	}
	return Skill{
		Name:        name,
		Description: desc,
		Source:      source,
		Dir:         skillDir,
		Body:        body,
		Sections:    parseSections(body),
		Files:       listSkillFiles(skillDir),
	}
}

func parseFrontmatter(raw string) (name, desc, body string) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", "", strings.TrimSpace(normalized)
	}
	rest := normalized[len("---\n"):]
	endIdx := strings.Index(rest, "\n---\n")
	if endIdx < 0 {
		if strings.HasSuffix(rest, "\n---") {
			endIdx = len(rest) - len("\n---")
			body = ""
		} else {
			return "", "", strings.TrimSpace(normalized)
		}
	} else {
		body = strings.TrimSpace(rest[endIdx+len("\n---\n"):])
	}
	var fm struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(rest[:endIdx]), &fm); err != nil {
		return "", "", strings.TrimSpace(normalized)
	}
	return strings.TrimSpace(fm.Name), strings.TrimSpace(fm.Description), body
}

func parseSections(body string) []Section {
	lines := strings.Split(body, "\n")
	var sections []Section
	var cur *Section
	var buf []string
	inFence := false

	flush := func() {
		if cur != nil {
			cur.Content = strings.TrimSpace(strings.Join(buf, "\n"))
			sections = append(sections, *cur)
			buf = nil
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
		}
		if !inFence {
			if level, title, ok := parseHeading(trimmed); ok {
				flush()
				cur = &Section{Level: level, Title: title}
				continue
			}
		}
		if cur != nil {
			buf = append(buf, line)
		}
	}
	flush()
	return sections
}

func parseHeading(line string) (int, string, bool) {
	if !strings.HasPrefix(line, "#") {
		return 0, "", false
	}
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level >= len(line) || line[level] != ' ' {
		return 0, "", false
	}
	title := strings.TrimSpace(line[level+1:])
	if title == "" {
		return 0, "", false
	}
	return level, title, true
}

func listSkillFiles(skillDir string) []string {
	var files []string
	_ = filepath.WalkDir(skillDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && path != skillDir {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(skillDir, path)
		if err != nil || rel == "SKILL.md" {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(files)
	return files
}

func scoreSkill(s Skill, fullQuery string, terms []string) int {
	name := strings.ToLower(s.Name)
	desc := strings.ToLower(s.Description)
	body := strings.ToLower(s.Body)

	if name == fullQuery {
		return 100
	}
	score := 0
	if strings.Contains(name, fullQuery) {
		score += 40
	}
	if strings.Contains(desc, fullQuery) {
		score += 25
	}
	matchedTerms := 0
	for _, t := range terms {
		termHit := false
		if strings.Contains(name, t) {
			score += 15
			termHit = true
		}
		if strings.Contains(desc, t) {
			score += 10
			termHit = true
		}
		if strings.Contains(body, t) {
			score += 2
			termHit = true
		}
		if termHit {
			matchedTerms++
		}
	}
	if len(terms) > 1 && matchedTerms == len(terms) {
		score += 15
	}
	return score
}
