package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer is one host acting as MCP resource and authorization server, like
// context.pants.taxi.
type fakeServer struct {
	*httptest.Server
	t *testing.T

	mu           sync.Mutex
	challenge    map[string]string // code -> PKCE challenge
	redirects    map[string]string // client_id -> registered redirect
	tokens       map[string]bool   // valid access tokens
	refreshes    int
	registered   int
	lastResource string
	lastScope    string
	issued       int
	expiresIn    int
}

func newFake(t *testing.T) *fakeServer {
	f := &fakeServer{t: t, challenge: map[string]string{}, redirects: map[string]string{}, tokens: map[string]bool{}, expiresIn: 3600}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"resource":              f.URL,
			"authorization_servers": []string{f.URL},
			"scopes_supported":      []string{"jira", "github"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 f.URL,
			"authorization_endpoint": f.URL + "/oauth/authorize",
			"token_endpoint":         f.URL + "/oauth/token",
			"registration_endpoint":  f.URL + "/oauth/register",
		})
	})
	mux.HandleFunc("/oauth/register", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			RedirectURIs []string `json:"redirect_uris"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.registered++
		id := fmt.Sprintf("client-%d", f.registered)
		f.redirects[id] = req.RedirectURIs[0]
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"client_id": id})
	})
	mux.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		if f.redirects[q.Get("client_id")] != q.Get("redirect_uri") {
			f.mu.Unlock()
			http.Error(w, "bad redirect", http.StatusBadRequest)
			return
		}
		if q.Get("code_challenge_method") != "S256" {
			f.mu.Unlock()
			http.Error(w, "need S256", http.StatusBadRequest)
			return
		}
		code := fmt.Sprintf("code-%d", len(f.challenge)+1)
		f.challenge[code] = q.Get("code_challenge")
		f.lastResource, f.lastScope = q.Get("resource"), q.Get("scope")
		f.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state"))+"&iss="+url.QueryEscape(f.URL), http.StatusFound)
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge[r.Form.Get("code")] {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
		case "refresh_token":
			if r.Form.Get("refresh_token") != "refresh-good" {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			f.refreshes++
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.issued++
		tok := fmt.Sprintf("access-%d", f.issued)
		f.tokens[tok] = true
		json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "refresh_token": "refresh-good", "token_type": "Bearer", "expires_in": f.expiresIn})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		f.mu.Lock()
		ok := f.tokens[tok]
		f.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+f.URL+`/.well-known/oauth-protected-resource/mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

// browser follows the authorization URL like a user who approves the login.
func browser(u string) error {
	go func() {
		resp, err := http.Get(u)
		if err == nil {
			resp.Body.Close()
		}
	}()
	return nil
}

func newManager(t *testing.T, f *fakeServer) *Manager {
	return &Manager{ServerURL: f.URL + "/mcp", Store: Store{Dir: t.TempDir()}, Interactive: true, OpenBrowser: browser, LoginTimeout: 10 * time.Second}
}

func TestLoginStoresTokenWithPKCEAndResource(t *testing.T) {
	f := newFake(t)
	m := newManager(t, f)
	if err := m.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	tok, err := m.Token(context.Background())
	if err != nil || tok != "access-1" {
		t.Fatalf("token = %q, %v", tok, err)
	}
	if f.lastResource != f.URL {
		t.Errorf("resource = %q, want %q", f.lastResource, f.URL)
	}
	if f.lastScope != "jira github" {
		t.Errorf("scope = %q, want scopes_supported", f.lastScope)
	}
	fi, err := os.Stat(m.Store.path(m.ServerURL))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("cache mode = %v, want 0600", fi.Mode().Perm())
	}
	// A fresh manager (a new bridge process) reads the cache.
	m2 := &Manager{ServerURL: m.ServerURL, Store: m.Store}
	if tok, _ := m2.Token(context.Background()); tok != "access-1" {
		t.Errorf("cached token = %q", tok)
	}
}

func TestTokenRefreshesBeforeExpiry(t *testing.T) {
	f := newFake(t)
	m := newManager(t, f)
	if err := m.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	tok, err := m.Token(context.Background())
	if err != nil || tok != "access-2" {
		t.Fatalf("token = %q, %v; want refreshed access-2", tok, err)
	}
	if f.refreshes != 1 {
		t.Errorf("refreshes = %d", f.refreshes)
	}
}

func TestUnauthorizedWithoutLoginNonInteractive(t *testing.T) {
	f := newFake(t)
	m := newManager(t, f)
	m.Interactive = false
	retry, err := m.Unauthorized(context.Background(), "", "")
	if retry || !errors.Is(err, ErrLoginRequired) {
		t.Fatalf("retry=%v err=%v; want ErrLoginRequired", retry, err)
	}
}

func TestUnauthorizedLogsInFromChallenge(t *testing.T) {
	f := newFake(t)
	m := newManager(t, f)
	ch := `Bearer resource_metadata="` + f.URL + `/.well-known/oauth-protected-resource/mcp", scope="jira"`
	retry, err := m.Unauthorized(context.Background(), "", ch)
	if err != nil || !retry {
		t.Fatalf("retry=%v err=%v", retry, err)
	}
	if f.lastScope != "jira" {
		t.Errorf("scope = %q, want the challenge's scope", f.lastScope)
	}
	// A second login reuses the registered client and its redirect port.
	if err := m.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.registered != 1 {
		t.Errorf("registered %d clients, want 1", f.registered)
	}
}

func TestRejectedRefreshFallsBackToLogin(t *testing.T) {
	f := newFake(t)
	m := newManager(t, f)
	if err := m.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.rec.RefreshToken = "revoked"
	m.rec.AccessToken = "stale"
	retry, err := m.Unauthorized(context.Background(), "stale", "")
	if err != nil || !retry {
		t.Fatalf("retry=%v err=%v", retry, err)
	}
	if tok, _ := m.Token(context.Background()); !strings.HasPrefix(tok, "access-") || tok == "stale" {
		t.Errorf("token after re-login = %q", tok)
	}
}

func TestChallengeParam(t *testing.T) {
	h := `Bearer realm="x, y", resource_metadata="https://a/b", scope="a b"`
	if got := challengeParam(h, "resource_metadata"); got != "https://a/b" {
		t.Errorf("resource_metadata = %q", got)
	}
	if got := challengeParam(h, "scope"); got != "a b" {
		t.Errorf("scope = %q", got)
	}
	if got := challengeParam("", "scope"); got != "" {
		t.Errorf("empty = %q", got)
	}
}

func TestLogoutDeletesCache(t *testing.T) {
	f := newFake(t)
	m := newManager(t, f)
	if err := m.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Store.Delete(m.ServerURL); err != nil {
		t.Fatal(err)
	}
	if r, _ := m.Store.Load(m.ServerURL); r != nil {
		t.Error("cache still present after logout")
	}
}
