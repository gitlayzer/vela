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
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// No proxy, redirects or ambient headers. Only a validated provider URL from
// the authenticated channel record can receive a POST.
func (s *Store) runNotifications(ctx context.Context, publicURL string) {
	transport := &http.Transport{MaxIdleConns: 4, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 16 << 10}
	defer transport.CloseIdleConnections()
	var workers sync.WaitGroup
	for range 2 {
		workers.Go(func() { s.runNotificationWorker(ctx, publicURL, transport) })
	}
	workers.Wait()
}

func (s *Store) runNotificationWorker(ctx context.Context, publicURL string, transport http.RoundTripper) {
	if transport == nil {
		return
	}
	for ctx.Err() == nil {
		wait := time.Second
		if s.ready() {
			jobCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			alert, err := s.dispatchLoginAlert(jobCtx, transport)
			found := false
			if err == nil {
				found, err = s.dispatchNotification(jobCtx, publicURL, transport)
			}
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Warn("通知任务存储异常", "code", dbCode(err))
				wait = 5 * time.Second
			} else if found || alert {
				continue
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

var notificationBackoff = [...]int{30, 120, 600, 1800}

type delivery struct {
	proposal, channel string
	attempt           int
	expired           bool
}

// A short single-statement lease is committed before doing network I/O.
// attempts fences a late completion from a previous lease. A crash between
// provider acceptance and receipt storage can result in a duplicate message.
func (s *Store) dispatchNotification(ctx context.Context, publicURL string, transport http.RoundTripper) (bool, error) {
	var job delivery
	err := s.pool.QueryRow(ctx, `WITH due AS (
		SELECT proposal_id,channel_id FROM vela.outbox
		WHERE status IN ('pending','sending') AND ready_at<=now()
		AND EXISTS(SELECT 1 FROM vela.control WHERE singleton AND store_id=$1 AND key_id=$2 AND schema_version=$3)
		ORDER BY ready_at,proposal_id,channel_id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE vela.outbox AS o SET status='sending',attempts=o.attempts+1,ready_at=now()+interval '45 seconds'
		FROM due WHERE o.proposal_id=due.proposal_id AND o.channel_id=due.channel_id
		RETURNING o.proposal_id,o.channel_id,o.attempts,o.created_at < now()-interval '24 hours'`, s.storeID, s.mark, schemaVersion).
		Scan(&job.proposal, &job.channel, &job.attempt, &job.expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	state, delay := "failed", 0
	switch {
	case job.expired:
		state = "cancelled"
	case job.attempt <= len(notificationBackoff)+1:
		state, err = s.deliverNotification(ctx, job, publicURL, transport)
		if err != nil {
			return true, err // Lease will expire even if the database went away.
		}
		if state == "pending" {
			if job.attempt <= len(notificationBackoff) {
				delay = notificationBackoff[job.attempt-1]
			} else {
				state = "failed"
			}
		}
	}
	_, err = s.pool.Exec(ctx, `UPDATE vela.outbox SET status=$4,ready_at=now()+$5::integer*interval '1 second'
		WHERE proposal_id=$1 AND channel_id=$2 AND attempts=$3 AND status='sending'
		AND EXISTS(SELECT 1 FROM vela.control WHERE singleton AND store_id=$6 AND key_id=$7 AND schema_version=$8)`,
		job.proposal, job.channel, job.attempt, state, delay, s.storeID, s.mark, schemaVersion)
	return true, err
}

func (s *Store) deliverNotification(ctx context.Context, job delivery, publicURL string, transport http.RoundTripper) (string, error) {
	var owner, ns string
	var payload, fingerprint, sealedProposal []byte
	c := channelInfo{ID: job.channel}
	// Recheck assignment and live grants on every attempt. A restored store
	// must never deliver an old task, even if its channel is still present.
	err := s.pool.QueryRow(ctx, `SELECT c.owner,c.kind,c.name,c.fingerprint,c.payload,p.namespace,p.payload
		FROM vela.outbox o JOIN vela.control v ON v.singleton AND v.store_id=o.source_store
		JOIN vela.channels c ON c.id=o.channel_id JOIN vela.users u ON u.name=c.owner
		JOIN vela.proposals p ON p.id=o.proposal_id AND p.assignee=c.owner
		JOIN vela.namespaces n ON n.id=p.namespace
		WHERE o.proposal_id=$1 AND o.channel_id=$2 AND o.attempts=$3 AND o.status='sending' AND o.ready_at>now()
		AND v.store_id=$4 AND v.key_id=$5 AND v.schema_version=$6
		AND NOT u.disabled AND NOT u.must_change AND n.archived_at IS NULL AND p.status='pending'
		AND (u.role='admin' OR (u.role='publisher' AND p.namespace=ANY(u.spaces)))`,
		job.proposal, job.channel, job.attempt, s.storeID, s.mark, schemaVersion).Scan(&owner, &c.Kind, &c.Name, &fingerprint, &payload, &ns, &sealedProposal)
	if errors.Is(err, pgx.ErrNoRows) {
		return "cancelled", nil
	}
	if err != nil {
		return "", err
	}
	hook, ok := s.openHook(owner, c, fingerprint, payload)
	if !ok {
		return "failed", nil
	}
	// Decode only routing metadata. Never include change notes or values.
	var p struct {
		Key
		ID, Assignee, Status string
	}
	raw, err := s.decode(proposals, []byte(job.proposal), sealedProposal)
	if err != nil || json.Unmarshal(raw, &p) != nil || !p.Key.Valid() || p.ID != job.proposal || p.Namespace != ns || p.Assignee != owner || p.Status != "pending" {
		return "failed", nil
	}
	text := "Vela 星帆 · 配置变更待审批\n配置 " + p.Key.String() + "\n申请编号 " + p.ID
	if publicURL != "" {
		text += "\n" + publicURL + "/#/approvals/" + ns + "/" + p.ID
	}
	return hook.send(ctx, transport, text), nil
}

func (v webhookCredentials) send(ctx context.Context, transport http.RoundTripper, text string) string {
	if transport == nil {
		return "failed"
	}
	body := map[string]any{"msg_type": "text", "content": map[string]string{"text": text}}
	if v.Secret != "" {
		// Feishu/Lark custom bots use timestamp + LF + secret as the HMAC
		// key, and the empty byte sequence as the message.
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(ts+"\n"+v.Secret))
		body["timestamp"], body["sign"] = ts, base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return "failed"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.URL, bytes.NewReader(encoded))
	if err != nil {
		return "failed"
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	client := &http.Client{Timeout: 6 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "pending" // net/http errors can contain the full secret URL.
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 || resp.StatusCode == 408 || resp.StatusCode >= 500 {
		return "pending"
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "failed"
	}
	const limit = 16 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var result struct {
		Code       *int `json:"code"`
		StatusCode *int `json:"StatusCode"`
	}
	if err != nil || len(data) > limit || json.Unmarshal(data, &result) != nil ||
		result.Code == nil && result.StatusCode == nil || result.Code != nil && *result.Code != 0 ||
		result.StatusCode != nil && *result.StatusCode != 0 {
		return "pending"
	}
	return "sent"
}
