package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func accessCall(t *testing.T, h http.Handler, method, route, credential, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, method, route, strings.NewReader(body))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/json")
	if credential != "" {
		r.Header.Set("Authorization", "Bearer "+credential)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: status %d, want %d", method, route, w.Code, want)
	}
	return w
}

type testGrant struct {
	tokenInfo
	Token string `json:"token"`
}

func accessMint(t *testing.T, h http.Handler, name, role string, spaces []string, expires *time.Time) testGrant {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": name, "role": role, "spaces": spaces, "expiresAt": expires})
	if err != nil {
		t.Fatal(err)
	}
	w := accessCall(t, h, "POST", "/v1/tokens", testAdmin, string(body), 201)
	var grant testGrant
	if json.Unmarshal(w.Body.Bytes(), &grant) != nil || grant.ID == "" || grant.Name != name || grant.Role != role || grant.CreatedAt.IsZero() {
		t.Fatal("missing minted token metadata")
	}
	random, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(grant.Token, "vela_"))
	if err != nil || len(random) != 32 || !strings.HasPrefix(grant.Token, "vela_") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid token encoding or cache policy")
	}
	return grant
}

func TestAccessRoleMatrix(t *testing.T) {
	const (
		all     = "admin publisher editor viewer app"
		web     = "admin publisher editor viewer"
		edit    = "admin publisher editor"
		publish = "admin publisher"
		k       = "/v1/configs/public/g/id"
	)
	for _, route := range []struct{ method, path, allowed string }{
		{"GET", k, all}, {"GET", k + "/watch", all}, {"GET", "/v1/watch?key=public%2Fg%2Fid&key=public/g/second", all},
		{"GET", k + "/revisions/1", web}, {"GET", k + "/history", web}, {"GET", k + "/gray", web},
		{"GET", "/v1/spaces", web}, {"GET", "/v1/configs?namespace=public", web}, {"GET", "/v1/audit?namespace=public", web},
		{"GET", "/v1/export?namespace=public", web}, {"GET", "/v1/releases?namespace=public", web},
		{"PUT", k, publish}, {"DELETE", k, publish}, {"POST", k + "/rollback", publish},
		{"PUT", k + "/gray", publish}, {"DELETE", k + "/gray", publish}, {"POST", k + "/promote", publish},
		{"POST", "/v1/import?namespace=public", publish}, {"POST", k + "/proposals", edit},
		{"POST", "/v1/releases/123/approve", publish}, {"POST", "/v1/releases/123/reject", publish}, {"POST", "/v1/releases/123/withdraw", edit},
		{"GET", "/v1/status", "admin"}, {"GET", "/v1/backup", "admin"}, {"GET", "/v1/metrics", "admin"},
		{"POST", "/v1/spaces", "admin"}, {"PATCH", "/v1/spaces/public", "admin"}, {"DELETE", "/v1/spaces/public", "admin"},
		{"GET", "/v1/spaces/history", "admin"}, {"POST", "/v1/spaces/private/restore", "admin"},
		{"GET", "/v1/tokens", "admin"}, {"POST", "/v1/tokens", "admin"}, {"DELETE", "/v1/tokens/ABC", "admin"},
		{"GET", "/v1/configs/other/g/id", "admin"}, {"GET", "/v1/configs/public2/g/id", "admin"},
		{"GET", "/v1/watch?key=public/g/id&key=other%2Fg%2Fid", "admin"}, {"GET", "/v1/audit?namespace=Public", "admin"},
		{"POST", "/v1/import?namespace=other", "admin"}, {"POST", "/v1/configs/other/g/id/proposals", "admin"},
		{"POST", k, ""}, {"POST", k + "/gray", ""}, {"GET", k + "/promote", ""}, {"PUT", k + "/proposals", ""},
		{"HEAD", k, ""}, {"PATCH", k, ""}, {"POST", "/v1/watch?key=public/g/id", ""},
		{"GET", k + "/watch/extra", ""}, {"GET", k + "/watch/..", ""}, {"GET", k + "/", ""},
		{"GET", "/v1/configs/public//g/id", ""}, {"GET", "/v1/configs/public/%2e%2e/other/g/id", ""},
		{"GET", "/v1/configs/public%2fg/id/watch", ""}, {"GET", "/v1/configs/public/g/id%2fhistory", ""},
		{"GET", "/v1/configs?namespace=public&namespace=other", ""}, {"GET", "/v1/configs?namespace=public&bad=%zz", ""},
		{"GET", "/v1/watch?key=public/g/id&key=bad", ""}, {"GET", "/v1/watch", ""}, {"GET", "/v1/configs", ""},
		{"GET", k + "?namespace=private", ""}, {"GET", "/v1/unregistered", ""}, {"DELETE", "/v1/tokens/123/extra", ""},
	} {
		r := httptest.NewRequest(route.method, route.path, nil)
		for _, role := range strings.Fields(all + " unknown") {
			p := Principal{Name: "test", Role: role, Spaces: []string{"public"}}
			want := slices.Contains(strings.Fields(route.allowed), role)
			if p.permits(r.Method, r.URL) != want {
				t.Errorf("%s %s as %s: expected allowed=%v", r.Method, route.path, role, want)
			}
		}
	}
}

func TestAccessIdentityAndScope(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	if err := s.addSpace(Space{"private", "私有空间"}); err != nil {
		t.Fatal(err)
	}
	app := accessMint(t, h, "billing", "app", []string{"public"}, nil)
	viewer := testAccount(t, h, "observer", "viewer", []string{"public"})
	editor := testAccount(t, h, "writer", "editor", []string{"public"})
	publisher := testAccount(t, h, "reviewer", "publisher", []string{"public"})
	other := testAccount(t, h, "private-publisher", "publisher", []string{"private"})
	w := accessCall(t, h, "GET", "/v1/spaces", viewer.Token, "", 200)
	var result struct {
		Principal Principal `json:"principal"`
		Spaces    []Space   `json:"spaces"`
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Principal.Name != viewer.Name || result.Principal.Role != "viewer" ||
		!slices.Equal(result.Principal.Spaces, []string{"public"}) || len(result.Spaces) != 1 || result.Spaces[0].ID != "public" {
		t.Fatal("incorrect identity or leaked namespace")
	}
	key := "/v1/configs/" + testKey.String()
	const payload = `{"expectedVersion":0,"content":"first","format":"text","note":"initial"}`
	accessCall(t, h, "PUT", key, viewer.Token, payload, 403)
	accessCall(t, h, "PUT", key, editor.Token, payload, 403)
	accessCall(t, h, "PUT", key, other.Token, payload, 403)
	accessCall(t, h, "POST", key+"/proposals", viewer.Token, `{}`, 403)
	w = accessCall(t, h, "POST", key+"/proposals", editor.Token, `{"operation":"publish",`+payload[1:], 201)
	var proposal struct{ ID, Author string }
	if json.Unmarshal(w.Body.Bytes(), &proposal) != nil || proposal.Author != editor.Name || proposal.ID == "" {
		t.Fatal("proposal identity was not tied to the editor")
	}
	approve := "/v1/releases/" + proposal.ID + "/approve"
	accessCall(t, h, "POST", approve, editor.Token, `{}`, 403)
	accessCall(t, h, "POST", approve, other.Token, `{}`, 403)
	accessCall(t, h, "POST", approve, publisher.Token, `{}`, 200)
	if got := accessCall(t, h, "GET", key, app.Token, "", 200).Body.String(); got != "first" {
		t.Fatal("incorrect approved configuration")
	}
	accessCall(t, h, "GET", "/v1/spaces", app.Token, "", 403)
	accessCall(t, h, "GET", key+"/history", app.Token, "", 403)
	accessCall(t, h, "GET", "/v1/watch?key=public/g/id&key=private/g/id", app.Token, "", 403)
	accessCall(t, h, "GET", "/v1/configs/private/g/id", app.Token, "", 403)
	accessCall(t, h, "GET", "/v1/configs/private/g/id", testReader, "", 404)
	accessCall(t, h, "GET", key+"/gray", viewer.Token, "", 200)
	accessCall(t, h, "GET", key+"%2Fhistory", app.Token, "", 403)
	accessCall(t, h, "GET", "/v1/tokens", publisher.Token, "", 403)
	accessCall(t, h, "POST", "/v1/tokens", publisher.Token, `{}`, 403)
	accessCall(t, h, "DELETE", "/v1/tokens/"+app.ID, publisher.Token, "", 403)
	accessCall(t, h, "GET", "/v1/spaces?token="+viewer.ID, "", "", 401)
	r := httptest.NewRequest("GET", "/v1/spaces", nil)
	r.Header.Add("Authorization", "Bearer "+testAdmin)
	r.Header.Add("Authorization", "Bearer "+testReader)
	ambiguous := httptest.NewRecorder()
	h.ServeHTTP(ambiguous, r)
	if ambiguous.Code != 401 {
		t.Fatal("ambiguous credentials accepted")
	}
}

func TestAccessGrantValidationAndAuthentication(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	for _, payload := range []string{
		`{"name":"root","role":"app","spaces":["public"]}`,
		`{"name":"ADMIN","role":"viewer","spaces":["public"]}`,
		`{"name":"READER","role":"publisher","spaces":["public"]}`,
		`{"name":"a\nb","role":"editor","spaces":["public"]}`,
		`{"name":"bad","role":"admin","spaces":["public"]}`,
		`{"name":"bad","role":"unknown","spaces":["public"]}`,
		`{"name":"bad","role":"viewer","spaces":[]}`,
		`{"name":"bad","role":"viewer","spaces":["public","missing"]}`,
		`{"name":"bad","role":"app","spaces":["*"]}`,
		`{"name":"bad","role":"app","spaces":["public"],"expiresAt":"2000-01-01T00:00:00Z"}`,
		`{"name":"bad","role":"app","spaces":["public"],"expiresAt":"tomorrow"}`,
		`{"name":"bad","role":"app","spaces":["public"],"token":"custom"}`,
	} {
		accessCall(t, h, "POST", "/v1/tokens", testAdmin, payload, 400)
	}
	// Local requests must authenticate even when no bootstrap tokens are set.
	for _, endpoint := range []http.Handler{h, handler(s, options{})} {
		accessCall(t, endpoint, "GET", "/v1/spaces", "", "", 401)
		accessCall(t, endpoint, "GET", "/v1/tokens", "", "", 401)
		accessCall(t, endpoint, "POST", "/v1/tokens", "", `{"name":"sample","role":"editor","spaces":["public"]}`, 401)
	}
	if _, secret, err := s.mintToken(Principal{"unknown-scope", "app", []string{"missing"}}, nil); err == nil || secret != "" {
		t.Fatal("issued a credential for a missing namespace")
	}
	if w := accessCall(t, h, "GET", "/v1/tokens", testAdmin, "", 200); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatal("rejected credentials persisted")
	}
}

func TestAccessPersistenceAndRevocation(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	grant := accessMint(t, h, "Billing-1", "app", []string{"public", "public"}, nil)
	if !slices.Equal(grant.Spaces, []string{"public"}) {
		t.Fatal("duplicate scopes not normalized")
	}
	secret := []byte(grant.Token)
	name := strings.ToLower(grant.Name)
	// Check the journal generation and both row versions. Even a write of the
	// same token metadata during authentication would change xmin.
	type grantState struct {
		generation        int64
		tokenXID, nameXID string
	}
	readState := func() grantState {
		t.Helper()
		var state grantState
		var hash, reserved, record string
		mustOK(t, s.pool.QueryRow(t.Context(), `
			SELECT c.generation, t.xmin::text, n.xmin::text, t.hash, n.name, to_jsonb(t)::text
			FROM vela.tokens t JOIN vela.token_names n ON n.name = t.name
			CROSS JOIN vela.control c WHERE t.id = $1`, grant.ID).
			Scan(&state.generation, &state.tokenXID, &state.nameXID, &hash, &reserved, &record))
		if hash != digest(grant.Token) || reserved != name {
			t.Fatal("incorrect token digest or reserved name")
		}
		if strings.Contains(record, grant.Token) {
			t.Fatal("token persisted in plaintext")
		}
		return state
	}
	before := readState()
	w := accessCall(t, h, "GET", "/v1/tokens", testAdmin, "", 200)
	if !strings.Contains(w.Body.String(), grant.ID) || bytes.Contains(w.Body.Bytes(), secret) ||
		strings.Contains(w.Body.String(), digest(grant.Token)) || strings.Contains(w.Body.String(), `"token"`) {
		t.Fatal("incorrect token listing or secret disclosure")
	}
	accessCall(t, h, "GET", "/v1/configs/public/g/absent", grant.Token, "", 404)
	accessCall(t, h, "GET", "/v1/spaces", grant.Token, "", 403)
	accessCall(t, h, "GET", "/v1/spaces", digest(grant.Token), "", 401)
	accessCall(t, h, "GET", "/v1/spaces", grant.ID, "", 401)
	if readState() != before {
		t.Error("GET changed the database")
	}
	s = restartFor(t, s)
	h = handlerFor(s)
	accessCall(t, h, "GET", "/v1/configs/public/g/absent", grant.Token, "", 404)
	accessCall(t, h, "GET", "/v1/spaces", grant.Token, "", 403)
	const reuse = `{"name":"billing-1","role":"app","spaces":["public"]}`
	accessCall(t, h, "POST", "/v1/tokens", testAdmin, reuse, 400)
	accessCall(t, h, "DELETE", "/v1/tokens/"+grant.ID, testAdmin, "", 204)
	accessCall(t, h, "DELETE", "/v1/tokens/"+grant.ID, testAdmin, "", 404)
	s = restartFor(t, s)
	h = handlerFor(s)
	var active, reserved bool
	mustOK(t, s.pool.QueryRow(t.Context(), `
		SELECT EXISTS (SELECT 1 FROM vela.tokens WHERE id = $1 OR hash = $2),
		       EXISTS (SELECT 1 FROM vela.token_names WHERE name = $3)`,
		grant.ID, digest(grant.Token), name).Scan(&active, &reserved))
	if active || !reserved {
		t.Fatal("revocation must remove the token and retain the reserved name")
	}
	accessCall(t, h, "GET", "/v1/spaces", grant.Token, "", 401)
	accessCall(t, h, "POST", "/v1/tokens", testAdmin, reuse, 400)
	if got := accessCall(t, h, "GET", "/v1/tokens", testAdmin, "", 200); strings.TrimSpace(got.Body.String()) != "[]" {
		t.Fatal("revoked token still listed")
	}
}

func TestAccessLiveStreams(t *testing.T) {
	for _, action := range []string{"revoke", "expire", "archive"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s := storeFor(t)
			if err := s.addSpace(Space{"qa", "测试"}); err != nil {
				t.Fatal(err)
			}
			h := handlerFor(s)
			ts := serverFor(t, s)
			var expiry *time.Time
			if action == "expire" {
				end := time.Now().Add(2 * time.Second).UTC()
				expiry = &end
			}
			grant := accessMint(t, h, "subscriber", "app", []string{"qa", "public"}, expiry)
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			var streams []*http.Response
			for _, path := range []string{"/v1/configs/qa/g/id/watch", "/v1/watch?key=public/g/first&key=qa/g/id"} {
				r, err := http.NewRequestWithContext(ctx, "GET", ts.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Authorization", "Bearer "+grant.Token)
				res, err := ts.Client().Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
					t.Fatalf("stream rejected: %s", res.Status)
				}
				streams = append(streams, res)
			}
			switch action {
			case "revoke":
				accessCall(t, h, "DELETE", "/v1/tokens/"+grant.ID, testAdmin, "", 204)
			case "archive":
				accessCall(t, h, "DELETE", "/v1/spaces/qa", testAdmin, `{"expectedVersion":1,"confirmId":"qa"}`, 200)
			}
			for _, stream := range streams {
				data, err := io.ReadAll(stream.Body)
				if err != nil || !bytes.Contains(data, []byte("data:")) {
					t.Fatalf("stream did not close cleanly after %s: %v", action, err)
				}
			}
			if action == "archive" {
				accessCall(t, h, "GET", "/v1/configs/qa/g/id", grant.Token, "", 403)
				accessCall(t, h, "GET", "/v1/configs/public/g/id", grant.Token, "", 404)
			} else {
				accessCall(t, h, "GET", "/v1/configs/qa/g/id", grant.Token, "", 401)
			}
		})
	}
}
