package feishu

import _ "embed"

//go:embed digest.sql
var DigestMigration string

//go:embed digest_sources.sql
var DigestSourcesMigration string

//go:embed work_question_digest.sql
var WorkQuestionDigestMigration string

//go:embed worker_digest.sql
var WorkerDigestMigration string

// Migration stores explicitly bound chat channels and durable message delivery.
const Migration = `-- +goose Up
CREATE TABLE feishu_pairings (
    code_hash TEXT PRIMARY KEY,
    app_id TEXT NOT NULL,
    label TEXT NOT NULL,
    profile TEXT NOT NULL,
    cwd TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    used_at TEXT NOT NULL DEFAULT '',
    revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX feishu_pairing_app ON feishu_pairings(app_id, expires_at);
CREATE TABLE feishu_bindings (
    id TEXT PRIMARY KEY,
    app_id TEXT NOT NULL,
    chat_id TEXT NOT NULL,
    chat_type TEXT NOT NULL,
    label TEXT NOT NULL,
    profile TEXT NOT NULL,
    cwd TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    revision INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    unbound_at TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX feishu_active_chat ON feishu_bindings(app_id,chat_id) WHERE unbound_at='';
CREATE TABLE feishu_inbox (
    app_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    binding_id TEXT NOT NULL REFERENCES feishu_bindings(id),
    pending_id TEXT REFERENCES pending_events(id),
    received_at TEXT NOT NULL,
    delivery_revoked_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(app_id,message_id)
);
CREATE INDEX feishu_run_inputs_lookup ON run_inputs(pending_id,run_id);
CREATE INDEX feishu_pending_inbox ON feishu_inbox(app_id,pending_id) WHERE pending_id IS NOT NULL;
CREATE TABLE feishu_outbox (
    app_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('pair','terminal','result')),
    uuid TEXT NOT NULL UNIQUE,
    text TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT NOT NULL,
    first_attempt_at TEXT NOT NULL DEFAULT '',
    sent_at TEXT NOT NULL DEFAULT '',
    abandoned_at TEXT NOT NULL DEFAULT '',
    reply_id TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(app_id,message_id,kind),
    FOREIGN KEY(app_id,message_id) REFERENCES feishu_inbox(app_id,message_id)
);
CREATE INDEX feishu_outbox_due ON feishu_outbox(app_id,next_attempt_at) WHERE sent_at='' AND abandoned_at='';
`

//go:embed private_chat.sql
var PrivateChatMigration string

// PrivateWorkerProfileMigration repairs retryable private turns saved before
// the binding's executor was recorded independently of the chat profile.
const PrivateWorkerProfileMigration = `-- +goose Up
UPDATE manager_chat_turns
SET request_json=json_remove(json_set(request_json,'$.worker_profile',json_extract(request_json,'$.profile')),'$.profile')
WHERE id IN (SELECT i.turn_id FROM feishu_inbox i JOIN feishu_bindings b ON b.id=i.binding_id
             WHERE b.chat_type='p2p' AND i.turn_id IS NOT NULL)
  AND state IN ('queued','thinking','failed')
  AND json_extract(request_json,'$.profile') IN ('codex','dsh')
  AND json_type(request_json,'$.worker_profile') IS NULL;
`

//go:embed origin_reply.sql
var OriginReplyMigration string

//go:embed work_result_digest.sql
var WorkResultDigestMigration string

// Keep the same private ownership for independent Workers and their result turns.
const IndependentDigestMigration = `-- +goose Up
DROP VIEW feishu_staged_manager_runs;
CREATE VIEW feishu_staged_manager_runs AS
 SELECT d.run_id,d.original_turn FROM manager_chat_result_dispatches d
 JOIN manager_chat_turns t ON t.id=d.original_turn
 WHERE t.decision='delegate_work' OR EXISTS(SELECT 1 FROM manager_work_result_stages s WHERE s.original_turn=t.id);
`

//go:embed deferred_delivery.sql
var DeferredDeliveryMigration string

//go:embed group_plan_digest.sql
var GroupPlanDigestMigration string

//go:embed web_origin_digest.sql
var WebOriginDigestMigration string

//go:embed legacy_input_origin.sql
var LegacyInputOriginMigration string

//go:embed web_attention_digest.sql
var WebAttentionDigestMigration string

//go:embed web_work_digest.sql
var WebWorkDigestMigration string
