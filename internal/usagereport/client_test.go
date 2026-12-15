// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
)

func TestUserAgent(t *testing.T) {
	platform := " (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
	for _, tc := range []struct{ version, want string }{
		{"v0.7.4", "example/v0.7.4"},
		{"0.8.0-SNAPSHOT+abc_123", "example/0.8.0-SNAPSHOT+abc_123"},
		{"1.0 (local)/x", "example/1.0localx"},
		{"", "example/dev"},
		{" / ", "example/dev"},
	} {
		if got := UserAgent("example", tc.version); got != tc.want+platform {
			t.Errorf("UserAgent(%q) = %q, want %q", tc.version, got, tc.want+platform)
		}
	}
}

func TestClientUserAgent(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)

	c := &Client{
		BaseURL: server.URL,
		HTTP:    server.Client(),
		Token:   func() (string, error) { return "token", nil },
	}
	var out struct{}
	if err := c.Do(context.Background(), http.MethodGet, "/", nil, &out); err != nil {
		t.Fatal(err)
	}
	// Unset, the client names nobody: the transport's own value goes out.
	if want := "Go-http-client/1.1"; got != want {
		t.Errorf("User-Agent = %q, want %q", got, want)
	}

	c.UserAgent = "example/1.2.3"
	if err := c.Do(context.Background(), http.MethodGet, "/", nil, &out); err != nil {
		t.Fatal(err)
	}
	if got != c.UserAgent {
		t.Errorf("User-Agent = %q, want %q", got, c.UserAgent)
	}
}
