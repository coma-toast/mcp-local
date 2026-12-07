package bridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeAuth struct {
	mu           sync.Mutex
	token        string
	next         string
	unauthorized int
	challenge    string
	fail         error
}

func (a *fakeAuth) Token(context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.token, nil
}

func (a *fakeAuth) Unauthorized(_ context.Context, _ string, challenge string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.unauthorized++
	a.challenge = challenge
	if a.fail != nil {
		return false, a.fail
	}
	a.token = a.next
	return true, nil
}

func authServer(t *testing.T, valid string, seen *[]string) *httptest.Server {
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*seen = append(*seen, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+valid {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="x"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(HeaderSessionID, "s1")
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const authInitMsg = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`

func TestPostRetriesOnceAfterAuthorizerLogsIn(t *testing.T) {
	var seen []string
	srv := authServer(t, "good", &seen)
	a := &fakeAuth{next: "good"}
	c := &Client{URL: srv.URL, Auth: a}
	var got []string
	err := c.Post(context.Background(), []byte(authInitMsg), func(b []byte) error { got = append(got, string(b)); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if a.unauthorized != 1 || a.challenge != `Bearer resource_metadata="x"` {
		t.Errorf("unauthorized=%d challenge=%q", a.unauthorized, a.challenge)
	}
	if len(seen) != 2 || seen[0] != "" || seen[1] != "Bearer good" {
		t.Errorf("Authorization headers sent = %q", seen)
	}
	if len(got) != 1 {
		t.Errorf("emitted %d messages", len(got))
	}
}

func TestPostSendsCachedTokenWithoutA401(t *testing.T) {
	var seen []string
	srv := authServer(t, "good", &seen)
	a := &fakeAuth{token: "good"}
	c := &Client{URL: srv.URL, Auth: a}
	if err := c.Post(context.Background(), []byte(authInitMsg), func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if a.unauthorized != 0 || len(seen) != 1 {
		t.Errorf("unauthorized=%d requests=%d", a.unauthorized, len(seen))
	}
}

func TestPostReportsLoginFailure(t *testing.T) {
	var seen []string
	srv := authServer(t, "good", &seen)
	a := &fakeAuth{fail: errors.New("login required")}
	c := &Client{URL: srv.URL, Auth: a}
	err := c.Post(context.Background(), []byte(authInitMsg), func([]byte) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "login required") {
		t.Fatalf("err = %v", err)
	}
}

func TestExplicitAuthorizationHeaderSkipsAuthorizer(t *testing.T) {
	var seen []string
	srv := authServer(t, "good", &seen)
	a := &fakeAuth{token: "other", next: "good"}
	c := &Client{URL: srv.URL, Auth: a, Header: http.Header{"Authorization": {"Bearer bad"}}}
	err := c.Post(context.Background(), []byte(authInitMsg), func([]byte) error { return nil })
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v, want a plain 401", err)
	}
	if a.unauthorized != 0 || seen[0] != "Bearer bad" {
		t.Errorf("unauthorized=%d sent=%q", a.unauthorized, seen)
	}
}
