//go:build wasmqa

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"
)

// A dedicated loopback instance, isolated store and random test credentials.
// The credentials go only to the child via stdin. No notifier or external DB.
func TestSecurityBrowser(t *testing.T) {
	if os.Getenv("VELA_SECURITY_BROWSER") != "1" {
		t.Skip("requires local Chrome; mandatory in the security gate")
	}
	s, h, password := securityFixture(t)
	testLogin(t, h, "admin", password, false)
	content := rand.Text()
	put(t, s, Key{Namespace: "public", Group: "ops", DataID: "protected.txt"}, 0, content)
	_, err := s.addChannel("admin", "admin", "安全通知", "lark", webhookCredentials{URL: fixtureHook("open.larksuite.com")})
	mustOK(t, err)
	srv := httptest.NewServer(h)
	defer srv.Close()
	data, err := json.Marshal(map[string]string{"origin": srv.URL, "password": password, "content": content})
	mustOK(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "e2e/security.cjs")
	cmd.Stdin = bytes.NewReader(data)
	// The script reports only fixed stage identifiers, never captured HTML or responses.
	out, err := cmd.Output()
	if err != nil || string(bytes.TrimSpace(out)) != "PASS" {
		t.Fatalf("security browser: stage %q (exit %v)", bytes.TrimSpace(out), err)
	}
}
