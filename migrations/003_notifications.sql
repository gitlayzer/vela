-- Webhook addresses are bearer credentials. Only store their authenticated
-- ciphertext and an owner-specific keyed fingerprint for deduplication.
CREATE TABLE vela.channels (
    id text PRIMARY KEY,
    owner text NOT NULL REFERENCES vela.users(name),
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 40),
    kind text NOT NULL CHECK (kind IN ('feishu','lark')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint)=32),
    payload bytea NOT NULL CHECK (octet_length(payload) BETWEEN 28 AND 2048),
    UNIQUE(owner,name), UNIQUE(owner,fingerprint)
);

-- A proposal and its deliveries commit together. A deleted channel cancels
-- outstanding work without leaving a second copy of its credentials behind.
CREATE TABLE vela.outbox (
    proposal_id text NOT NULL REFERENCES vela.proposals(id),
    channel_id text NOT NULL REFERENCES vela.channels(id) ON DELETE CASCADE,
    source_store text NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sending','sent','failed','cancelled')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts>=0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    ready_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (proposal_id,channel_id)
);
CREATE INDEX outbox_due ON vela.outbox(ready_at,proposal_id,channel_id)
    WHERE status IN ('pending','sending');
CREATE INDEX outbox_channel ON vela.outbox(channel_id,proposal_id DESC);
