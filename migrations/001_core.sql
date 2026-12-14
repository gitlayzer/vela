-- Applied atomically under a migration lock. Deliberately fail on existing objects.
CREATE SCHEMA vela;
REVOKE ALL ON SCHEMA vela FROM PUBLIC;
CREATE TABLE vela.control (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    schema_version int NOT NULL,
    key_id bytea NOT NULL CHECK(octet_length(key_id)=32),
    store_id text NOT NULL,
    generation bigint NOT NULL DEFAULT 0 CHECK(generation>=0),
    audit_seq bigint NOT NULL DEFAULT 0,
    proposal_seq bigint NOT NULL DEFAULT 0,
    event_seq bigint NOT NULL DEFAULT 0
);
CREATE TABLE vela.namespaces (
    id text PRIMARY KEY CHECK(id ~ '^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$'),
    name text NOT NULL CHECK(length(name) BETWEEN 1 AND 40),
    version bigint NOT NULL CHECK(version>0),
    require_approval boolean NOT NULL DEFAULT false,
    archived_at timestamptz,
    affected integer NOT NULL DEFAULT 0 CHECK(affected>=0),
    CHECK(id<>'public' OR archived_at IS NULL)
);
INSERT INTO vela.namespaces(id,name,version) VALUES ('public','默认空间',1);
CREATE TABLE vela.revisions (
    namespace text NOT NULL REFERENCES vela.namespaces(id),
    group_name text NOT NULL CHECK(group_name ~ '^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$'),
    data_id text NOT NULL CHECK(data_id ~ '^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$'),
    version bigint NOT NULL CHECK(version>0),
    seq bigint NOT NULL UNIQUE CHECK(seq>0),
    meta jsonb NOT NULL CHECK(jsonb_typeof(meta)='object'),
    body bytea NOT NULL CHECK(octet_length(body) BETWEEN 28 AND 1048604),
    PRIMARY KEY(namespace,group_name,data_id,version),
    CHECK((meta->>'version')::bigint=version AND (meta->>'seq')::bigint=seq AND meta->>'namespace'=namespace AND meta->>'group'=group_name AND meta->>'dataId'=data_id)
);
CREATE INDEX revisions_audit ON vela.revisions(namespace,seq DESC);
CREATE TABLE vela.heads (
    namespace text NOT NULL, group_name text NOT NULL, data_id text NOT NULL, version bigint NOT NULL,
    PRIMARY KEY(namespace,group_name,data_id),
    FOREIGN KEY(namespace,group_name,data_id,version) REFERENCES vela.revisions(namespace,group_name,data_id,version)
);
CREATE TABLE vela.gray (
    namespace text NOT NULL, group_name text NOT NULL, data_id text NOT NULL, payload bytea NOT NULL,
    PRIMARY KEY(namespace,group_name,data_id),
    FOREIGN KEY(namespace,group_name,data_id) REFERENCES vela.heads(namespace,group_name,data_id)
);
CREATE TABLE vela.proposals (
    id text PRIMARY KEY CHECK(id ~ '^[0-9a-f]{16}$'),
    namespace text NOT NULL REFERENCES vela.namespaces(id),
    status text NOT NULL CHECK(status IN ('pending','withdrawn','approved','rejected')),
    payload bytea NOT NULL
);
CREATE INDEX proposals_recent ON vela.proposals(namespace,id DESC);
CREATE INDEX proposals_pending ON vela.proposals(namespace,status,id DESC);
CREATE TABLE vela.events (id bigint PRIMARY KEY CHECK(id>0), detail jsonb NOT NULL);
CREATE TABLE vela.token_names (name text PRIMARY KEY);
CREATE TABLE vela.tokens (
    id text PRIMARY KEY, name text UNIQUE NOT NULL REFERENCES vela.token_names(name),
    hash text UNIQUE NOT NULL CHECK(hash ~ '^[a-f0-9]{64}$'), info jsonb NOT NULL
);
-- Durable journal of invalidations. A lagging consumer rebuilds if earlier rows expired.
CREATE TABLE vela.changes (
    generation bigint PRIMARY KEY CHECK(generation>0),
    keys text[] NOT NULL, grants_changed boolean NOT NULL,
    committed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
