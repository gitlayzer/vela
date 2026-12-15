package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// Security alerts are opt-in and only the administrator may designate one of
// their own channels. Unsubscribing cancels outstanding work, even on re-enable.
func (a *api) alertChannel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID      string `json:"id"`
		Enabled *bool  `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Enabled == nil || in.ID == "" {
		fail(w, 400, "请指定渠道和开关状态")
		return
	}
	err := a.store.update(func(tx *writeTx) error {
		tag, err := tx.Exec(tx.ctx, `UPDATE vela.channels SET security_alerts=$2 WHERE owner='admin' AND id=$1`, in.ID, *in.Enabled)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return missing
		}
		action := "启用锁定告警"
		if !*in.Enabled {
			action = "停用锁定告警"
			tx.batch.Queue(`UPDATE vela.login_alerts SET status='cancelled' WHERE channel_id=$1 AND status IN ('pending','sending')`, in.ID)
		}
		return logEvent(tx, "", action, principal(r).Name, in.ID)
	}, a.guard(r))
	if err != nil {
		report(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Lease a single receipt; the event/channel key deduplicates lock transitions.
// Never send source IPs, device strings, credentials or user-provided text.
func (s *Store) dispatchLoginAlert(ctx context.Context, transport http.RoundTripper) (bool, error) {
	var event, channel string
	var attempts int
	err := s.pool.QueryRow(ctx, `WITH due AS (
  SELECT event_id,channel_id FROM vela.login_alerts WHERE status IN ('pending','sending') AND ready_at<=now()
  AND EXISTS(SELECT 1 FROM vela.control WHERE singleton AND store_id=$1 AND key_id=$2 AND schema_version=$3)
  ORDER BY ready_at,event_id,channel_id LIMIT 1 FOR UPDATE SKIP LOCKED)
  UPDATE vela.login_alerts a SET status='sending',attempts=a.attempts+1,ready_at=now()+interval '45 seconds'
  FROM due WHERE a.event_id=due.event_id AND a.channel_id=due.channel_id
  RETURNING a.event_id::text,a.channel_id,a.attempts`, s.storeID, s.mark, schemaVersion).Scan(&event, &channel, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var account string
	var when time.Time
	var fingerprint, payload []byte
	c := channelInfo{ID: channel}
	err = s.pool.QueryRow(ctx, `SELECT c.kind,c.name,c.fingerprint,c.payload,h.account,h.occurred_at
  FROM vela.login_alerts a JOIN vela.login_history h ON h.id=a.event_id
  JOIN vela.control v ON v.singleton AND v.store_id=a.source_store
  JOIN vela.channels c ON c.id=a.channel_id AND c.owner='admin' AND c.security_alerts
  WHERE a.event_id=$1::uuid AND a.channel_id=$2 AND a.status='sending' AND a.attempts=$3 AND a.ready_at>now()
  AND h.result='locked' AND h.occurred_at>now()-interval '24 hours' AND v.store_id=$4 AND v.key_id=$5 AND v.schema_version=$6`, event, channel, attempts, s.storeID, s.mark, schemaVersion).Scan(&c.Kind, &c.Name, &fingerprint, &payload, &account, &when)
	status, delay := "cancelled", 0
	if err == nil {
		status = "failed"
		if hook, ok := s.openHook("admin", c, fingerprint, payload); ok && attempts <= len(notificationBackoff)+1 && accountName.MatchString(account) {
			status = hook.send(ctx, transport, "Vela 星帆 · 账号锁定告警\n账号 "+account+" 连续验证失败，已临时锁定。\n时间 "+when.UTC().Format(time.RFC3339)+"\n事件 "+event)
			if status == "pending" {
				if attempts <= len(notificationBackoff) {
					delay = notificationBackoff[attempts-1]
				} else {
					status = "failed"
				}
			}
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return true, err
	}
	_, err = s.pool.Exec(ctx, `UPDATE vela.login_alerts SET status=$4,ready_at=now()+$5::integer*interval '1 second'
  WHERE event_id=$1::uuid AND channel_id=$2 AND attempts=$3 AND status='sending'
  AND EXISTS(SELECT 1 FROM vela.control WHERE singleton AND store_id=$6 AND key_id=$7 AND schema_version=$8)`, event, channel, attempts, status, delay, s.storeID, s.mark, schemaVersion)
	return true, err
}
