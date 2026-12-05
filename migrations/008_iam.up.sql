-- 008_iam.up.sql
-- The IAM schema (spec/2026-12-05 TRD - IAM §4, §7.1): users are in groups,
-- groups have roles, roles have access entries (one per API route or console
-- page, synced from internal/iam/catalog), and every identity or access
-- change goes into iam.audit_log, append-only and hash-chained.
-- users and auth_token_history stay in public (TRD §3, amended).
BEGIN;

ALTER TABLE users
    ADD COLUMN status              TEXT        NOT NULL DEFAULT 'active'
        CONSTRAINT users_status_valid CHECK (status IN ('active', 'disabled')),
    ADD COLUMN disabled_at         TIMESTAMPTZ,
    ADD COLUMN password_changed_at TIMESTAMPTZ,
    ADD CONSTRAINT users_disabled_at CHECK ((status = 'disabled') = (disabled_at IS NOT NULL));

CREATE SCHEMA iam;

CREATE TABLE iam.groups (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    code        TEXT        NOT NULL,
    name        TEXT        NOT NULL,
    description TEXT        NOT NULL DEFAULT '',
    created_by  TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT groups_code_key        UNIQUE (code),
    CONSTRAINT groups_code_format     CHECK (code ~ '^[a-z][a-z0-9-]{1,49}$'),
    CONSTRAINT groups_name_len        CHECK (char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT groups_description_len CHECK (char_length(description) <= 500),
    CONSTRAINT groups_created_by_len  CHECK (char_length(created_by) BETWEEN 1 AND 100)
);

CREATE TABLE iam.roles (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    code        TEXT        NOT NULL,
    name        TEXT        NOT NULL,
    description TEXT        NOT NULL DEFAULT '',
    -- Grants of a privileged role raise the iam-privileged-grant alert (TRD §7.2).
    privileged  BOOLEAN     NOT NULL DEFAULT false,
    created_by  TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT roles_code_key        UNIQUE (code),
    CONSTRAINT roles_code_format     CHECK (code ~ '^[a-z][a-z0-9-]{1,49}$'),
    CONSTRAINT roles_name_len        CHECK (char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT roles_description_len CHECK (char_length(description) <= 500),
    CONSTRAINT roles_created_by_len  CHECK (char_length(created_by) BETWEEN 1 AND 100)
);

-- One row per API route or console page. Written only by the catalog sync
-- (internal/iam/catalog), never by the API. A route removed from the code
-- gets retired_at, which takes it out of everyone's access; the row stays
-- for the audit trail.
CREATE TABLE iam.access (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    code        TEXT        NOT NULL,
    kind        TEXT        NOT NULL,
    service     TEXT        NOT NULL,
    method      TEXT,                 -- api only
    path        TEXT        NOT NULL, -- Gin route template (api) or SPA route (page)
    description TEXT        NOT NULL DEFAULT '',
    retired_at  TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT access_code_key        UNIQUE (code),
    CONSTRAINT access_code_format     CHECK (code ~ '^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$'),
    CONSTRAINT access_kind_valid      CHECK (kind IN ('api', 'page')),
    CONSTRAINT access_method_for_api  CHECK ((kind = 'api') = (method IS NOT NULL)),
    CONSTRAINT access_method_valid    CHECK (method IN ('GET', 'POST', 'PUT', 'PATCH', 'DELETE')),
    CONSTRAINT access_service_len     CHECK (char_length(service) BETWEEN 1 AND 50),
    CONSTRAINT access_path_len        CHECK (char_length(path) BETWEEN 1 AND 200),
    CONSTRAINT access_description_len CHECK (char_length(description) <= 500)
);
CREATE UNIQUE INDEX access_route_key ON iam.access (service, method, path) WHERE kind = 'api';
CREATE UNIQUE INDEX access_page_key  ON iam.access (service, path) WHERE kind = 'page';

CREATE TABLE iam.role_access (
    role_id    UUID        NOT NULL REFERENCES iam.roles (id) ON DELETE RESTRICT,
    access_id  UUID        NOT NULL REFERENCES iam.access (id) ON DELETE RESTRICT,
    granted_by TEXT        NOT NULL,
    granted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT role_access_pkey           PRIMARY KEY (role_id, access_id),
    CONSTRAINT role_access_granted_by_len CHECK (char_length(granted_by) BETWEEN 1 AND 100)
);
CREATE INDEX role_access_access_idx ON iam.role_access (access_id);

CREATE TABLE iam.group_roles (
    group_id   UUID        NOT NULL REFERENCES iam.groups (id) ON DELETE RESTRICT,
    role_id    UUID        NOT NULL REFERENCES iam.roles (id) ON DELETE RESTRICT,
    granted_by TEXT        NOT NULL,
    granted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT group_roles_pkey           PRIMARY KEY (group_id, role_id),
    CONSTRAINT group_roles_granted_by_len CHECK (char_length(granted_by) BETWEEN 1 AND 100)
);
CREATE INDEX group_roles_role_idx ON iam.group_roles (role_id);

CREATE TABLE iam.user_groups (
    user_id    UUID        NOT NULL REFERENCES public.users (id) ON DELETE RESTRICT,
    group_id   UUID        NOT NULL REFERENCES iam.groups (id) ON DELETE RESTRICT,
    granted_by TEXT        NOT NULL,
    granted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ, -- NULL: permanent (TRD §4.1)
    reason     TEXT        NOT NULL,
    CONSTRAINT user_groups_pkey           PRIMARY KEY (user_id, group_id),
    CONSTRAINT user_groups_granted_by_len CHECK (char_length(granted_by) BETWEEN 1 AND 100),
    CONSTRAINT user_groups_reason_len     CHECK (char_length(reason) BETWEEN 10 AND 500)
);
CREATE INDEX user_groups_group_idx   ON iam.user_groups (group_id);
CREATE INDEX user_groups_expires_idx ON iam.user_groups (expires_at) WHERE expires_at IS NOT NULL;

-- The audit trail (TRD §7.1). hash = sha256(prev_hash || canonical row),
-- computed by internal/iam/audit, which also sets occurred_at so the hashed
-- and stored values are the same.
CREATE TABLE iam.audit_log (
    id            BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at   TIMESTAMPTZ NOT NULL,
    actor_user_id UUID        REFERENCES public.users (id) ON DELETE RESTRICT,
    actor_kind    TEXT        NOT NULL,
    actor_ip      INET,
    user_agent    TEXT,
    request_id    TEXT,
    action        TEXT        NOT NULL,
    target_type   TEXT        NOT NULL,
    target_id     TEXT        NOT NULL,
    before        JSONB,
    after         JSONB,
    reason        TEXT,
    prev_hash     CHAR(64)    NOT NULL,
    hash          CHAR(64)    NOT NULL,
    CONSTRAINT audit_log_hash_key          UNIQUE (hash),
    CONSTRAINT audit_log_actor_kind_valid  CHECK (actor_kind IN ('user', 'system', 'cli')),
    CONSTRAINT audit_log_actor_user        CHECK ((actor_kind = 'user') = (actor_user_id IS NOT NULL)),
    CONSTRAINT audit_log_hash_format       CHECK (hash ~ '^[0-9a-f]{64}$' AND prev_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT audit_log_action_len        CHECK (char_length(action) BETWEEN 1 AND 100),
    CONSTRAINT audit_log_target_len        CHECK (char_length(target_type) BETWEEN 1 AND 50 AND char_length(target_id) BETWEEN 1 AND 200),
    CONSTRAINT audit_log_ua_len            CHECK (char_length(user_agent) <= 512),
    CONSTRAINT audit_log_request_id_len    CHECK (char_length(request_id) <= 100),
    CONSTRAINT audit_log_reason_len        CHECK (char_length(reason) <= 500)
);
CREATE INDEX audit_log_target_idx ON iam.audit_log (target_type, target_id, id DESC);
CREATE INDEX audit_log_actor_idx  ON iam.audit_log (actor_user_id, id DESC) WHERE actor_user_id IS NOT NULL;
CREATE INDEX audit_log_action_idx ON iam.audit_log (action, id DESC);
CREATE INDEX audit_log_time_idx   ON iam.audit_log (occurred_at);

CREATE FUNCTION iam.audit_log_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only (% not allowed)', TG_OP;
END;
$$;

CREATE TRIGGER audit_log_guard_row
    BEFORE UPDATE OR DELETE ON iam.audit_log
    FOR EACH ROW EXECUTE FUNCTION iam.audit_log_guard();

CREATE TRIGGER audit_log_guard_truncate
    BEFORE TRUNCATE ON iam.audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION iam.audit_log_guard();

COMMIT;
