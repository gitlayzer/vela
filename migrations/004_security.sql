-- Schema 3. Existing sessions keep their credential, version and expiry.
ALTER TABLE vela.users DROP CONSTRAINT users_role_check, DROP CONSTRAINT users_spaces_check;
ALTER TABLE vela.users ADD CONSTRAINT users_role_check CHECK (role IN ('admin','publisher','editor','viewer','auditor')),
    ADD CONSTRAINT users_spaces_check CHECK (CASE WHEN role='auditor' THEN cardinality(spaces)=0 ELSE cardinality(spaces) BETWEEN 1 AND 512 END);
ALTER TABLE vela.sessions ADD COLUMN device_id uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE,
    ADD COLUMN last_active timestamptz NOT NULL DEFAULT clock_timestamp(),
    ADD COLUMN source_ip text NOT NULL DEFAULT '', ADD COLUMN device text NOT NULL DEFAULT '未知设备';
ALTER TABLE vela.channels ADD COLUMN security_alerts boolean NOT NULL DEFAULT false CHECK (NOT security_alerts OR owner='admin');
CREATE TABLE vela.login_history (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(), account text NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(), source_ip text NOT NULL, device text NOT NULL,
    result text NOT NULL CHECK (result IN ('success','failure','locked'))
);
CREATE INDEX login_history_recent ON vela.login_history(occurred_at DESC,id DESC);
CREATE INDEX login_history_user ON vela.login_history(account,occurred_at DESC,id DESC);
CREATE TABLE vela.login_alerts (
    event_id uuid NOT NULL REFERENCES vela.login_history(id) ON DELETE CASCADE,
    channel_id text NOT NULL, source_store text NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','sending','sent','failed','cancelled')),
    attempts integer NOT NULL DEFAULT 0 CHECK(attempts>=0), ready_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(event_id,channel_id)
);
CREATE INDEX login_alerts_due ON vela.login_alerts(ready_at) WHERE status IN ('pending','sending');
-- A key-level policy survives deletion, rollback, re-creation and import.
CREATE TABLE vela.sensitive_keys (
    namespace text NOT NULL REFERENCES vela.namespaces(id),
    group_name text NOT NULL CHECK(group_name ~ '^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$'),
    data_id text NOT NULL CHECK(data_id ~ '^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$'),
    PRIMARY KEY(namespace,group_name,data_id)
);
