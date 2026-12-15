package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/minio/sio"
)

func securityFixture(t *testing.T) (*Store, http.Handler, string) {
	t.Helper()
	s := storeFor(t)
	h := handlerFor(s)
	password := rand.Text()
	_, err := s.pool.Exec(t.Context(), `UPDATE vela.users SET password_hash=$1 WHERE name='admin'`, passwordHash(password))
	mustOK(t, err)
	return s, h, password
}

func TestSecurityDevices(t *testing.T) {
	s, h, password := securityFixture(t)
	body := bodyJSON(map[string]string{"name": "admin", "password": password})
	r := httptest.NewRequest("POST", "/v1/login", strings.NewReader(body))
	r.RemoteAddr = "192.0.2.20:2400"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Forwarded-For", "192.0.2.70")
	r.Header.Set("User-Agent", password)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var grant loginResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &grant) != nil {
		t.Fatal("login failed")
	}
	log := accessCall(t, h, "GET", "/v1/security/logins?result=success", grant.Token, "", 200).Body.String()
	if !strings.Contains(log, "192.0.2.20") || strings.Contains(log, "192.0.2.70") || strings.Contains(log, password) {
		t.Fatal("wrong trust boundary for login source")
	}
	var list struct {
		Items []onlineDevice `json:"items"`
	}
	get := func() {
		w := accessCall(t, h, "GET", "/v1/security/devices", grant.Token, "", 200)
		if strings.Contains(w.Body.String(), grant.Token) || strings.Contains(w.Body.String(), digest(grant.Token)) {
			t.Fatal("credential in device list")
		}
		mustOK(t, json.Unmarshal(w.Body.Bytes(), &list))
	}
	get()
	if len(list.Items) != 2 {
		t.Fatal("missing active device")
	}
	var other, current string
	for _, d := range list.Items {
		if d.Current {
			current = d.ID
		} else {
			other = d.ID
		}
	}
	if current == "" || other == "" || other == current {
		t.Fatal("incorrect current device")
	}
	_, err := s.pool.Exec(t.Context(), `UPDATE vela.sessions SET last_active=now()-interval '10 minutes' WHERE hash=$1`, digest(grant.Token))
	mustOK(t, err)
	get()
	first := list.Items[0].LastActive
	get()
	if time.Since(first) > time.Minute || !list.Items[0].LastActive.Equal(first) {
		t.Fatal("activity updates must be throttled")
	}
	viewer := testAccount(t, h, "observer", "viewer", []string{"public"})
	end := func(token, id string, confirm bool, status int) {
		accessCall(t, h, "POST", "/v1/security/revoke", token, bodyJSON(map[string]any{"account": "admin", "id": id, "confirm": confirm}), status)
	}
	end(viewer.Token, other, true, 403)
	end(grant.Token, other, false, 400)
	end(grant.Token, current, true, 404)
	end(grant.Token, other, true, 200)
	accessCall(t, h, "GET", "/v1/spaces", testAdmin, "", 401)
	get()
	if len(list.Items) != 1 || !list.Items[0].Current {
		t.Fatal("revoked the wrong device")
	}
	next := testLogin(t, h, "admin", password, false)
	accessCall(t, h, "POST", "/v1/security/revoke", grant.Token, `{"account":"admin","others":true,"confirm":true}`, 200)
	accessCall(t, h, "GET", "/v1/spaces", next, "", 401)
	if !strings.Contains(accessCall(t, h, "GET", "/v1/security/audit?scope=all", grant.Token, "", 200).Body.String(), "结束会话") {
		t.Fatal("missing revocation audit")
	}
}

func TestSecurityAuditRole(t *testing.T) {
	s, h, _ := securityFixture(t)
	viewer := testAccount(t, h, "viewer1", "viewer", []string{"public"})
	audit := testAccount(t, h, "auditor1", "auditor", nil)
	// A web-only auditor must not acquire an unusable SDK session or a false success event.
	password := rand.Text()
	_, changeErr := s.pool.Exec(t.Context(), `UPDATE vela.users SET password_hash=$1 WHERE name=$2`, passwordHash(password), audit.Name)
	mustOK(t, changeErr)
	gateway := newNacosGateway(s, true, false, 10)
	if _, e := gateway.login(t.Context(), audit.Name, password); !errors.Is(e, badCredentials) {
		t.Fatal("auditor obtained an SDK ticket")
	}
	var sessions, successes int
	mustOK(t, s.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM vela.sessions WHERE name=$1),
		(SELECT count(*) FROM vela.login_history WHERE account=$1 AND device='Nacos' AND result='success')`, audit.Name).Scan(&sessions, &successes))
	if sessions != 1 || successes != 0 {
		t.Fatal("rejected SDK login changed active sessions or recorded success")
	}
	accessCall(t, h, "GET", "/v1/security/logins?scope=all", viewer.Token, "", 403)
	accessCall(t, h, "GET", "/v1/security/devices?scope=all", audit.Token, "", 403)
	accessCall(t, h, "GET", "/v1/security/logins?scope=all", audit.Token, "", 200)
	accessCall(t, h, "GET", "/v1/security/audit?scope=all", audit.Token, "", 200)
	accessCall(t, h, "GET", "/v1/security/logins?account=admin", viewer.Token, "", 403)
	for _, p := range []string{"/v1/users", "/v1/configs?namespace=public", "/v1/backup", "/v1/export?namespace=public", "/v1/configs/public/g/id", "/v1/spaces/history"} {
		accessCall(t, h, "GET", p, audit.Token, "", 403)
	}
	accessCall(t, h, "POST", "/v1/users", testAdmin, `{"name":"auditbad","role":"auditor","spaces":["public"]}`, 400)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO vela.login_history(account,occurred_at,source_ip,device,result) SELECT 'admin',now()-n*interval '1 second','','HTTP API','failure' FROM generate_series(1,5005) n`)
	mustOK(t, err)
	mustOK(t, s.failedLogin(t.Context(), "admin", 0))
	var count int
	mustOK(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM vela.login_history`).Scan(&count))
	if count != 5000 {
		t.Fatal("history retention not enforced")
	}
	mustOK(t, s.syncFromDB(t.Context()))
	page := accessCall(t, h, "GET", "/v1/security/logins?scope=all&account=admin&result=failure&offset=25", audit.Token, "", 200)
	var result struct {
		Items []loginRecord
		More  bool
	}
	mustOK(t, json.Unmarshal(page.Body.Bytes(), &result))
	if !result.More || len(result.Items) != 25 {
		t.Fatal("pagination failed")
	}
	mustOK(t, s.verify())
}

func TestSecurityLockAlerts(t *testing.T) {
	s, h, password := securityFixture(t)
	ctx := t.Context()
	c, err := s.addChannel("admin", "admin", "security", "feishu", webhookCredentials{URL: fixtureHook("open.feishu.cn")})
	mustOK(t, err)
	accessCall(t, h, "POST", "/v1/security/channel", testAdmin, bodyJSON(map[string]any{"id": c.ID, "enabled": true}), 204)
	wrong := rand.Text()
	for range 9 {
		accessCall(t, h, "POST", "/v1/login", "", bodyJSON(map[string]string{"name": "admin", "password": wrong}), 401)
	}
	var count int
	mustOK(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM vela.login_alerts`).Scan(&count))
	if count != 1 {
		t.Fatal("expected a single alert for the lock transition")
	}
	var sent int
	receiver := notificationReceiver(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		sent++
		if !bytes.Contains(b, []byte("锁定")) || bytes.Contains(b, []byte(wrong)) || bytes.Contains(b, []byte(password)) || bytes.Contains(b, []byte("192.0.2.")) {
			t.Fatal("unsafe alert contents")
		}
		if sent == 1 {
			return hookResponse(503, ""), nil
		}
		return hookResponse(200, `{"code":0}`), nil
	})
	for i := 0; i < 2; i++ {
		found, e := s.dispatchLoginAlert(ctx, receiver)
		mustOK(t, e)
		if !found || sent != i+1 {
			t.Fatal("missing alert attempt")
		}
		found, e = s.dispatchLoginAlert(ctx, receiver)
		mustOK(t, e)
		if found {
			t.Fatal("ignored retry interval or duplicate completion")
		}
		_, e = s.pool.Exec(ctx, `UPDATE vela.login_alerts SET ready_at=now()`)
		mustOK(t, e)
	}
	result := accessCall(t, h, "GET", "/v1/security/logins?result=locked", testAdmin, "", 200).Body.String()
	if !strings.Contains(result, `"sent"`) || strings.Contains(result, wrong) {
		t.Fatal("missing redacted delivery status")
	}
	// Unbinding must cancel a deferred delivery now, not at its next retry.
	_, err = s.pool.Exec(ctx, `UPDATE vela.users SET failures=7,locked_until=NULL WHERE name='admin'`)
	mustOK(t, err)
	mustOK(t, s.failedLogin(ctx, "admin", 1))
	found, err := s.dispatchLoginAlert(ctx, notificationReceiver(func(*http.Request) (*http.Response, error) {
		return hookResponse(503, ""), nil
	}))
	mustOK(t, err)
	if !found {
		t.Fatal("missing retry fixture")
	}
	accessCall(t, h, "DELETE", "/v1/users/admin/channels/"+c.ID, testAdmin, "", 204)
	result = accessCall(t, h, "GET", "/v1/security/logins?result=locked", testAdmin, "", 200).Body.String()
	if !strings.Contains(result, `"cancelled"`) || !strings.Contains(result, `"sent"`) || strings.Contains(result, `"pending"`) {
		t.Fatal("unbind changed historical receipts or left a pending alert")
	}
}

func TestSecuritySensitivePaths(t *testing.T) {
	s, h, password := securityFixture(t)
	viewer := testAccount(t, h, "viewer2", "viewer", []string{"public"})
	app := accessMint(t, h, "agent", "app", []string{"public"}, nil)
	const root = "/v1/configs/public/g/key.txt"
	k := Key{Namespace: "public", Group: "g", DataID: "key.txt"}
	secret := rand.Text()
	put(t, s, k, 0, secret)
	var p Proposal
	proposal := accessCall(t, h, "POST", root+"/proposals", testAdmin, bodyJSON(map[string]any{"operation": "publish", "expectedVersion": 1, "format": "text", "content": secret, "note": secret}), 201)
	mustOK(t, json.Unmarshal(proposal.Body.Bytes(), &p))
	mark := `{"expectedVersion":1,"confirm":"public/g/key.txt","sensitive":true}`
	accessCall(t, h, "POST", root+"/sensitivity", viewer.Token, mark, 403)
	accessCall(t, h, "POST", root+"/sensitivity", testAdmin, mark, 204)
	noBody := func(w *httptest.ResponseRecorder) {
		if strings.Contains(w.Body.String(), secret) || strings.Contains(w.Body.String(), digest(secret)) {
			t.Fatal("sensitive value or digest was not masked")
		}
	}
	noBody(accessCall(t, h, "PUT", root+"/gray", testAdmin, bodyJSON(map[string]any{"expectedVersion": 1, "expectedGray": 0, "format": "text", "content": secret, "note": secret, "percent": 100}), 200))
	for _, token := range []string{viewer.Token, testAdmin} {
		for _, path := range []string{root + "/revisions/1", root + "/history", root + "/gray", "/v1/audit?namespace=public", "/v1/releases?namespace=public&id=" + p.ID, "/v1/configs?namespace=public", "/v1/export?namespace=public"} {
			noBody(accessCall(t, h, "GET", path, token, "", 200))
		}
		accessCall(t, h, "GET", root, token, "", 403)
		w := accessCall(t, h, "GET", "/v1/configs?namespace=public&content=true&q="+secret, token, "", 200)
		if strings.Contains(w.Body.String(), "key.txt") {
			t.Fatal("body search included a masked key")
		}
	}
	if accessCall(t, h, "GET", root, app.Token, "", 200).Body.String() != secret {
		t.Fatal("app access changed")
	}
	sdk := newNacosGateway(s, true, true, 10)
	wire := nacosKey{DataID: k.DataID, Group: k.Group, Tenant: k.Namespace}
	mustOK(t, sdk.authorize(identity{Principal: app.Principal}, wire))
	if !errors.Is(sdk.authorize(identity{Principal: viewer.Principal}, wire), forbidden) {
		t.Fatal("human SDK did not honor policy")
	}
	accessCall(t, h, "POST", root+"/reveal", viewer.Token, `{}`, 403)
	accessCall(t, h, "POST", root+"/reveal", testAdmin, `{"version":1}`, 400)
	noBody(accessCall(t, h, "POST", root+"/reveal", testAdmin, bodyJSON(map[string]any{"version": 1, "currentPassword": rand.Text()}), 403))
	for _, target := range []map[string]any{{"version": 1}, {"grayRevision": s.grayFor(k).Revision}, {"proposalId": p.ID}} {
		target["currentPassword"] = password
		got := accessCall(t, h, "POST", root+"/reveal", testAdmin, bodyJSON(target), 200)
		if !strings.Contains(got.Body.String(), secret) || got.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("explicit disclosure failed")
		}
	}
	audit := accessCall(t, h, "GET", "/v1/security/audit?scope=all", testAdmin, "", 200)
	noBody(audit)
	if strings.Count(audit.Body.String(), "查看敏感配置") != 3 {
		t.Fatal("missing audit")
	}
	dst := testPool(t)
	mustOK(t, restoreBackup(t.Context(), dst, s.dataKey, bytes.NewReader(readTestBackup(t, s))))
	hidden, e := isSensitive(t.Context(), dst, k)
	mustOK(t, e)
	if !hidden {
		t.Fatal("policy lost on restore")
	}
	accessCall(t, h, "POST", root+"/sensitivity", testAdmin, strings.Replace(mark, "true", "false", 1), 204)
	if accessCall(t, h, "GET", root, viewer.Token, "", 200).Body.String() != secret {
		t.Fatal("failed to remove policy")
	}

}

func TestSecuritySchemaTwo(t *testing.T) {
	ctx := t.Context()
	p := testPool(t)
	key := bytes.Repeat([]byte{71}, 32)
	s, err := newState(key)
	mustOK(t, err)
	_, err = p.Exec(ctx, coreSQL+"\n"+accountsSQL+"\n"+notificationsSQL)
	mustOK(t, err)
	_, err = p.Exec(ctx, `INSERT INTO vela.control(schema_version,key_id,store_id) VALUES(2,$1,'v2')`, s.mark)
	mustOK(t, err)
	_, err = p.Exec(ctx, `INSERT INTO vela.users(name,role,spaces,password_hash,must_change) VALUES('admin','admin',ARRAY['*'],$1,false)`, fixtureHash())
	mustOK(t, err)
	_, err = p.Exec(ctx, `INSERT INTO vela.sessions(hash,name,version,expires_at) VALUES($1,'admin',1,now()+interval '1 hour')`, digest(testAdmin))
	mustOK(t, err)
	var archive bytes.Buffer
	enc, err := sio.EncryptWriter(&archive, backupCipher(key))
	mustOK(t, err)
	_, err = io.WriteString(enc, schema2BackupMagic)
	mustOK(t, err)
	tx, err := p.Begin(ctx)
	mustOK(t, err)
	for _, table := range schema2BackupTables {
		tag, e := tx.Conn().PgConn().CopyTo(ctx, backupBlocks{enc}, "COPY "+table+" TO STDOUT (FORMAT binary)")
		mustOK(t, e)
		mustOK(t, binary.Write(enc, binary.BigEndian, uint32(0)))
		mustOK(t, binary.Write(enc, binary.BigEndian, tag.RowsAffected()))
	}
	mustOK(t, tx.Rollback(ctx))
	mustOK(t, enc.Close())
	mustOK(t, migrate(ctx, p, key))
	mustOK(t, migrate(ctx, p, key))
	migrated := openExistingFor(t, p, key)
	accessCall(t, handler(migrated, options{}), "GET", "/v1/security/devices", testAdmin, "", 200)
	dst := testPool(t)
	mustOK(t, restoreBackup(ctx, dst, key, &archive))
	restored := openExistingFor(t, dst, key)
	mustOK(t, restored.verify())
	accessCall(t, handler(restored, options{}), "GET", "/v1/spaces", testAdmin, "", 401)
}
