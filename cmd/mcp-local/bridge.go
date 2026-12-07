package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/coma-toast/mcp-local/internal/bridge"
	"github.com/coma-toast/mcp-local/internal/oauth"
	"github.com/spf13/cobra"
)

func cmdBridge() *cobra.Command {
	var headers []string
	var timeout time.Duration
	var noOAuth, noLogin bool
	c := &cobra.Command{
		Use:   "bridge <url>",
		Short: "Bridge stdio JSON-RPC to a Streamable HTTP MCP server",
		Long: `Reads newline-delimited JSON-RPC from stdin, POSTs each message to <url> using the
MCP Streamable HTTP transport, and writes every server message to stdout as one line.
Used for hosts that only launch stdio servers (e.g. Claude Desktop). Logs go to stderr.

If the server forgets the session (HTTP 404, e.g. after a restart), the bridge replays the
client's initialize and retries, so the host never notices. --timeout bounds the wait for
response headers and any silence on a call's response stream; a long tool call that keeps
streaming is never cut off. When the bridge gives up on a request it tells the server
(notifications/cancelled) and returns a JSON-RPC error to the client.

OAuth: unless --header sets Authorization, the bridge sends the token cached by
` + "`mcp-local login`" + ` (~/.mcp-local/oauth), refreshes it before it expires, and on a 401 runs the
MCP OAuth flow (discovery, client registration, PKCE) in your browser. --no-login makes a
missing login an error instead; --no-oauth turns all of this off.`,
		Args: cobra.ExactArgs(1),
		Example: `  mcp-local bridge http://localhost:7821/mcp
  mcp-local bridge https://api.example.com/mcp --header "Authorization=Bearer $TOKEN"`,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			h := http.Header{}
			for _, kv := range headers {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || strings.TrimSpace(k) == "" {
					return fmt.Errorf("--header %q: want key=value", kv)
				}
				h.Add(strings.TrimSpace(k), strings.TrimSpace(v))
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			logger := log.New(os.Stderr, "mcp-local bridge: ", log.LstdFlags)
			var auth bridge.Authorizer
			if !noOAuth && h.Get("Authorization") == "" {
				auth = newOAuthManager(args[0], !noLogin, logger.Printf)
			}
			return bridge.Run(ctx, bridge.Options{
				URL:     args[0],
				Header:  h,
				Timeout: timeout,
				Stdin:   os.Stdin,
				Stdout:  os.Stdout,
				Log:     logger,
				Auth:    auth,
			})
		},
	}
	c.Flags().StringArrayVar(&headers, "header", nil, "extra HTTP header key=value (repeatable)")
	c.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "max wait for response headers, and max silence on a call's response stream")
	c.Flags().BoolVar(&noOAuth, "no-oauth", false, "never send or fetch OAuth tokens")
	c.Flags().BoolVar(&noLogin, "no-login", false, "use cached OAuth tokens only; don't open a browser to log in")
	return c
}

func newOAuthManager(serverURL string, interactive bool, logf func(string, ...any)) *oauth.Manager {
	return &oauth.Manager{
		ServerURL:   serverURL,
		Store:       oauth.DefaultStore(),
		Interactive: interactive,
		OpenBrowser: openURLInBrowser,
		Logf:        logf,
	}
}

// resolveMCPURL accepts a configured service name or an http(s) URL.
func resolveMCPURL(arg string) (string, error) {
	if strings.HasPrefix(arg, "http://") || strings.HasPrefix(arg, "https://") {
		return arg, nil
	}
	svc, err := mustConfig().ServiceNamed(arg)
	if err != nil {
		return "", err
	}
	u := strings.TrimSpace(svc.MCPURL)
	if u == "" && svc.Port > 0 {
		u = fmt.Sprintf("http://localhost:%d/mcp", svc.Port)
	}
	if u == "" {
		return "", fmt.Errorf("no mcp_url or port for %s", arg)
	}
	return u, nil
}

func cmdLogin() *cobra.Command {
	var scope string
	c := &cobra.Command{
		Use:   "login <service|url>",
		Short: "Log in to an OAuth-protected MCP server for the bridge",
		Long: `Runs the MCP OAuth flow in your browser (discovery, client registration, PKCE) and caches
the tokens in ~/.mcp-local/oauth (0600) for ` + "`mcp-local bridge`" + `, which refreshes them.`,
		Args:         cobra.ExactArgs(1),
		Example:      "  mcp-local login context\n  mcp-local login https://context.pants.taxi/mcp --scope \"openid email\"",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			u, err := resolveMCPURL(args[0])
			if err != nil {
				return err
			}
			m := newOAuthManager(u, true, func(f string, a ...any) { fmt.Fprintf(cmd.ErrOrStderr(), f+"\n", a...) })
			m.Scope = scope
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := m.Login(ctx); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Logged in to %s\n", u)
			return nil
		},
	}
	c.Flags().StringVar(&scope, "scope", "", "scopes to request (default: what the server asks for)")
	return c
}

func cmdLogout() *cobra.Command {
	return &cobra.Command{
		Use:          "logout <service|url>",
		Short:        "Forget the cached OAuth tokens for an MCP server",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			u, err := resolveMCPURL(args[0])
			if err != nil {
				return err
			}
			if err := oauth.DefaultStore().Delete(u); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Logged out of %s\n", u)
			return nil
		},
	}
}
