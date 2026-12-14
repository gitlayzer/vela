-- Only the server may initialize admin. Human access grants from schema 1
-- remain reserved for historical attribution but are never authenticated.
CREATE TABLE vela.users (
    name text PRIMARY KEY CHECK (name ~ '^[a-z][a-z0-9_.-]{2,47}$'),
    role text NOT NULL CHECK (role IN ('admin','publisher','editor','viewer')),
    spaces text[] NOT NULL CHECK (cardinality(spaces) BETWEEN 1 AND 512),
    password_hash text NOT NULL,
    must_change boolean NOT NULL DEFAULT true,
    disabled boolean NOT NULL DEFAULT false,
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    failures integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
    locked_until timestamptz,
    CHECK ((role = 'admin') = (name = 'admin')),
    CHECK (role <> 'admin' OR (NOT disabled AND spaces = ARRAY['*']))
);
CREATE TABLE vela.sessions (
    hash text PRIMARY KEY CHECK (hash ~ '^[0-9a-f]{64}$'),
    name text NOT NULL REFERENCES vela.users(name),
    version bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_account ON vela.sessions(name,created_at DESC);
CREATE INDEX sessions_expiration ON vela.sessions(expires_at);
ALTER TABLE vela.proposals ADD COLUMN assignee text REFERENCES vela.users(name);
ALTER TABLE vela.proposals ADD COLUMN author_name text;
CREATE INDEX proposals_inbox ON vela.proposals(assignee,namespace,id DESC);
CREATE INDEX proposals_open_author ON vela.proposals(author_name) WHERE status='pending';
