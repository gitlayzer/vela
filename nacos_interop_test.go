//go:build wasmqa

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// External probes run only in the isolated test build, against a fresh random
// loopback port pair. Credentials never appear in arguments or the release.
var runSDK = flag.Bool("sdk-interop", false, "run the SDK test executable after -- against a disposable configuration server")

func TestNacosExternal(t *testing.T) {
	if !*runSDK {
		t.Skip("explicit SDK executable required")
	}
	args := flag.Args()
	if len(args) == 0 {
		t.Fatal("missing test executable")
	}
	s := storeFor(t)
	h := handlerFor(s)
	const ns = "sdk-test"
	mustOK(t, s.addSpace(Space{ID: ns, Name: "SDK integration"}))
	name := "sdk-publisher"
	password := rand.Text()
	sdkTestUser(t, h, name, password, "publisher", []string{ns, "public"})
	g := newNacosGateway(s, true, true, 100)
	g.direct = newDirectSessions()
	endpoint := testNacosEndpoint(t, g)
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.WaitDelay = 4 * time.Second
	cmd.Env = sdkEnvironment(endpoint, name, password)
	out, e := cmd.CombinedOutput()
	clean := strings.ReplaceAll(string(out), password, "[redacted]")
	clean = regexp.MustCompile(`(?:nc1_|vs1_|vela_)[a-zA-Z0-9_=-]+`).ReplaceAllString(clean, "[redacted]")
	rows, err := s.history(nil, ns, 0)
	mustOK(t, err)
	t.Logf("observed %d configuration revisions in the test namespace", len(rows))
	for _, line := range strings.Split(clean, "\n") {
		if strings.HasPrefix(line, "PASS ") || strings.Contains(line, " PASS ") || strings.Contains(line, " SKIP ") || strings.Contains(line, "OK load |") {
			t.Log(strings.TrimSpace(line))
		}
	}
	if e != nil {
		if len(clean) > 2800 {
			clean = clean[len(clean)-2800:]
		}
		t.Fatalf("SDK client failed (%v): %s", e, clean)
	}
	if len(rows) < 2 || !rows[0].Deleted {
		t.Fatal("missing publish or final deletion in target namespace")
	}
	for _, rev := range rows {
		if rev.Author != name || rev.Group != "DEFAULT_GROUP" || rev.Note != "Nacos SDK" {
			t.Fatal("unexpected revision owner, group or source")
		}
	}
}
func sdkTestUser(t *testing.T, h http.Handler, name, password, role string, spaces []string) {
	t.Helper()
	var v newAccount
	r := accessCall(t, h, "POST", "/v1/users", testAdmin, bodyJSON(Principal{Name: name, Role: role, Spaces: spaces}), 201)
	mustOK(t, json.Unmarshal(r.Body.Bytes(), &v))
	temp := testLogin(t, h, name, v.TemporaryPassword, true)
	changeSecret(t, h, temp, v.TemporaryPassword, password, 204)
}
func testNacosEndpoint(t *testing.T, g *nacosGateway) string {
	t.Helper()
	l := nacosTestSockets(t, "127.0.0.1:0")
	done := make(chan error, 2)
	stop, e := g.serve(t.Context(), l, "", "", done)
	mustOK(t, e)
	t.Cleanup(func() {
		stop()
		for range 2 {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("listener shutdown timeout")
			}
		}
	})
	return l.httpLn.Addr().String()
}
