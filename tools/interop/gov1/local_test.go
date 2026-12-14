package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func setTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv("NACOS_ADDR", "127.0.0.1:18848")
	t.Setenv("NACOS_NAMESPACE", "sdk-test")
	t.Setenv("NACOS_USERNAME", "test")
	t.Setenv("NACOS_PASSWORD", "synthetic+&=")
}

func TestScope(t *testing.T) {
	setTestEnv(t)
	if port, err := settings(); err != nil || port != 18848 {
		t.Fatal("valid scope rejected")
	}
	for _, addr := range []string{"", "localhost:80", "[::1]:80", "127.0.0.1:0", "127.0.0.1:64536", "127.0.0.1:80/path", "192.0.2.1:80"} {
		t.Setenv("NACOS_ADDR", addr)
		if _, err := settings(); err == nil {
			t.Fatal("invalid address accepted")
		}
	}
	for _, key := range []string{"NACOS_NAMESPACE", "NACOS_USERNAME", "NACOS_PASSWORD"} {
		setTestEnv(t)
		t.Setenv(key, "")
		if _, err := settings(); err == nil {
			t.Fatalf("missing %s accepted", key)
		}
	}
	one, e1 := newDataID()
	two, e2 := newDataID()
	if e1 != nil || e2 != nil || one == two {
		t.Fatal("dataId generation failed")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestTransport(t *testing.T) {
	const addr = "127.0.0.1:18848"
	calls := 0
	body := `{}`
	guard := &localTransport{addr: addr, direct: transportFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return reply(200, body), nil
	})}
	for _, url := range []string{"http://192.0.2.1:18848/", "http://127.0.0.1:18849/", "https://" + addr} {
		req, _ := http.NewRequest("GET", url, nil)
		if _, err := guard.RoundTrip(req); err == nil || calls != 0 {
			t.Fatal("unexpected target reached transport")
		}
	}
	req, _ := http.NewRequest("POST", "http://"+addr+loginPath, nil)
	req.Response = &http.Response{StatusCode: 307}
	if _, err := guard.RoundTrip(req); err == nil || calls != 0 {
		t.Fatal("redirect reached transport")
	}
	req.Response = nil
	if _, err := guard.RoundTrip(req); err == nil || guard.loggedIn.Load() {
		t.Fatal("invalid login response accepted")
	}
	body = `{"accessToken":"synthetic","tokenTtl":3600}`
	resp, err := guard.RoundTrip(req)
	if err != nil || !guard.loggedIn.Load() {
		t.Fatal("valid login response rejected")
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != body {
		t.Fatal("login reply changed")
	}
}
