package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/coma-toast/mcp-local/internal/mgr/agents"
	"github.com/coma-toast/mcp-local/internal/skillsmcp"
	"github.com/spf13/cobra"
)

func addSkillsMCP() {
	var dirs []string
	cmd := &cobra.Command{
		Use:   "skills-mcp",
		Short: "Run a read-only stdio MCP server for on-demand SKILL.md loading",
		Long: `Indexes local SKILL.md directories (by default .agents/skills, ~/.agents/skills,
~/.claude/skills, and ~/.gemini/config/skills) and serves search_skills, get_skill,
and get_skill_file over stdio JSON-RPC 2.0.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Keep stdout exclusively for JSON-RPC frames; redirect stray fmt.Print* to stderr.
			mcpOut := os.Stdout
			os.Stdout = os.Stderr
			agents.Warn = os.Stderr
			defer func() { os.Stdout = mcpOut }()

			ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer cancel()
			idx := skillsmcp.NewIndex(dirs)
			return skillsmcp.NewServer(version, idx).Serve(ctx, os.Stdin, mcpOut)
		},
	}
	cmd.Flags().StringSliceVar(&dirs, "dir", nil, "Skill root directory to index (repeatable; overrides default directories)")
	rootCmd.AddCommand(cmd)
}
