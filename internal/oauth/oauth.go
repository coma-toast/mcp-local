// Package oauth implements the client side of MCP authorization (spec 2025-06-18) for
// mcp-local: protected-resource and authorization-server discovery, dynamic client
// registration (RFC 7591), the authorization code flow with PKCE (RFC 7636) on a loopback
// redirect, resource indicators (RFC 8707), refresh, and a per-server token cache.
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrLoginRequired means there is no usable token and interactive login is off.
var ErrLoginRequired = errors.New("login required")

// refreshMargin refreshes a token this long before it expires.
const refreshMargin = 60 * time.Second

// ResourceMetadata is OAuth 2.0 Protected Resource Metadata (RFC 9728).
type ResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

// ServerMetadata is OAuth 2.0 Authorization Server Metadata (RFC 8414).
type ServerMetadata struct {
	Issuer                        string   `json:"issuer"`
	AuthorizationEndpoint         string   `json:"authorization_endpoint"`
	TokenEndpoint                 string   `json:"token_endpoint"`
	RegistrationEndpoint          string   `json:"registration_endpoint"`
	CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
}

// Record is what the cache keeps per MCP server. It holds secrets: the file is 0600.
type Record struct {
	ServerURL    string         `json:"server_url"`
	Resource     string         `json:"resource"`
	Server       ServerMetadata `json:"authorization_server"`
	Scope        string         `json:"scope,omitempty"`
	ClientID     string         `json:"client_id,omitempty"`
	ClientSecret string         `json:"client_secret,omitempty"`
	RedirectURI  string         `json:"redirect_uri,omitempty"`
	AccessToken  string         `json:"access_token,omitempty"`
	RefreshToken string         `json:"refresh_token,omitempty"`
	TokenType    string         `json:"token_type,omitempty"`
	Expiry       time.Time      `json:"expiry,omitempty"`
}

func (r *Record) valid(now time.Time) bool {
	return r.AccessToken != "" && (r.Expiry.IsZero() || now.Add(refreshMargin).Before(r.Expiry))
}

// Store keeps one Record per MCP server URL under Dir.
type Store struct{ Dir string }

// DefaultStore is ~/.mcp-local/oauth.
func DefaultStore() Store {
	home, _ := os.UserHomeDir()
	return Store{Dir: filepath.Join(home, ".mcp-local", "oauth")}
}

func (s Store) path(serverURL string) string {
	sum := sha256.Sum256([]byte(normalize(serverURL)))
	return filepath.Join(s.Dir, hex.EncodeToString(sum[:8])+".json")
}

// Load returns the cached record, or nil when there is none.
func (s Store) Load(serverURL string) (*Record, error) {
	b, err := os.ReadFile(s.path(serverURL))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("token cache %s: %w", s.path(serverURL), err)
	}
	return &r, nil
}

// Save writes the record atomically with 0600 permissions.
func (s Store) Save(r *Record) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".tok-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path(r.ServerURL))
}

// Delete removes the cached record (logout). Missing is not an error.
func (s Store) Delete(serverURL string) error {
	err := os.Remove(s.path(serverURL))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func normalize(u string) string { return strings.TrimRight(strings.TrimSpace(u), "/") }

// Manager hands out access tokens for one MCP server, refreshing or logging in as needed.
// It is safe for concurrent use.
type Manager struct {
	ServerURL    string
	Store        Store
	HTTP         *http.Client
	Interactive  bool                   // run the browser login when no token can be refreshed
	Scope        string                 // requested scope; empty = from the server's challenge or metadata
	OpenBrowser  func(url string) error // nil = print the URL only
	Logf         func(string, ...any)
	LoginTimeout time.Duration // how long to wait for the browser redirect (default 5m)
	Now          func() time.Time

	mu  sync.Mutex
	rec *Record
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) logf(f string, a ...any) {
	if m.Logf != nil {
		m.Logf(f, a...)
	}
}

func (m *Manager) http() *http.Client {
	if m.HTTP != nil {
		return m.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (m *Manager) load() (*Record, error) {
	if m.rec != nil {
		return m.rec, nil
	}
	r, err := m.Store.Load(m.ServerURL)
	if err != nil {
		return nil, err
	}
	m.rec = r
	return r, nil
}

// Token returns a cached access token, refreshed if it is about to expire. It returns ""
// (and no error) when nothing is cached yet: the request goes out unauthenticated and a 401
// leads to Unauthorized.
func (m *Manager) Token(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.load()
	if err != nil || r == nil || r.AccessToken == "" {
		return "", err
	}
	if r.valid(m.now()) {
		return r.AccessToken, nil
	}
	if r.RefreshToken != "" {
		if err := m.refresh(ctx, r); err == nil {
			return r.AccessToken, nil
		} else {
			m.logf("oauth: refresh failed: %v", err)
		}
	}
	return "", nil
}

// Unauthorized handles a 401 for a request sent with token sent (may be ""). It refreshes,
// or logs in when Interactive, and reports whether the request should be retried.
func (m *Manager) Unauthorized(ctx context.Context, sent, wwwAuthenticate string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.load()
	if err != nil {
		return false, err
	}
	// Another request already got a new token.
	if r != nil && r.AccessToken != "" && r.AccessToken != sent && r.valid(m.now()) {
		return true, nil
	}
	if r != nil && r.RefreshToken != "" && r.Server.TokenEndpoint != "" {
		if err := m.refresh(ctx, r); err == nil {
			return true, nil
		} else {
			m.logf("oauth: refresh failed: %v", err)
		}
	}
	if !m.Interactive {
		return false, fmt.Errorf("%w for %s: run `mcp-local login %s`", ErrLoginRequired, m.ServerURL, m.ServerURL)
	}
	if err := m.login(ctx, wwwAuthenticate); err != nil {
		return false, err
	}
	return true, nil
}

// Login runs the browser login now, even if a token is cached.
func (m *Manager) Login(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.load(); err != nil {
		return err
	}
	return m.login(ctx, "")
}

func (m *Manager) login(ctx context.Context, wwwAuthenticate string) error {
	prm, err := DiscoverResource(ctx, m.http(), m.ServerURL, wwwAuthenticate)
	if err != nil {
		return err
	}
	if len(prm.AuthorizationServers) == 0 {
		return fmt.Errorf("oauth: %s names no authorization server", m.ServerURL)
	}
	asm, err := DiscoverServer(ctx, m.http(), prm.AuthorizationServers[0])
	if err != nil {
		return err
	}
	scope := m.Scope
	if scope == "" {
		scope = challengeParam(wwwAuthenticate, "scope")
	}
	if scope == "" {
		scope = strings.Join(prm.ScopesSupported, " ")
	}
	rec := m.rec
	if rec == nil || rec.Server.Issuer != asm.Issuer || rec.Server.TokenEndpoint != asm.TokenEndpoint {
		rec = &Record{}
	}
	rec.ServerURL, rec.Resource, rec.Server, rec.Scope = m.ServerURL, resourceOf(prm, m.ServerURL), *asm, scope

	ln, err := listenLoopback(rec.RedirectURI)
	if err != nil {
		return err
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)
	if rec.ClientID == "" || rec.RedirectURI != redirect {
		if asm.RegistrationEndpoint == "" {
			return fmt.Errorf("oauth: %s has no registration endpoint and no client is configured", asm.Issuer)
		}
		id, secret, err := register(ctx, m.http(), asm.RegistrationEndpoint, redirect)
		if err != nil {
			return err
		}
		rec.ClientID, rec.ClientSecret, rec.RedirectURI = id, secret, redirect
	}

	verifier := randomString(32)
	state := randomString(16)
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {rec.ClientID},
		"redirect_uri":          {redirect},
		"code_challenge":        {s256(verifier)},
		"code_challenge_method": {"S256"},
		"state":                 {state},
		"resource":              {rec.Resource},
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	authURL := asm.AuthorizationEndpoint
	if strings.Contains(authURL, "?") {
		authURL += "&" + q.Encode()
	} else {
		authURL += "?" + q.Encode()
	}
	m.logf("oauth: log in to %s in your browser: %s", m.ServerURL, authURL)
	if m.OpenBrowser != nil {
		if err := m.OpenBrowser(authURL); err != nil {
			m.logf("oauth: could not open a browser (%v); open the URL above", err)
		}
	}
	timeout := m.LoginTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	code, err := awaitCode(ctx, ln, state, asm.Issuer, timeout)
	if err != nil {
		return err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirect},
		"code_verifier": {verifier},
		"resource":      {rec.Resource},
	}
	if err := m.tokenRequest(ctx, rec, form); err != nil {
		return err
	}
	m.rec = rec
	m.logf("oauth: logged in to %s", m.ServerURL)
	return nil
}

func (m *Manager) refresh(ctx context.Context, r *Record) error {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {r.RefreshToken},
		"resource":      {r.Resource},
	}
	return m.tokenRequest(ctx, r, form)
}

// tokenRequest posts to the token endpoint and stores the result in r and the cache.
func (m *Manager) tokenRequest(ctx context.Context, r *Record, form url.Values) error {
	form.Set("client_id", r.ClientID)
	if r.ClientSecret != "" {
		form.Set("client_secret", r.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.Server.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := m.http().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var tr struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		TokenType        string `json:"token_type"`
		ExpiresIn        int64  `json:"expires_in"`
		Scope            string `json:"scope"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &tr)
	if resp.StatusCode != http.StatusOK || tr.AccessToken == "" {
		msg := tr.Error
		if tr.ErrorDescription != "" {
			msg += ": " + tr.ErrorDescription
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		if form.Get("grant_type") == "refresh_token" {
			r.RefreshToken = "" // don't retry a refresh token the server rejected
			r.AccessToken = ""
			_ = m.Store.Save(r)
		}
		return fmt.Errorf("oauth: token endpoint: %s", msg)
	}
	r.AccessToken, r.TokenType = tr.AccessToken, tr.TokenType
	if tr.RefreshToken != "" {
		r.RefreshToken = tr.RefreshToken
	}
	if tr.Scope != "" {
		r.Scope = tr.Scope
	}
	r.Expiry = time.Time{}
	if tr.ExpiresIn > 0 {
		r.Expiry = m.now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
	return m.Store.Save(r)
}

// DiscoverResource finds the server's Protected Resource Metadata: the URL in the 401's
// WWW-Authenticate resource_metadata, else the path-specific then root well-known URL.
func DiscoverResource(ctx context.Context, hc *http.Client, serverURL, wwwAuthenticate string) (*ResourceMetadata, error) {
	u, err := url.Parse(serverURL)
	if err != nil {
		return nil, err
	}
	var candidates []string
	if v := challengeParam(wwwAuthenticate, "resource_metadata"); v != "" {
		candidates = append(candidates, v)
	}
	base := u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource"
	if p := strings.TrimRight(u.Path, "/"); p != "" {
		candidates = append(candidates, base+p)
	}
	candidates = append(candidates, base)
	var lastErr error
	for _, c := range candidates {
		var prm ResourceMetadata
		if lastErr = getJSON(ctx, hc, c, &prm); lastErr == nil && len(prm.AuthorizationServers) > 0 {
			return &prm, nil
		}
	}
	return nil, fmt.Errorf("oauth: no protected resource metadata for %s: %v", serverURL, lastErr)
}

// DiscoverServer fetches Authorization Server Metadata (RFC 8414, then OpenID Connect).
func DiscoverServer(ctx context.Context, hc *http.Client, issuer string) (*ServerMetadata, error) {
	u, err := url.Parse(issuer)
	if err != nil {
		return nil, err
	}
	root := u.Scheme + "://" + u.Host
	p := strings.TrimRight(u.Path, "/")
	candidates := []string{
		root + "/.well-known/oauth-authorization-server" + p,
		root + "/.well-known/openid-configuration" + p,
	}
	if p != "" {
		candidates = append(candidates, root+p+"/.well-known/openid-configuration")
	}
	var lastErr error
	for _, c := range candidates {
		var md ServerMetadata
		if lastErr = getJSON(ctx, hc, c, &md); lastErr == nil && md.AuthorizationEndpoint != "" && md.TokenEndpoint != "" {
			if md.Issuer == "" {
				md.Issuer = issuer
			}
			return &md, nil
		}
	}
	return nil, fmt.Errorf("oauth: no authorization server metadata for %s: %v", issuer, lastErr)
}

func register(ctx context.Context, hc *http.Client, endpoint, redirect string) (string, string, error) {
	body, _ := json.Marshal(map[string]any{
		"client_name":                "mcp-local",
		"redirect_uris":              []string{redirect},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(b, &out); err != nil || resp.StatusCode/100 != 2 || out.ClientID == "" {
		return "", "", fmt.Errorf("oauth: client registration: HTTP %d", resp.StatusCode)
	}
	return out.ClientID, out.ClientSecret, nil
}

// listenLoopback reuses the port of a previously registered redirect when it is free, so
// the registered client stays valid; otherwise it takes any free port.
func listenLoopback(prevRedirect string) (net.Listener, error) {
	if u, err := url.Parse(prevRedirect); err == nil && u.Port() != "" {
		if ln, err := net.Listen("tcp", "127.0.0.1:"+u.Port()); err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

func awaitCode(ctx context.Context, ln net.Listener, state, issuer string, timeout time.Duration) (string, error) {
	type result struct {
		code string
		err  error
	}
	ch := make(chan result, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		var res result
		switch {
		case q.Get("state") != state:
			res.err = errors.New("oauth: callback state mismatch")
		case q.Get("iss") != "" && issuer != "" && normalize(q.Get("iss")) != normalize(issuer):
			res.err = errors.New("oauth: callback issuer mismatch")
		case q.Get("error") != "":
			res.err = fmt.Errorf("oauth: authorization denied: %s %s", q.Get("error"), q.Get("error_description"))
		case q.Get("code") == "":
			res.err = errors.New("oauth: callback without a code")
		default:
			res.code = q.Get("code")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if res.err != nil {
			fmt.Fprint(w, "<p>mcp-local login failed. You can close this tab.</p>")
		} else {
			fmt.Fprint(w, "<p>mcp-local is logged in. You can close this tab.</p>")
		}
		select {
		case ch <- res:
		default:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case res := <-ch:
		return res.code, res.err
	case <-t.C:
		return "", fmt.Errorf("oauth: no browser login within %s", timeout)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// challengeParam reads one auth-param from a WWW-Authenticate header (Bearer k="v", ...).
func challengeParam(h, key string) string {
	for _, part := range splitParams(h) {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		if i := strings.LastIndex(k, " "); i >= 0 { // "Bearer resource_metadata"
			k = k[i+1:]
		}
		if k == key {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return ""
}

// splitParams splits on commas outside quotes.
func splitParams(h string) []string {
	var out []string
	var b strings.Builder
	inQ := false
	for _, r := range h {
		switch {
		case r == '"':
			inQ = !inQ
			b.WriteRune(r)
		case r == ',' && !inQ:
			out = append(out, b.String())
			b.Reset()
		default:
			b.WriteRune(r)
		}
	}
	return append(out, b.String())
}

func resourceOf(prm *ResourceMetadata, serverURL string) string {
	if prm.Resource != "" {
		return prm.Resource
	}
	return serverURL
}

func getJSON(ctx context.Context, hc *http.Client, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %d", u, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
