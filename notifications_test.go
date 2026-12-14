package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

type notificationReceiver func(*http.Request) (*http.Response, error)

func (f notificationReceiver) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func hookResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

// The generated test addresses never leave the injected RoundTripper.
func fixtureHook(origin string) string {
	return "https://" + origin + "/open-apis/bot/v2/hook/" + strings.Repeat("q", 32)
}

func TestNotificationWebhook(t *testing.T) {
	feishu, lark := fixtureHook("open.feishu.cn"), fixtureHook("open.larksuite.com")
	valid := webhookCredentials{URL: feishu, Secret: "fixture-signing-key"}
	if !valid.valid("feishu") || !(webhookCredentials{URL: lark}).valid("lark") || valid.valid("lark") || valid.valid("custom") {
		t.Fatal("wrong provider boundary")
	}
	for _, url := range []string{strings.Replace(feishu, "https", "http", 1), lark, feishu + "/more", feishu + "?a=b", feishu + "#fragment", feishu + "%2f", fixtureHook("open.feishu.cn.example.invalid"), fixtureHook("open.feishu.cn@localhost"), fixtureHook("localhost@open.feishu.cn"), fixtureHook("open.feishu.cn:443"), fixtureHook("127.0.0.1")} {
		if (webhookCredentials{URL: url}).valid("feishu") {
			t.Error("accepted unintended target")
		}
	}
	for _, secret := range []string{"two lines\n", strings.Repeat("x", 257)} {
		if (webhookCredentials{URL: feishu, Secret: secret}).valid("feishu") {
			t.Error("accepted invalid signing key")
		}
	}
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{200, `{"code":0,"msg":"ok"}`, "sent"},
		{200, `{"StatusCode":0}`, "sent"},
		{200, `{"code":19021,"StatusCode":0}`, "pending"},
		{200, `{"code":0,"StatusCode":9499}`, "pending"},
		{200, `{}`, "pending"}, {200, `{"code":null}`, "pending"},
		{200, `{"code":0}{}`, "pending"},
		{200, `{"code":0}` + strings.Repeat(" ", 16<<10), "pending"},
		{302, `{"code":0}`, "failed"}, {403, `{"code":0}`, "failed"},
		{429, ``, "pending"}, {503, ``, "pending"}, {0, ``, "pending"},
	} {
		requests := 0
		receiver := notificationReceiver(func(r *http.Request) (*http.Response, error) {
			requests++
			if r.Method != "POST" || r.URL.String() != feishu || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || r.Header.Get("Authorization") != "" {
				t.Fatal("invalid bot request")
			}
			if _, ok := r.Context().Deadline(); !ok {
				t.Fatal("request has no deadline")
			}
			var msg struct {
				Type            string `json:"msg_type"`
				Timestamp, Sign string
				Content         struct{ Text string }
			}
			if json.NewDecoder(r.Body).Decode(&msg) != nil || msg.Type != "text" || msg.Content.Text != "审批通知" {
				t.Fatal("malformed bot text")
			}
			ts, err := strconv.ParseInt(msg.Timestamp, 10, 64)
			if err != nil || ts < time.Now().Unix()-10 || ts > time.Now().Unix()+1 {
				t.Fatal("invalid timestamp")
			}
			mac := hmac.New(sha256.New, []byte(msg.Timestamp+"\n"+valid.Secret))
			if msg.Sign != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
				t.Fatal("incorrect signature")
			}
			if tc.status == 0 {
				return nil, errors.New("simulated provider timeout")
			}
			resp := hookResponse(tc.status, tc.body)
			if tc.status == 302 {
				resp.Header.Set("Location", "https://example.invalid/")
			}
			return resp, nil
		})
		if state := valid.send(t.Context(), receiver, "审批通知"); state != tc.want || requests != 1 {
			t.Errorf("status %d: got %s after %d requests, want %s after one", tc.status, state, requests, tc.want)
		}
	}
	unsigned := webhookCredentials{URL: lark}
	if unsigned.send(t.Context(), notificationReceiver(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("timestamp")) || bytes.Contains(body, []byte("sign")) || r.URL.String() != lark {
			t.Fatal("invalid unsigned Lark payload")
		}
		return hookResponse(200, `{"code":0}`), nil
	}), "审批通知") != "sent" {
		t.Fatal("unsigned Lark delivery failed")
	}
}

func TestNotificationWorkerFanout(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	testAccount(t, h, "recipient", "publisher", []string{"public"})
	routes := map[string]string{"feishu": "open.feishu.cn", "lark": "open.larksuite.com"}
	for kind, host := range routes {
		accessCall(t, h, "POST", "/v1/users/recipient/channels", testAdmin,
			`{"name":"`+kind+`","kind":"`+kind+`","url":"`+fixtureHook(host)+`"}`, 201)
	}
	// Failing a later batch operation must roll back the proposal and both jobs.
	if err := s.update(func(tx *writeTx) error {
		p := Proposal{ID: "0000000000000001", Key: testKey, Author: "admin", Assignee: "recipient", Status: "pending"}
		if err := s.saveProposal(tx, p); err != nil {
			return err
		}
		if err := s.enqueueNotifications(tx, p); err != nil {
			return err
		}
		tx.batch.Queue(`SELECT 1/0`)
		return nil
	}); err == nil {
		t.Fatal("failed transaction committed")
	}
	var items int
	if err := s.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM vela.proposals)+(SELECT count(*) FROM vela.outbox)`).Scan(&items); err != nil || items != 0 {
		t.Fatal("partial proposal or job after rollback")
	}
	const body = `{"assignee":"recipient","operation":"publish","content":"sample","format":"text","note":"change","expectedVersion":0}`
	accessCall(t, h, "POST", "/v1/configs/public/svc/item/proposals", testAdmin, body, 201)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	seen := make(map[string]int)
	go func() {
		defer close(done)
		s.runNotificationWorker(ctx, "", notificationReceiver(func(r *http.Request) (*http.Response, error) {
			seen[r.URL.Host]++
			return hookResponse(200, `{"code":0}`), nil
		}))
	}()
	for {
		channels, err := s.channelList(ctx, "recipient")
		if err != nil {
			t.Fatal(err)
		}
		if len(channels) == 2 && channels[0].Status == "sent" && channels[1].Status == "sent" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("fanout did not complete")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	<-done
	if len(seen) != 2 || seen[routes["feishu"]] != 1 || seen[routes["lark"]] != 1 {
		t.Fatal("worker did not deliver exactly one request per channel")
	}
	accessCall(t, h, "POST", "/v1/configs/public/svc/next/proposals", testAdmin, body, 201)
	if _, err := s.pool.Exec(t.Context(), `UPDATE vela.users SET disabled=true WHERE name='recipient'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		found, err := s.dispatchNotification(t.Context(), "", notificationReceiver(func(*http.Request) (*http.Response, error) {
			t.Fatal("a disabled user received a notification")
			return nil, errors.New("unexpected delivery")
		}))
		if !found || err != nil {
			t.Fatal("worker failed to skip disabled user", err)
		}
	}
	channels, err := s.channelList(t.Context(), "recipient")
	if err != nil || len(channels) != 2 || channels[0].Status != "cancelled" || channels[1].Status != "cancelled" {
		t.Fatal("disabled user jobs were not cancelled")
	}
}

func TestNotificationRouting(t *testing.T) {
	s := storeFor(t)
	h := handlerFor(s)
	ctx := t.Context()
	account := testAccount(t, h, "reviewer", "publisher", []string{"public"})
	const route = "/v1/users/reviewer/channels"
	const secret = "fixture-signing-key"
	addr := fixtureHook("open.feishu.cn")
	input := `{"name":"审批组","kind":"feishu","url":"` + addr + `","secret":"` + secret + `"}`
	accessCall(t, h, "GET", "/v1/users/admin/channels", account.Token, "", 403)
	accessCall(t, h, "POST", "/v1/users/admin/channels", account.Token, input, 403)
	accessCall(t, h, "GET", route, testReader, "", 403)
	accessCall(t, h, "POST", route, testAdmin, strings.Replace(input, "open.feishu.cn", "example.invalid", 1), 400)
	accessCall(t, h, "POST", "/v1/users/absent/channels", testAdmin, input, 404)
	post := func(id string) Proposal {
		w := accessCall(t, h, "POST", "/v1/configs/public/DEFAULT/"+id+"/proposals", testAdmin,
			`{"assignee":"reviewer","operation":"publish","content":"hidden-value","format":"text","note":"hidden-note","expectedVersion":0}`, 201)
		var p Proposal
		if json.Unmarshal(w.Body.Bytes(), &p) != nil || p.Assignee != "reviewer" || p.ID == "" {
			t.Fatal("proposal missing assignment")
		}
		return p
	}
	post("unbound")
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM vela.outbox`).Scan(&count); err != nil || count != 0 {
		t.Fatal("a user without channels must not enqueue any notifications")
	}
	created := accessCall(t, h, "POST", route, account.Token, input, 201)
	var channel channelInfo
	if json.Unmarshal(created.Body.Bytes(), &channel) != nil || channel.ID == "" || channel.Kind != "feishu" || channel.CreatedAt.IsZero() {
		t.Fatal("missing channel metadata")
	}
	accessCall(t, h, "POST", route, testAdmin, strings.Replace(input, "审批组", "重复地址", 1), 400)
	list := accessCall(t, h, "GET", route, testAdmin, "", 200)
	var encrypted, events []byte
	if err := s.pool.QueryRow(ctx, `SELECT payload,(SELECT string_agg(detail::text,'') FROM vela.events) FROM vela.channels WHERE id=$1`, channel.ID).Scan(&encrypted, &events); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{created.Body.Bytes(), list.Body.Bytes(), encrypted, events} {
		if bytes.Contains(data, []byte(secret)) || bytes.Contains(data, []byte(strings.Repeat("q", 32))) {
			t.Fatal("channel data disclosed")
		}
	}
	p := post("bound")
	if err := s.update(func(tx *writeTx) error { return s.enqueueNotifications(tx, p) }); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM vela.outbox`).Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate enqueue")
	}
	check := func(want string, attempt int) {
		t.Helper()
		channels, err := s.channelList(ctx, "reviewer")
		if err != nil || len(channels) != 1 || channels[0].Status != want || channels[0].Attempts != attempt {
			t.Fatalf("expected %s after %d attempts, got %+v / %v", want, attempt, channels, err)
		}
	}
	check("pending", 0)
	const baseURL = "https://console.example.invalid"
	requests := 0
	receiver := notificationReceiver(func(r *http.Request) (*http.Response, error) {
		requests++
		body, _ := io.ReadAll(r.Body)
		if r.URL.String() != addr || !bytes.Contains(body, []byte(baseURL+"/#/approvals/public/"+p.ID)) || !bytes.Contains(body, []byte("public/DEFAULT/bound")) || bytes.Contains(body, []byte("hidden-")) || bytes.Contains(body, []byte(secret)) {
			t.Fatal("incorrect approval routing or payload disclosure")
		}
		if requests == 1 {
			// No writer lock or pooled connection is held during delivery.
			probe, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if next, err := s.dispatchNotification(probe, baseURL, nil); next || err != nil {
				t.Fatal("lease was not exclusive", err)
			}
			return hookResponse(200, `{"code":9499}`), nil
		}
		return hookResponse(200, `{"code":0}`), nil
	})
	dispatch := func(want bool) {
		t.Helper()
		if found, err := s.dispatchNotification(ctx, baseURL, receiver); found != want || err != nil {
			t.Fatalf("dispatch got %v, want %v: %v", found, want, err)
		}
	}
	dispatch(true)
	check("pending", 1)
	dispatch(false)
	if _, err := s.pool.Exec(ctx, `UPDATE vela.outbox SET ready_at=now() WHERE proposal_id=$1`, p.ID); err != nil {
		t.Fatal(err)
	}
	dispatch(true)
	check("sent", 2)
	dispatch(false)
	if requests != 2 {
		t.Fatal("unexpected request count")
	}
	withdrawn := post("withdrawn")
	accessCall(t, h, "POST", "/v1/releases/"+withdrawn.ID+"/withdraw", testAdmin, `{}`, 200)
	dispatch(true)
	check("cancelled", 1)
	for i, stmt := range []string{`UPDATE vela.outbox SET source_store='previous' WHERE proposal_id=$1`, `UPDATE vela.outbox SET created_at=now()-interval '2 days' WHERE proposal_id=$1`, `UPDATE vela.outbox SET status='sending',attempts=5 WHERE proposal_id=$1`} {
		stale := post("stale" + strconv.Itoa(i))
		if _, err := s.pool.Exec(ctx, stmt, stale.ID); err != nil {
			t.Fatal(err)
		}
		dispatch(true)
		if i == 2 {
			check("failed", 6)
		} else {
			check("cancelled", 1)
		}
	}
	if requests != 2 {
		t.Fatal("stale tasks contacted provider")
	}
	post("backup")
	archive, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	pool := testPool(t)
	if err = restoreBackup(ctx, pool, s.dataKey, archive); err != nil {
		t.Fatal(err)
	}
	restored := openExistingFor(t, pool, s.dataKey)
	if found, err := restored.dispatchNotification(ctx, baseURL, receiver); err != nil || !found || requests != 2 {
		t.Fatal("restore lost task or replayed notification", err)
	}
	channels, err := restored.channelList(ctx, "reviewer")
	if err != nil || len(channels) != 1 || channels[0].Status != "cancelled" {
		t.Fatal("restored channel or cancellation missing", err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE vela.channels SET name='tampered' WHERE id=$1`, channel.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.verify(); err == nil {
		t.Fatal("tampered encrypted channel binding passed verification")
	}
	dispatch(true)
	check("failed", 1)
	post("delete")
	accessCall(t, h, "DELETE", "/v1/users/admin/channels/"+channel.ID, testAdmin, "", 404)
	accessCall(t, h, "DELETE", route+"/"+channel.ID, testAdmin, "", 204)
	dispatch(false)
	if got := accessCall(t, h, "GET", route, account.Token, "", 200).Body.String(); strings.TrimSpace(got) != "[]" {
		t.Fatal("deleted channel remained visible")
	}
}
