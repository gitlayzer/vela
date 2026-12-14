package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gitlayzer/vela/client"
)

func ptr[T any](v T) *T { return &v }
func mustOK(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func mustSpace(t *testing.T, s *Store, id string) SpaceInfo {
	t.Helper()
	n, err := s.spaceInfo(id)
	mustOK(t, err)
	return n
}
func callAPI(t *testing.T, h http.Handler, method, path string, body any, status int) *httptest.ResponseRecorder {
	t.Helper()
	data, e := json.Marshal(body)
	mustOK(t, e)
	r := httptest.NewRequest(method, path, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer "+testAdmin)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s got %d expected %d: %.320s", method, path, w.Code, status, w.Body.String())
	}
	return w
}
func TestSpaceArchiveAsOneTransaction(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	callAPI(t, h, "POST", "/v1/spaces", Space{"qa", "集成测试"}, 201)
	path := "/v1/spaces/qa"
	callAPI(t, h, "PATCH", path, spaceEdit{Name: "  集成  ", Expected: ptr(uint64(1))}, 200)
	n := mustSpace(t, s, "qa")
	if n.Name != "集成" || n.Version != 2 {
		t.Fatal(n)
	}
	k := testKey
	k.Namespace = "qa"
	k2 := k
	k2.Group = "not-revived"
	k3 := k
	k3.DataID = "empty.txt"
	put(t, s, k, 0, "one")
	put(t, s, k2, 0, "deleted before archive")
	put(t, s, k3, 0, "")
	put(t, s, testKey, 0, "unaffected")
	_, e := s.change(k2, "delete", "root", Change{Expected: ptr(uint64(1))})
	mustOK(t, e)
	req := spaceEdit{Expected: &n.Version, Confirm: "qa", Include: true}
	callAPI(t, h, "DELETE", path, req, 409)
	n = mustSpace(t, s, "qa")
	req.Confirm = "wrong"
	callAPI(t, h, "DELETE", path, req, 400)
	req.Confirm = "qa"
	req.Include = false
	callAPI(t, h, "DELETE", path, req, 400)
	if s.get(k).Version != 1 || s.get(k3).Deleted {
		t.Fatal("failed archive wrote partial changes")
	}
	req.Include = true
	callAPI(t, h, "DELETE", path, req, 200)
	if !s.get(k).Deleted || !s.get(k3).Deleted || s.get(k2).Version != 2 || s.get(testKey).Deleted {
		t.Fatal("archive isolation")
	}
	callAPI(t, h, "POST", "/v1/spaces", Space{"qa", "复用"}, 409)
	callAPI(t, h, "PUT", "/v1/configs/"+k.String(), Change{Expected: ptr(uint64(2)), Content: ptr("hidden"), Format: "text"}, 404)
	n = mustSpace(t, s, "qa")
	if !n.Archived || n.Affected != 2 {
		t.Fatal(n)
	}
	callAPI(t, h, "POST", path+"/restore", req, 200)
	if s.get(k).Version != 3 || s.get(k).Content != "one" || !s.get(k2).Deleted || s.get(k3).Deleted {
		t.Fatal("incorrect recovery set")
	}
	callAPI(t, h, "POST", path+"/restore", req, 409)
	callAPI(t, h, "DELETE", "/v1/spaces/public", spaceEdit{Expected: ptr(mustSpace(t, s, "public").Version), Confirm: "public", Include: true}, 400)
	var events []Event
	mustOK(t, json.Unmarshal(callAPI(t, h, "GET", "/v1/spaces/history", nil, 200).Body.Bytes(), &events))
	if len(events) != 4 || events[0].Action != "恢复空间" {
		t.Fatal(events)
	}
}
func TestSpaceRaceNeverOrphansConfig(t *testing.T) {
	s := storeFor(t)
	for i := range 16 {
		id := fmt.Sprintf("id%d", i)
		mustOK(t, s.addSpace(Space{id, id}))
		k := testKey
		k.Namespace = id
		start := make(chan struct{})
		var wg sync.WaitGroup
		var a, b error
		wg.Go(func() {
			<-start
			_, a = s.editSpace(id, "delete", "admin", spaceEdit{Expected: ptr(uint64(1)), Confirm: id, Include: true})
		})
		wg.Go(func() {
			<-start
			_, b = s.change(k, "publish", "admin", Change{Expected: ptr(uint64(0)), Format: "text", Content: ptr("v")})
		})
		close(start)
		wg.Wait()
		if a == nil {
			if !errors.Is(b, missing) || s.get(k) != nil {
				t.Fatal(a, b)
			}
		} else if !errors.Is(a, conflict) || b != nil || s.get(k).Content != "v" {
			t.Fatal(a, b)
		}
	}
}
func TestRollbackRestoresExactBytesAndPagedHistory(t *testing.T) {
	s := storeFor(t)
	k := testKey
	h := handlerFor(s)
	path := "/v1/configs/" + k.String()
	body := "abc: 123\r\n中文: '🚀'\r\n"
	callAPI(t, h, "PUT", path, Change{Expected: ptr(uint64(0)), Format: "yaml", Content: &body}, 200)
	for i := uint64(1); i < 104; i++ {
		put(t, s, k, i, fmt.Sprint(i))
	}
	a, e := s.history(&k, "", 0)
	mustOK(t, e)
	b, e := s.history(&k, "", a[len(a)-1].Version)
	mustOK(t, e)
	if len(a) != 100 || len(b) != 4 || b[3].Version != 1 || b[0].Version != 4 {
		t.Fatalf("bad pagination: %d/%d", len(a), len(b))
	}
	callAPI(t, h, "POST", path+"/rollback", Change{Expected: ptr(uint64(103)), Target: 1}, 409)
	callAPI(t, h, "POST", path+"/rollback", Change{Expected: ptr(uint64(104)), Target: 104}, 400)
	callAPI(t, h, "POST", path+"/rollback", Change{Expected: ptr(uint64(104)), Target: 1}, 200)
	if v := s.get(k); v.Content != body || v.Format != "yaml" || v.Version != 105 || v.From != 1 || v.Action != "rollback" {
		t.Fatal(v)
	}
	callAPI(t, h, "DELETE", path, Change{Expected: ptr(uint64(105))}, 200)
	callAPI(t, h, "POST", path+"/rollback", Change{Expected: ptr(uint64(106)), Target: 104}, 200)
	callAPI(t, h, "POST", path+"/rollback", Change{Expected: ptr(uint64(107)), Target: 106}, 400)
	if s.get(k).Content != "103" || s.get(k).Version != 107 {
		t.Fatal("restore lost prior text")
	}
}
func TestArchiveRestartAndWatch(t *testing.T) {
	s := storeFor(t)
	mustOK(t, s.addSpace(Space{"ns", "空间"}))
	k := testKey
	k.Namespace = "ns"
	put(t, s, k, 0, "before")
	put(t, s, k, 1, "other")
	func() {
		ts := httptest.NewServer(handlerFor(s))
		defer ts.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		c := client.Client{BaseURL: ts.URL, Token: testReader}
		updates := make(chan client.Value, 8)
		go c.Watch(ctx, k, func(v client.Value) error { updates <- v; return nil })
		expect := func(ver uint64, d bool) {
			t.Helper()
			select {
			case got := <-updates:
				if got.Version != ver || got.Deleted != d {
					t.Fatal(got)
				}
			case <-ctx.Done():
				t.Fatal("watch timeout")
			}
		}
		expect(2, false)
		_, e := s.change(k, "rollback", "admin", Change{Expected: ptr(uint64(2)), Target: 1})
		mustOK(t, e)
		expect(3, false)
		n := mustSpace(t, s, "ns")
		_, e = s.editSpace("ns", "delete", "admin", spaceEdit{Expected: &n.Version, Confirm: "ns", Include: true})
		mustOK(t, e)
		expect(4, true)
	}()
	s = restartFor(t, s)
	n := mustSpace(t, s, "ns")
	if !n.Archived || !s.get(k).Deleted {
		t.Fatal("resurrected after restart")
	}
	_, e := s.editSpace("ns", "restore", "admin", spaceEdit{Expected: &n.Version, Confirm: "ns"})
	mustOK(t, e)
	if s.get(k).Content != "before" || s.get(k).Version != 5 {
		t.Fatal(s.get(k))
	}
}
func TestBatchValidationAndSearch(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	path := "/v1/import?namespace=public"
	in := bundle{Schema: 1, Items: []portable{{Group: "g", DataID: "one", Format: "text", Content: "孤帆"}, {Group: "g", DataID: "two", Format: "toml", Content: "broken ["}}}
	callAPI(t, h, "POST", path, in, 400)
	if len(s.list("public", false)) != 0 {
		t.Fatal("partial import")
	}
	in.Items[1].Content = "ok = true"
	callAPI(t, h, "POST", path, in, 200)
	in.Items[0].DataID = "three"
	callAPI(t, h, "POST", path, in, 409)
	if len(s.list("public", false)) != 2 {
		t.Fatal("partial conflict")
	}
	var page struct {
		Total int
		Items []Meta
	}
	mustOK(t, json.Unmarshal(callAPI(t, h, "GET", "/v1/configs?namespace=public&q=%E5%AD%A4&content=true&limit=1", nil, 200).Body.Bytes(), &page))
	if page.Total != 1 || page.Items[0].DataID != "one" {
		t.Fatal(page)
	}
	var out bundle
	mustOK(t, json.Unmarshal(callAPI(t, h, "GET", "/v1/export?namespace=public", nil, 200).Body.Bytes(), &out))
	if len(out.Items) != 2 || out.Items[0].Content != "孤帆" {
		t.Fatal(out)
	}
	for _, row := range [][2]string{{"yaml", "a: 1\na: 2"}, {"toml", "a = ["}, {"json", "["}, {"foo", "bar"}} {
		if validate(row[0], row[1]) == nil {
			t.Fatal(row)
		}
	}
	if validate("text", strings.Repeat("v", client.MaxContent)) != nil {
		t.Fatal("1 MiB rejected")
	}
}
func TestTwoPersonApprovalAndCAS(t *testing.T) {
	s := storeFor(t)
	k := testKey
	ns := k.Namespace
	author := Principal{"editor1", "editor", []string{ns}}
	reviewer := Principal{"reviewer", "publisher", []string{ns}}
	_, e := s.editSpace(ns, "edit", "admin", spaceEdit{Expected: ptr(uint64(1)), Approval: ptr(true)})
	mustOK(t, e)
	c := Change{Expected: ptr(uint64(0)), Content: ptr("v1"), Format: "text", Note: "initial"}
	if _, e = s.change(k, "publish", "admin", c); !errors.Is(e, approvalNeeded) {
		t.Fatal(e)
	}
	if _, e = s.importAll(ns, "admin", bundle{1, []portable{{Group: k.Group, DataID: k.DataID, Format: "text", Content: "x"}}}); !errors.Is(e, approvalNeeded) {
		t.Fatal(e)
	}
	a, e := s.submit(k, author, proposalInput{Change: c, Operation: "publish"})
	mustOK(t, e)
	b, e := s.submit(k, author, proposalInput{Change: c, Operation: "publish"})
	mustOK(t, e)
	if s.get(k) != nil {
		t.Fatal("unapproved changes visible")
	}
	for _, p := range []Principal{author, {author.Name, "publisher", []string{ns}}, {"other", "publisher", []string{"wrong"}}} {
		if _, e = s.decide(a.ID, "approve", "", p); !errors.Is(e, forbidden) {
			t.Fatal(p, e)
		}
	}
	approved, e := s.decide(a.ID, "approve", "ok", reviewer)
	mustOK(t, e)
	if approved.Published != 1 || s.get(k).Content != "v1" {
		t.Fatal(approved)
	}
	if _, e = s.decide(a.ID, "approve", "", reviewer); !errors.Is(e, conflict) {
		t.Fatal(e)
	}
	if _, e = s.decide(b.ID, "approve", "", reviewer); !errors.Is(e, conflict) {
		t.Fatal(e)
	}
	_, e = s.decide(b.ID, "reject", "too late", reviewer)
	mustOK(t, e)
	for _, op := range []string{"delete", "rollback", "delete"} {
		v := s.get(k).Version
		in := proposalInput{Operation: op, Change: Change{Expected: &v, Note: "lifecycle"}}
		if op == "rollback" {
			in.Target = 1
		}
		v1, e := s.submit(k, author, in)
		mustOK(t, e)
		if v == 3 {
			_, e = s.decide(v1.ID, "withdraw", "", author)
		} else {
			_, e = s.decide(v1.ID, "approve", "ok", reviewer)
		}
		mustOK(t, e)
	}
	if s.get(k).Version != 3 || s.get(k).Deleted {
		t.Fatal("withdraw changed the head")
	}
}
func TestEncryptedBackupAndGray(t *testing.T) {
	key := bytes.Repeat([]byte{83}, 32)
	s := testStore(t, key)
	k := testKey
	base := put(t, s, k, 0, "VALUE-not-for-disk")
	in := grayInput{Change: Change{Expected: &base.Version, Content: ptr("CANARY-not-for-disk"), Format: "text"}, GrayRevision: ptr(uint64(0)), Instances: []string{"canary-01"}}
	_, e := s.rollout(k, "gray", "admin", in)
	mustOK(t, e)
	g := s.grayFor(k)
	if s.effective(k, "canary-01").Content != *in.Content || s.effective(k, "other").Content != base.Content {
		t.Fatal("gray leak")
	}
	if _, e = s.change(k, "delete", "admin", Change{Expected: &base.Version}); !errors.Is(e, grayActive) {
		t.Fatal(e)
	}
	if _, e = s.rollout(k, "promote", "admin", in); !errors.Is(e, conflict) {
		t.Fatal(e)
	}
	var body, payload []byte
	mustOK(t, s.pool.QueryRow(t.Context(), `
		SELECT r.body, g.payload FROM vela.revisions r
		JOIN vela.gray g USING (namespace, group_name, data_id)
		WHERE namespace = $1 AND group_name = $2 AND data_id = $3 AND r.version = 1`,
		k.Namespace, k.Group, k.DataID).Scan(&body, &payload))
	backup := callAPI(t, handlerFor(s), "GET", "/v1/backup", nil, 200).Body.Bytes()
	for _, data := range [][]byte{body, payload, backup} {
		if bytes.Contains(data, []byte("not-for-disk")) {
			t.Fatal("plaintext configuration in storage or backup")
		}
	}
	s.Close()
	for _, badKey := range [][]byte{nil, bytes.Repeat([]byte{84}, 32)} {
		if wrong, err := openPostgres(t.Context(), s.pool, badKey); err == nil {
			wrong.Close()
			t.Fatal("opened encrypted data without the correct key")
		}
	}
	dst := testPool(t)
	mustOK(t, restoreBackup(t.Context(), dst, key, bytes.NewReader(backup)))
	if restoreBackup(t.Context(), dst, key, bytes.NewReader(backup)) == nil {
		t.Fatal("overwrote an existing database")
	}
	s = openExistingFor(t, dst, key)
	mustOK(t, s.verify())
	if s.effective(k, "canary-01").Content != *in.Content || s.get(k).Content != base.Content {
		t.Fatal("backup lost gray or stable content")
	}
	in.GrayRevision = &g.Revision
	_, e = s.rollout(k, "promote", "admin", in)
	mustOK(t, e)
	if s.grayFor(k) != nil || s.get(k).Content != *in.Content || s.get(k).Version != 2 {
		t.Fatal("failed promotion")
	}
	// Preserve the bytea length constraint while invalidating authentication.
	result, e := s.pool.Exec(t.Context(), `
		UPDATE vela.revisions SET body = set_byte(body, 0, get_byte(body, 0) # 1)
		WHERE namespace = $1 AND group_name = $2 AND data_id = $3 AND version = 1`,
		k.Namespace, k.Group, k.DataID)
	mustOK(t, e)
	if result.RowsAffected() != 1 {
		t.Fatal("failed to corrupt the historical revision")
	}
	if _, e = s.change(k, "rollback", "admin", Change{Expected: ptr(uint64(2)), Target: 1}); e == nil || s.get(k).Version != 2 {
		t.Fatal("corrupt version became current")
	}
	if s.verify() == nil {
		t.Fatal("verification accepted a corrupt historical revision")
	}
}
func TestSnapshotCopyAndRestore(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	a := testStore(t, key)
	put(t, a, testKey, 0, "content")
	f, e := a.Snapshot()
	mustOK(t, e)
	data, e := io.ReadAll(f)
	closeErr := f.Close()
	mustOK(t, e)
	mustOK(t, closeErr)
	put(t, a, testKey, 1, "newer")
	dst := testPool(t)
	mustOK(t, restoreBackup(t.Context(), dst, key, bytes.NewReader(data)))
	b := openExistingFor(t, dst, key)
	if got := b.get(testKey); got == nil || got.Version != 1 || got.Content != "content" {
		t.Fatal("restored cache does not match the snapshot")
	}
	put(t, b, testKey, 1, "independent")
	if a.get(testKey).Content != "newer" {
		t.Fatal("restore changed the source database")
	}
	mustOK(t, b.verify())
}
