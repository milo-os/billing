// SPDX-License-Identifier: AGPL-3.0-only

package main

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
		{"0.7.4", "datumctl-billing/0.7.4"},
		{"0.8.0-SNAPSHOT+abc_123", "datumctl-billing/0.8.0-SNAPSHOT+abc_123"},
		{"1.0 (local)/x", "datumctl-billing/1.0localx"},
		{"", "datumctl-billing/dev"},
		{" / ", "datumctl-billing/dev"},
	} {
		if got := userAgent(tc.version); got != tc.want+platform {
			t.Errorf("userAgent(%q) = %q, want %q", tc.version, got, tc.want+platform)
		}
	}
}

func TestDatumClientSendsUserAgent(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(server.Close)

	t.Setenv("DATUM_API_HOST", server.URL)
	t.Setenv("DATUM_CREDENTIALS_HELPER", "datumctl")
	c, err := newDatumClient()
	if err != nil {
		t.Fatal(err)
	}
	// The real token comes from running datumctl.
	c.(*datumClient).client.Token = func() (string, error) { return "token", nil }

	if _, err := c.listMeterDefinitions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := userAgent(pluginVersion); got != want {
		t.Errorf("User-Agent = %q, want %q", got, want)
	}
}
