package main

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/nacos-group/nacos-sdk-go/util"
)

// Exercise the official SDK's form encoding, MD5 polling and callback dispatch
// entirely in memory. No listener or network connection is needed.
func TestSDKFlow(t *testing.T) {
	setTestEnv(t)
	tmp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(name, tmp)
	}
	var mu sync.Mutex
	var id, content string
	var deleted bool
	const configs = "/nacos/v1/cs/configs"
	direct := transportFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		form := r.URL.Query()
		if r.Body != nil {
			defer r.Body.Close()
			body, _ := io.ReadAll(r.Body)
			form, _ = url.ParseQuery(string(body))
		}
		if r.URL.Path == loginPath && r.Method == "POST" && form.Get("username") == "test" && form.Get("password") == "synthetic+&=" {
			return reply(200, `{"accessToken":"synthetic","tokenTtl":3600}`), nil
		}
		if form.Get("tenant") != namespace || form.Get("accessToken") != "synthetic" {
			return reply(403, ""), nil
		}
		if r.URL.Path == configs+"/listener" && r.Method == "POST" {
			fields := strings.Split(strings.TrimSuffix(form.Get("Listening-Configs"), "\x01"), "\x02")
			if len(fields) != 4 || fields[0] != id || fields[1] != group || fields[3] != namespace {
				return reply(400, ""), nil
			}
			if fields[2] != util.Md5(content) {
				return reply(200, url.QueryEscape(id+"\x02"+group+"\x02"+namespace+"\x01")), nil
			}
			return reply(200, ""), nil
		}
		if id == "" && r.Method == "POST" {
			id = form.Get("dataId")
		}
		if r.URL.Path != configs || form.Get("group") != group || form.Get("dataId") != id || id == "" {
			return reply(400, ""), nil
		}
		switch r.Method {
		case "GET":
			if deleted {
				return reply(404, ""), nil
			}
			return reply(200, content), nil
		case "POST":
			content = form.Get("content")
			return reply(200, "true"), nil
		case "DELETE":
			deleted = true
			return reply(200, "true"), nil
		}
		return reply(405, ""), nil
	})
	if err := run(direct); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !deleted || content != "updated" {
		t.Fatal("update or delete missing")
	}
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
		t.Fatal("temporary files left behind")
	}
}
