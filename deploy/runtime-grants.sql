-- Execute as the migration owner after -migrate, -restore or -import-v1.
-- The DBA pre-creates vela_runtime (LOGIN, no membership of the migration role).
BEGIN;
GRANT USAGE ON SCHEMA vela TO vela_runtime;
GRANT SELECT ON ALL TABLES IN SCHEMA vela TO vela_runtime;
GRANT UPDATE (generation,audit_seq,proposal_seq,event_seq) ON vela.control TO vela_runtime;
GRANT INSERT ON vela.revisions,vela.events,vela.token_names TO vela_runtime;
GRANT INSERT,UPDATE ON vela.namespaces,vela.heads,vela.proposals TO vela_runtime;
GRANT INSERT,UPDATE,DELETE ON vela.gray TO vela_runtime;
GRANT INSERT,DELETE ON vela.tokens,vela.changes TO vela_runtime;
GRANT INSERT,UPDATE ON vela.users TO vela_runtime;
GRANT INSERT,DELETE ON vela.sessions TO vela_runtime;
GRANT UPDATE (last_active) ON vela.sessions TO vela_runtime;
GRANT INSERT,DELETE ON vela.login_history,vela.sensitive_keys TO vela_runtime;
GRANT INSERT,UPDATE ON vela.login_alerts TO vela_runtime;
GRANT INSERT,DELETE ON vela.channels TO vela_runtime;
GRANT UPDATE (security_alerts) ON vela.channels TO vela_runtime;
GRANT INSERT,UPDATE ON vela.outbox TO vela_runtime;
COMMIT;
