-- ---------------------------------------------------------------------------------------------
-- Copyright (c) 2026 Sudosy Labs. All rights reserved.
-- Licensed under the GNU Affero General Public License, version 3 only.
-- See LICENSE in the server module root for license information.
-- SPDX-License-Identifier: AGPL-3.0-only
-- ---------------------------------------------------------------------------------------------
--
-- Pre-release schema baseline. Existing development databases must be
-- recreated; there is no upgrade path from earlier development migration
-- sets. Temporal columns use timestamptz. Soft archive uses nullable
-- archived_at. Open-ended intervals and optional lifecycle instants use NULL
-- rather than integer zero sentinels. Revision columns match domain optimistic
-- concurrency where applicable.

CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- ---------------------------------------------------------------------------
-- Structural academic domain
-- ---------------------------------------------------------------------------

CREATE TABLE institutions (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    name varchar(64) NOT NULL,
    display_name varchar(512) NOT NULL,
    description varchar(4096) NOT NULL DEFAULT '',
    exam_resource_max_count integer NOT NULL DEFAULT 10 CHECK (exam_resource_max_count BETWEEN 1 AND 100),
    exam_resource_max_bytes bigint NOT NULL DEFAULT 10485760 CHECK (exam_resource_max_bytes BETWEEN 1 AND 104857600),
    exam_workspace_max_entries integer NOT NULL DEFAULT 500 CHECK (exam_workspace_max_entries BETWEEN 1 AND 5000),
    exam_workspace_max_file_bytes bigint NOT NULL DEFAULT 10485760 CHECK (exam_workspace_max_file_bytes BETWEEN 1 AND 104857600),
    exam_workspace_max_total_bytes bigint NOT NULL DEFAULT 52428800 CHECK (
        exam_workspace_max_total_bytes BETWEEN exam_workspace_max_file_bytes AND 1073741824
    ),
    singleton boolean NOT NULL DEFAULT true CHECK (singleton),
    CONSTRAINT institutions_name_key UNIQUE (name),
    CONSTRAINT institutions_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX institutions_singleton_key
    ON institutions (singleton) WHERE archived_at IS NULL;

CREATE TABLE academic_units (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    institution_id varchar(26) NOT NULL REFERENCES institutions(id),
    parent_id varchar(26) REFERENCES academic_units(id),
    kind varchar(32) NOT NULL DEFAULT 'other'
        CHECK (kind IN ('faculty', 'school', 'department', 'office', 'other')),
    name varchar(64) NOT NULL,
    display_name varchar(512) NOT NULL,
    description varchar(4096) NOT NULL DEFAULT '',
    CONSTRAINT academic_units_parent_id_not_self_check CHECK (parent_id IS NULL OR parent_id <> id),
    CONSTRAINT academic_units_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX academic_units_institution_id_parent_id_name_key
    ON academic_units (institution_id, name) WHERE archived_at IS NULL;
CREATE INDEX academic_units_institution_id_parent_id_idx
    ON academic_units (parent_id) WHERE archived_at IS NULL;
CREATE INDEX academic_units_directory_search_idx
    ON academic_units USING gin (name gin_trgm_ops, display_name gin_trgm_ops)
    WHERE archived_at IS NULL;

CREATE TABLE programmes (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    academic_unit_id varchar(26) NOT NULL REFERENCES academic_units(id),
    kind varchar(32) NOT NULL DEFAULT 'other'
        CHECK (kind IN ('undergraduate', 'postgraduate', 'other')),
    name varchar(64) NOT NULL,
    display_name varchar(512) NOT NULL,
    description varchar(4096) NOT NULL DEFAULT '',
    CONSTRAINT programmes_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX programmes_academic_unit_id_name_key
    ON programmes (academic_unit_id, name) WHERE archived_at IS NULL;
CREATE INDEX programmes_directory_search_idx
    ON programmes USING gin (name gin_trgm_ops, display_name gin_trgm_ops)
    WHERE archived_at IS NULL;

CREATE TABLE programme_levels (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    programme_id varchar(26) NOT NULL REFERENCES programmes(id),
    name varchar(64) NOT NULL,
    display_name varchar(512) NOT NULL,
    description varchar(4096) NOT NULL DEFAULT '',
    CONSTRAINT programme_levels_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX programme_levels_programme_id_name_key
    ON programme_levels (programme_id, name) WHERE archived_at IS NULL;
CREATE INDEX programme_levels_directory_search_idx
    ON programme_levels USING gin (name gin_trgm_ops, display_name gin_trgm_ops)
    WHERE archived_at IS NULL;

CREATE TABLE academic_periods (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    owner_type varchar(32) NOT NULL CHECK (owner_type IN ('institution', 'academic_unit')),
    institution_id varchar(26) REFERENCES institutions(id),
    academic_unit_id varchar(26) REFERENCES academic_units(id),
    name varchar(64) NOT NULL,
    display_name varchar(512) NOT NULL,
    description varchar(4096) NOT NULL DEFAULT '',
    start_at timestamptz NOT NULL,
    end_at timestamptz NOT NULL,
    CONSTRAINT academic_periods_owner_check CHECK (
        (owner_type = 'institution' AND institution_id IS NOT NULL AND academic_unit_id IS NULL)
        OR (owner_type = 'academic_unit' AND institution_id IS NULL AND academic_unit_id IS NOT NULL)
    ),
    CONSTRAINT academic_periods_start_at_end_at_check CHECK (end_at > start_at),
    CONSTRAINT academic_periods_lifecycle_check CHECK (updated_at >= created_at)
);

-- Period pages order by start, and the active_at filter narrows by it.
CREATE INDEX academic_periods_start_at_idx
    ON academic_periods (start_at, name, id) WHERE archived_at IS NULL;
CREATE UNIQUE INDEX academic_periods_institution_id_name_key
    ON academic_periods (institution_id, name)
    WHERE owner_type = 'institution' AND archived_at IS NULL;
CREATE UNIQUE INDEX academic_periods_academic_unit_id_name_key
    ON academic_periods (academic_unit_id, name)
    WHERE owner_type = 'academic_unit' AND archived_at IS NULL;
CREATE INDEX academic_periods_directory_search_idx
    ON academic_periods USING gin (name gin_trgm_ops, display_name gin_trgm_ops)
    WHERE archived_at IS NULL;

CREATE TABLE classes (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    mail_audience_revision bigint NOT NULL DEFAULT 0 CHECK (mail_audience_revision >= 0),
    programme_level_id varchar(26) NOT NULL REFERENCES programme_levels(id),
    academic_period_id varchar(26) NOT NULL REFERENCES academic_periods(id),
    name varchar(64) NOT NULL,
    display_name varchar(512) NOT NULL,
    description varchar(4096) NOT NULL DEFAULT '',
    CONSTRAINT classes_id_academic_period_id_key UNIQUE (id, academic_period_id),
    CONSTRAINT classes_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX classes_programme_level_id_academic_period_id_name_key
    ON classes (programme_level_id, academic_period_id, name) WHERE archived_at IS NULL;
CREATE INDEX classes_academic_period_id_idx
    ON classes (academic_period_id) WHERE archived_at IS NULL;
CREATE INDEX classes_directory_search_idx
    ON classes USING gin (name gin_trgm_ops, display_name gin_trgm_ops)
    WHERE archived_at IS NULL;

-- ---------------------------------------------------------------------------
-- Durable finite background work
-- ---------------------------------------------------------------------------

CREATE TABLE jobs (
    id varchar(26) PRIMARY KEY,
    type varchar(64) NOT NULL,
    status varchar(24) NOT NULL CHECK (status IN ('queued', 'running', 'cancel_requested', 'succeeded', 'failed', 'canceled')),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    available_at timestamptz NOT NULL,
    started_at timestamptz,
    completed_at timestamptz,
    command jsonb NOT NULL,
    checkpoint jsonb,
    result jsonb,
    public_error_code varchar(128) NOT NULL DEFAULT '',
    dedupe_key varchar(255) NOT NULL,
    dedupe_policy varchar(16) NOT NULL DEFAULT 'active' CHECK (dedupe_policy IN ('active', 'permanent')),
    attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    maximum_attempts integer NOT NULL CHECK (maximum_attempts > 0),
    work_reserved integer NOT NULL DEFAULT 0 CHECK (work_reserved >= 0),
    progress_current bigint,
    progress_total bigint,
    progress_stage varchar(64),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    -- The operator who started the Job; NULL for recurring and system work.
    -- The foreign key follows the users table.
    created_by_user_id varchar(26),
    CONSTRAINT jobs_lifecycle_check CHECK (
        updated_at >= created_at AND attempt_count <= maximum_attempts AND
        ((status IN ('succeeded', 'failed', 'canceled')) = (completed_at IS NOT NULL)) AND
        ((progress_current IS NULL AND progress_total IS NULL AND progress_stage IS NULL) OR
         (progress_current >= 0 AND progress_total > 0 AND progress_current <= progress_total AND progress_stage <> '')) AND
        octet_length(command::text) <= 65536 AND
        (checkpoint IS NULL OR octet_length(checkpoint::text) <= 65536) AND
        (result IS NULL OR octet_length(result::text) <= 65536)
    )
);

CREATE INDEX jobs_claim_idx ON jobs (available_at, created_at, id) WHERE status = 'queued';
-- Each worker claims one type, so its claim reads only that type's due Jobs:
-- a backlog of one type never slows another type's claims.
CREATE INDEX jobs_claim_type_idx ON jobs (type, available_at, created_at, id) WHERE status = 'queued';
CREATE UNIQUE INDEX jobs_active_type_dedupe_key_idx ON jobs (type, dedupe_key)
    WHERE dedupe_policy = 'active' AND status IN ('queued', 'running', 'cancel_requested');
CREATE UNIQUE INDEX jobs_permanent_type_dedupe_key_idx ON jobs (type, dedupe_key)
    WHERE dedupe_policy = 'permanent';
-- The administration summary counts recent failures without scanning history.
CREATE INDEX jobs_failed_updated_at_idx ON jobs (updated_at DESC) WHERE status = 'failed';
CREATE INDEX jobs_created_at_id_idx ON jobs (created_at DESC, id DESC);

-- A Job that becomes claimable tells every node's dispatcher, by type, once
-- its transaction commits: an enqueue, a retry and a recovered attempt alike.
-- PostgreSQL delivers a transaction's identical notifications once, so a
-- batch of one type wakes each listener once.
CREATE FUNCTION notify_job_queued() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('proctor_jobs', NEW.type);
    RETURN NULL;
END;
$$;

CREATE TRIGGER jobs_notify_queued
    AFTER INSERT OR UPDATE OF status, available_at ON jobs
    FOR EACH ROW
    WHEN (NEW.status = 'queued')
    EXECUTE FUNCTION notify_job_queued();

-- Permanent occurrence keys deliberately outlive retained Job history. The
-- referenced Job ID is informational rather than a foreign key so cleanup can
-- delete terminal execution detail without making an old date runnable again.
CREATE TABLE job_permanent_occurrences (
    type varchar(128) NOT NULL,
    dedupe_key varchar(255) NOT NULL,
    job_id varchar(26) NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (type, dedupe_key)
);

CREATE TABLE job_attempts (
    id varchar(26) PRIMARY KEY,
    job_id varchar(26) NOT NULL REFERENCES jobs(id),
    number integer NOT NULL CHECK (number > 0),
    status varchar(24) NOT NULL CHECK (status IN ('running', 'succeeded', 'failed', 'canceled', 'lease_expired', 'incompatible')),
    node_id varchar(255) NOT NULL,
    claim_token char(64) NOT NULL UNIQUE,
    started_at timestamptz NOT NULL,
    heartbeat_at timestamptz NOT NULL,
    lease_expires_at timestamptz NOT NULL,
    completed_at timestamptz,
    public_error_code varchar(128) NOT NULL DEFAULT '',
    UNIQUE (job_id, number),
    CONSTRAINT job_attempts_lifecycle_check CHECK (
        heartbeat_at >= started_at AND lease_expires_at > heartbeat_at AND
        ((status = 'running') <> (completed_at IS NOT NULL))
    )
);

CREATE INDEX job_attempts_expired_idx ON job_attempts (lease_expires_at, id) WHERE status = 'running';
CREATE INDEX job_attempts_incompatible_node_idx ON job_attempts (job_id, node_id) WHERE status = 'incompatible';

-- The domain-event outbox. A row is written in the transaction that commits
-- the fact it describes, together with its dispatch Job, and is deleted once
-- that Job has delivered it. Data holds identifiers only.
CREATE TABLE domain_events (
    id varchar(26) PRIMARY KEY,
    topic varchar(64) NOT NULL,
    data jsonb NOT NULL,
    occurred_at timestamptz NOT NULL,
    CONSTRAINT domain_events_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT domain_events_topic_check CHECK (topic IN (
        'exam.attempt.submitted', 'exam.attempt.participation.started', 'exam.attempt.participation.ended',
        'exam.sitting.paused', 'exam.sitting.resumed', 'exam.sitting.closing', 'exam.sitting.content_corrected',
        'class.membership.changed'
    )),
    CONSTRAINT domain_events_data_check CHECK (jsonb_typeof(data) = 'object' AND octet_length(data::text) <= 4096)
);

-- new_opaque_id mints an identifier in the form model.NewID does: a random
-- version 4 UUID in unpadded z-base-32, 26 characters.
CREATE FUNCTION new_opaque_id() RETURNS varchar
LANGUAGE plpgsql VOLATILE AS $$
DECLARE
    raw bytea := uuid_send(gen_random_uuid());
    alphabet constant text := 'ybndrfg8ejkmcpqxot1uwisza345h769';
    encoded text := '';
    buffer integer := 0;
    bits integer := 0;
BEGIN
    FOR i IN 0..15 LOOP
        buffer := (buffer << 8) | get_byte(raw, i);
        bits := bits + 8;
        WHILE bits >= 5 LOOP
            encoded := encoded || substr(alphabet, ((buffer >> (bits - 5)) & 31) + 1, 1);
            bits := bits - 5;
        END LOOP;
        buffer := buffer & ((1 << bits) - 1);
    END LOOP;
    RETURN encoded || substr(alphabet, ((buffer << (5 - bits)) & 31) + 1, 1);
END;
$$;

-- enqueue_domain_event writes one outbox row and its queued dispatch Job,
-- deduplicated by the event ID, in the calling transaction. The schema
-- triggers that describe lifecycle changes call it; the Submission seals
-- write their row and Job from the application instead. The Job's type,
-- attempt budget and command document are model.NewDomainEventDispatchJob's.
CREATE FUNCTION enqueue_domain_event(event_topic varchar, event_data jsonb, event_at timestamptz) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    event_id varchar(26) := new_opaque_id();
BEGIN
    INSERT INTO domain_events (id, topic, data, occurred_at) VALUES (event_id, event_topic, event_data, event_at);
    INSERT INTO jobs (id, type, status, created_at, updated_at, available_at, command, dedupe_key, dedupe_policy,
        maximum_attempts, revision)
    VALUES (new_opaque_id(), 'domain_event.dispatch', 'queued', event_at, event_at, event_at,
        jsonb_build_object('event_id', event_id), event_id, 'active', 8, 1);
END;
$$;

-- ---------------------------------------------------------------------------
-- Identity domain
-- ---------------------------------------------------------------------------

CREATE TABLE file_entries (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    current_revision_id varchar(26),
    indexing_policy varchar(16) NOT NULL CHECK (indexing_policy IN ('none', 'metadata', 'content')),
    purpose varchar(32) NOT NULL CHECK (purpose IN ('profile_picture_custom', 'profile_picture_default', 'submission', 'exam_resource')),
    purge_claimed boolean NOT NULL DEFAULT false,
    UNIQUE (id, purge_claimed),
    CONSTRAINT file_entries_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE TABLE file_revisions (
    id varchar(26) PRIMARY KEY,
    file_entry_id varchar(26) NOT NULL REFERENCES file_entries(id),
    created_at timestamptz NOT NULL,
    availability varchar(16) NOT NULL CHECK (availability IN ('pending', 'available', 'quarantined', 'rejected')),
    indexing_state varchar(16) NOT NULL CHECK (indexing_state IN ('not_required', 'pending', 'ready', 'failed')),
    purge_claim_id varchar(26),
    purge_claimed_at timestamptz,
    CONSTRAINT file_revisions_purge_claim_check CHECK ((purge_claim_id IS NULL) = (purge_claimed_at IS NULL)),
    UNIQUE (id, file_entry_id)
);

CREATE UNIQUE INDEX file_revisions_purge_claim_id_key
    ON file_revisions (purge_claim_id) WHERE purge_claim_id IS NOT NULL;

ALTER TABLE file_entries ADD CONSTRAINT file_entries_current_revision_fkey
    FOREIGN KEY (current_revision_id, id) REFERENCES file_revisions(id, file_entry_id);

CREATE TABLE file_renditions (
    id varchar(26) PRIMARY KEY,
    file_revision_id varchar(26) NOT NULL REFERENCES file_revisions(id),
    created_at timestamptz NOT NULL,
    name varchar(64) NOT NULL,
    media_type varchar(255) NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
    width integer NOT NULL,
    height integer NOT NULL,
    sha256 char(64) NOT NULL,
    UNIQUE (file_revision_id, name),
    CONSTRAINT file_renditions_dimensions_check CHECK (
        (width = 0 AND height = 0) OR (width > 0 AND height > 0)
    )
);

-- User mail eligibility changes and disabled Sitting fan-outs share this one
-- transactional chronology. The singleton row makes commit ordering exact:
-- a disabled watermark and a concurrent eligibility mutation cannot pass one
-- another without observing the same row lock.
CREATE TABLE mail_audience_states (
    singleton smallint PRIMARY KEY CHECK (singleton = 1),
    user_eligibility_revision bigint NOT NULL DEFAULT 0 CHECK (user_eligibility_revision >= 0)
);

INSERT INTO mail_audience_states (singleton) VALUES (1);

CREATE TABLE users (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    username varchar(64) NOT NULL,
    email varchar(254) NOT NULL,
    email_verified boolean NOT NULL DEFAULT false,
    mail_eligibility_revision bigint NOT NULL DEFAULT 0 CHECK (mail_eligibility_revision >= 0),
    display_name varchar(512) NOT NULL DEFAULT '',
    first_name varchar(256) NOT NULL DEFAULT '',
    last_name varchar(256) NOT NULL DEFAULT '',
    locale varchar(35) NOT NULL,
    timezone varchar(64) NOT NULL,
    last_login_at timestamptz,
    last_activity_at timestamptz,
    disabled_at timestamptz,
    -- Who disabled the account and why, for the disable in force. Both clear
    -- when the account is enabled again; the audit keeps the history.
    disabled_by_user_id varchar(26) REFERENCES users(id),
    disabled_reason varchar(500),
    default_profile_picture_seed char(64) NOT NULL,
    default_profile_picture_file_id varchar(26) REFERENCES file_entries(id),
    custom_profile_picture_file_id varchar(26) REFERENCES file_entries(id),
    profile_picture_changed_at timestamptz,
    -- The directory and membership name order: the presented name (display
    -- name, else username), folded to lower case and cut to 64 characters so
    -- a continuation cursor stays bounded. (sort_name, id) is still a total
    -- order.
    sort_name text GENERATED ALWAYS AS (
        lower(left(CASE WHEN display_name <> '' THEN display_name ELSE username END, 64))
    ) STORED,
    CONSTRAINT users_lifecycle_check CHECK (updated_at >= created_at),
    CONSTRAINT users_disabled_record_check CHECK (
        disabled_at IS NOT NULL OR (disabled_by_user_id IS NULL AND disabled_reason IS NULL)
    ),
    CONSTRAINT users_disabled_reason_check CHECK (
        disabled_reason IS NULL OR (
            disabled_reason <> ''
            AND disabled_reason = btrim(disabled_reason)
            AND disabled_reason !~ '[\x01-\x1f\x7f-\x9f]'
        )
    ),
    -- Profile names are single-line text that mail embeds; Unicode Cc is
    -- rejected (model.ContainsControlCharacter).
    CONSTRAINT users_profile_names_check CHECK (
        display_name !~ '[\x01-\x1f\x7f-\x9f]'
        AND first_name !~ '[\x01-\x1f\x7f-\x9f]'
        AND last_name !~ '[\x01-\x1f\x7f-\x9f]'
    )
);

CREATE UNIQUE INDEX users_username_key ON users (username) WHERE archived_at IS NULL;
-- Managed-file purge proves a profile picture is unreferenced before removal.
CREATE INDEX users_default_profile_picture_file_id_idx
    ON users (default_profile_picture_file_id) WHERE default_profile_picture_file_id IS NOT NULL;
CREATE INDEX users_custom_profile_picture_file_id_idx
    ON users (custom_profile_picture_file_id) WHERE custom_profile_picture_file_id IS NOT NULL;
CREATE INDEX users_disabled_by_user_id_idx
    ON users (disabled_by_user_id) WHERE disabled_by_user_id IS NOT NULL;
CREATE UNIQUE INDEX users_email_key ON users (email) WHERE archived_at IS NULL;
-- User directory orders; each serves both directions. A User who was never
-- active sorts as the least recent.
CREATE INDEX users_sort_name_idx ON users (sort_name, id) WHERE archived_at IS NULL;
CREATE INDEX users_created_at_id_idx ON users (created_at, id) WHERE archived_at IS NULL;
CREATE INDEX users_last_activity_at_idx
    ON users ((COALESCE(last_activity_at, '-infinity'::timestamptz)), id) WHERE archived_at IS NULL;
-- A Job keeps its history when the User who started it is deleted.
ALTER TABLE jobs ADD CONSTRAINT jobs_created_by_user_id_fkey
    FOREIGN KEY (created_by_user_id) REFERENCES users(id) ON DELETE SET NULL;
CREATE INDEX jobs_created_by_user_id_idx
    ON jobs (created_by_user_id) WHERE created_by_user_id IS NOT NULL;
CREATE INDEX users_directory_search_idx
    ON users USING gin (
        username gin_trgm_ops,
        email gin_trgm_ops,
        display_name gin_trgm_ops,
        first_name gin_trgm_ops,
        last_name gin_trgm_ops
    ) WHERE archived_at IS NULL;

CREATE TABLE user_settings_documents (
    user_id varchar(26) PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    source text NOT NULL,
    format_version integer NOT NULL CHECK (format_version > 0),
    revision varchar(26) NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CONSTRAINT user_settings_documents_source_size_check CHECK (octet_length(source) <= 262144),
    CONSTRAINT user_settings_documents_lifecycle_check CHECK (updated_at >= created_at)
);

-- An Invitation exists before its recipient has a User row. It freezes one
-- exact relationship package and stores only a domain-separated
-- digest of the 256-bit claim delivered by mail. Its inviter chooses a
-- lifetime of one to thirty days, written in hours like every fixed lifetime.
CREATE TABLE invitations (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    purpose varchar(32) NOT NULL CHECK (purpose IN ('student_class', 'teacher_academic_unit', 'academic_unit_role', 'institution_role')),
    state varchar(24) NOT NULL CHECK (state IN ('pending', 'accepted', 'revoked', 'expired', 'superseded')),
    target_email varchar(254) NOT NULL CHECK (target_email = lower(btrim(target_email))),
    class_id varchar(26) REFERENCES classes(id),
    academic_period_id varchar(26) REFERENCES academic_periods(id),
    academic_unit_id varchar(26) REFERENCES academic_units(id),
    role_id varchar(26),
    role_actions text[] NOT NULL DEFAULT '{}',
    intended_start_at timestamptz NOT NULL,
    intended_end_at timestamptz,
    suggested_username varchar(64) NOT NULL DEFAULT '',
    suggested_display_name varchar(512) NOT NULL DEFAULT '',
    suggested_first_name varchar(256) NOT NULL DEFAULT '',
    suggested_last_name varchar(256) NOT NULL DEFAULT '',
    suggested_locale varchar(35) NOT NULL DEFAULT '',
    suggested_timezone varchar(64) NOT NULL DEFAULT '',
    inviter_user_id varchar(26) NOT NULL REFERENCES users(id),
    scope_type varchar(32) NOT NULL CHECK (scope_type IN ('class', 'academic_unit', 'institution')),
    scope_id varchar(26) NOT NULL,
    claim_hash char(64) NOT NULL UNIQUE CHECK (claim_hash ~ '^[0-9a-f]{64}$'),
    expires_at timestamptz NOT NULL,
    accepted_at timestamptz,
    accepted_user_id varchar(26) REFERENCES users(id),
    accepted_affiliation_id varchar(26),
    accepted_class_member_id varchar(26),
    accepted_academic_unit_member_id varchar(26),
    accepted_role_binding_id varchar(26),
    CONSTRAINT invitations_package_check CHECK (
        (purpose = 'student_class' AND class_id IS NOT NULL AND academic_period_id IS NOT NULL
            AND academic_unit_id IS NULL AND role_id IS NULL AND role_actions = '{}' AND scope_type = 'class' AND scope_id = class_id) OR
        (purpose = 'teacher_academic_unit' AND class_id IS NULL AND academic_period_id IS NULL
            AND academic_unit_id IS NOT NULL AND role_id IS NOT NULL AND cardinality(role_actions) > 0
            AND scope_type = 'academic_unit' AND scope_id = academic_unit_id) OR
        (purpose = 'academic_unit_role' AND class_id IS NULL AND academic_period_id IS NULL
            AND academic_unit_id IS NOT NULL AND role_id IS NOT NULL AND cardinality(role_actions) > 0
            AND scope_type = 'academic_unit' AND scope_id = academic_unit_id) OR
        (purpose = 'institution_role' AND class_id IS NULL AND academic_period_id IS NULL
            AND academic_unit_id IS NULL AND role_id IS NOT NULL AND cardinality(role_actions) > 0
            AND scope_type = 'institution')
    ),
    CONSTRAINT invitations_effective_bounds_check CHECK (intended_end_at IS NULL OR intended_end_at > intended_start_at),
    CONSTRAINT invitations_suggested_names_check CHECK (
        suggested_display_name !~ '[\x01-\x1f\x7f-\x9f]'
        AND suggested_first_name !~ '[\x01-\x1f\x7f-\x9f]'
        AND suggested_last_name !~ '[\x01-\x1f\x7f-\x9f]'
    ),
    CONSTRAINT invitations_lifetime_check CHECK (expires_at BETWEEN created_at + interval '24 hours' AND created_at + interval '720 hours'),
    CONSTRAINT invitations_lifecycle_check CHECK (
        updated_at >= created_at AND
        ((state = 'accepted') = (accepted_at IS NOT NULL AND accepted_user_id IS NOT NULL AND
            ((purpose = 'student_class' AND accepted_affiliation_id IS NOT NULL AND accepted_class_member_id IS NOT NULL
                AND accepted_academic_unit_member_id IS NULL AND accepted_role_binding_id IS NULL) OR
             (purpose = 'teacher_academic_unit' AND accepted_affiliation_id IS NOT NULL AND accepted_class_member_id IS NULL
                AND accepted_academic_unit_member_id IS NOT NULL AND accepted_role_binding_id IS NOT NULL) OR
             (purpose IN ('academic_unit_role', 'institution_role') AND accepted_affiliation_id IS NULL
                AND accepted_class_member_id IS NULL AND accepted_academic_unit_member_id IS NULL AND accepted_role_binding_id IS NOT NULL)))) AND
        (accepted_at IS NULL OR (accepted_at >= created_at AND accepted_at < expires_at))
    )
);

CREATE UNIQUE INDEX invitations_pending_student_period_key
    ON invitations (target_email, academic_period_id)
    WHERE state = 'pending' AND purpose = 'student_class';

CREATE UNIQUE INDEX invitations_pending_teacher_package_key
    ON invitations (target_email, academic_unit_id, role_id)
    WHERE state = 'pending' AND purpose = 'teacher_academic_unit';

CREATE UNIQUE INDEX invitations_pending_academic_unit_role_package_key
    ON invitations (target_email, academic_unit_id, role_id)
    WHERE state = 'pending' AND purpose = 'academic_unit_role';

CREATE UNIQUE INDEX invitations_pending_institution_role_package_key
    ON invitations (target_email, scope_id, role_id)
    WHERE state = 'pending' AND purpose = 'institution_role';

-- The administration list filters by state newest first, and the summary
-- counts pending Invitations; both read this instead of the whole table.
CREATE INDEX invitations_state_created_at_idx ON invitations (state, created_at DESC, id DESC);

-- The administration list sorts by expiry and searches by a prefix of the
-- invited address or the suggested name.
CREATE INDEX invitations_expires_at_idx ON invitations (expires_at, id);
CREATE INDEX invitations_target_email_prefix_idx ON invitations (lower(target_email) text_pattern_ops);
CREATE INDEX invitations_suggested_display_name_prefix_idx
    ON invitations (lower(suggested_display_name) text_pattern_ops);

-- Administrative imports and student progression retain only a seven-day
-- private preview/report. Job commands contain the opaque aggregate ID;
-- recipient data remains in these domain-owned tables and is removed with it.
CREATE TABLE onboarding_imports (
    id varchar(26) PRIMARY KEY,
    mode varchar(32) NOT NULL CHECK (mode IN ('student_class', 'teacher_academic_unit', 'institution', 'academic_administration', 'student_progression', 'academic_administration_filter')),
    state varchar(32) NOT NULL CHECK (state IN ('uploading', 'parsing', 'preview_ready', 'executing', 'completed', 'completed_with_errors', 'canceled', 'failed')),
    scope_type varchar(32) NOT NULL CHECK (scope_type IN ('class', 'academic_unit', 'institution')),
    scope_id varchar(26) NOT NULL,
    role_id varchar(26),
    source_period_id varchar(26) REFERENCES academic_periods(id),
    source_class_id varchar(26) REFERENCES classes(id),
    destination_period_id varchar(26) REFERENCES academic_periods(id),
    destination_class_id varchar(26) REFERENCES classes(id),
    source_period_revision bigint NOT NULL DEFAULT 0 CHECK (source_period_revision >= 0),
    source_class_revision bigint NOT NULL DEFAULT 0 CHECK (source_class_revision >= 0),
    destination_period_revision bigint NOT NULL DEFAULT 0 CHECK (destination_period_revision >= 0),
    destination_class_revision bigint NOT NULL DEFAULT 0 CHECK (destination_class_revision >= 0),
    effective_at timestamptz,
    actor_user_id varchar(26) NOT NULL REFERENCES users(id),
    principal jsonb NOT NULL,
    preview_digest char(64) NOT NULL DEFAULT '' CHECK (preview_digest = '' OR preview_digest ~ '^[0-9a-f]{64}$'),
    ignored_headers text[] NOT NULL DEFAULT '{}',
    total_rows integer NOT NULL DEFAULT 0 CHECK (total_rows BETWEEN 0 AND 50000),
    valid_rows integer NOT NULL DEFAULT 0 CHECK (valid_rows >= 0),
    invalid_rows integer NOT NULL DEFAULT 0 CHECK (invalid_rows >= 0),
    succeeded_rows integer NOT NULL DEFAULT 0 CHECK (succeeded_rows >= 0),
    no_op_rows integer NOT NULL DEFAULT 0 CHECK (no_op_rows >= 0),
    failed_rows integer NOT NULL DEFAULT 0 CHECK (failed_rows >= 0),
    skipped_rows integer NOT NULL DEFAULT 0 CHECK (skipped_rows >= 0),
    commit_policy varchar(32) CHECK (commit_policy IN ('require_all_valid', 'valid_rows_only')),
    commit_expected_revision bigint CHECK (commit_expected_revision > 0),
    commit_at timestamptz,
    commit_key_digest bytea,
    parse_job_id varchar(26) NOT NULL UNIQUE REFERENCES jobs(id),
    execution_job_id varchar(26) UNIQUE REFERENCES jobs(id),
    failure_code varchar(128) NOT NULL DEFAULT '',
    -- The uploaded file's base name as the uploader gave it; never set for a
    -- student progression, which has no file.
    file_name varchar(255) CHECK (file_name IS NULL OR (char_length(file_name) BETWEEN 1 AND 255 AND mode NOT IN ('student_progression', 'academic_administration_filter'))),
    -- An academic administration filter preview keeps the operation and the
    -- User directory filter it was asked for, and PostgreSQL decides when
    -- its frozen preview stops admitting a commit: 15 minutes after it
    -- became ready. Neither is ever set for another mode.
    filter jsonb CHECK (filter IS NULL OR (jsonb_typeof(filter) = 'object' AND octet_length(filter::text) <= 8192)),
    preview_expires_at timestamptz,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    CONSTRAINT onboarding_imports_scope_check CHECK (
        (mode = 'student_class' AND scope_type = 'class' AND role_id IS NULL) OR
        (mode = 'teacher_academic_unit' AND scope_type = 'academic_unit' AND role_id IS NOT NULL) OR
        (mode = 'institution' AND scope_type = 'institution' AND role_id IS NULL) OR
        (mode = 'academic_administration' AND scope_type IN ('institution', 'academic_unit', 'class') AND role_id IS NULL) OR
        (mode = 'academic_administration_filter' AND scope_type IN ('institution', 'academic_unit', 'class') AND role_id IS NULL) OR
        (mode = 'student_progression' AND scope_type = 'class' AND role_id IS NULL AND
         source_period_id IS NOT NULL AND source_class_id IS NOT NULL AND destination_period_id IS NOT NULL AND
         destination_class_id = scope_id AND effective_at IS NOT NULL AND source_period_revision > 0 AND
         source_class_revision > 0 AND destination_period_revision > 0 AND destination_class_revision > 0)
    ),
    CONSTRAINT onboarding_imports_progression_package_check CHECK (
        (mode = 'student_progression' AND source_class_id <> destination_class_id) OR
        (mode <> 'student_progression' AND source_period_id IS NULL AND source_class_id IS NULL AND
         destination_period_id IS NULL AND destination_class_id IS NULL AND effective_at IS NULL AND
         source_period_revision = 0 AND source_class_revision = 0 AND destination_period_revision = 0 AND destination_class_revision = 0)
    ),
    CONSTRAINT onboarding_imports_filter_package_check CHECK (
        (mode = 'academic_administration_filter') = (filter IS NOT NULL) AND
        (mode = 'academic_administration_filter' OR preview_expires_at IS NULL) AND
        (mode <> 'academic_administration_filter' OR total_rows <= 10000) AND
        (mode <> 'academic_administration_filter' OR
         state NOT IN ('preview_ready', 'executing', 'completed', 'completed_with_errors') OR
         preview_expires_at IS NOT NULL)
    ),
    CONSTRAINT onboarding_imports_counts_check CHECK (
        valid_rows + invalid_rows = total_rows AND
        succeeded_rows + no_op_rows + failed_rows + skipped_rows <= total_rows
    ),
    CONSTRAINT onboarding_imports_lifecycle_check CHECK (
        updated_at >= created_at AND expires_at = created_at + interval '168 hours' AND
        (state NOT IN ('uploading', 'parsing') OR preview_digest = '') AND
        (state NOT IN ('preview_ready', 'executing', 'completed', 'completed_with_errors') OR preview_digest <> '') AND
        ((state IN ('executing', 'completed', 'completed_with_errors') AND execution_job_id IS NOT NULL) OR
         state NOT IN ('executing', 'completed', 'completed_with_errors'))
    )
);

CREATE UNIQUE INDEX onboarding_imports_active_scope_idx
    ON onboarding_imports (mode, scope_type, scope_id)
    WHERE state = 'executing';
CREATE UNIQUE INDEX onboarding_imports_active_progression_source_idx
    ON onboarding_imports (source_class_id)
    WHERE mode = 'student_progression' AND state = 'executing';
CREATE INDEX onboarding_imports_expiry_idx ON onboarding_imports (expires_at, id);
CREATE INDEX onboarding_imports_created_at_id_idx ON onboarding_imports (created_at DESC, id DESC);
-- The student progression list filters by either Class newest first.
CREATE INDEX onboarding_imports_progression_destination_idx
    ON onboarding_imports (destination_class_id, created_at DESC, id DESC)
    WHERE mode = 'student_progression';
CREATE INDEX onboarding_imports_progression_source_idx
    ON onboarding_imports (source_class_id, created_at DESC, id DESC)
    WHERE mode = 'student_progression';

CREATE TABLE onboarding_import_rows (
    import_id varchar(26) NOT NULL REFERENCES onboarding_imports(id) ON DELETE CASCADE,
    row_number integer NOT NULL CHECK (row_number BETWEEN 1 AND 50000),
    reference varchar(128) NOT NULL,
    operation varchar(64) NOT NULL,
    scope_type varchar(32) NOT NULL CHECK (scope_type IN ('class', 'academic_unit', 'institution')),
    scope_id varchar(26) NOT NULL,
    target_revision bigint NOT NULL CHECK (target_revision >= 0),
    role_id varchar(26),
    role_revision bigint NOT NULL DEFAULT 0 CHECK (role_revision >= 0),
    target_email varchar(254) NOT NULL CHECK (target_email = lower(btrim(target_email))),
    user_id varchar(26) REFERENCES users(id),
    relationship_ref varchar(26),
    relationship_revision bigint NOT NULL DEFAULT 0 CHECK (relationship_revision >= 0),
    destination_relationship_ref varchar(26),
    destination_relationship_revision bigint NOT NULL DEFAULT 0 CHECK (destination_relationship_revision >= 0),
    affiliation_kind varchar(32) NOT NULL DEFAULT '',
    suggested_username varchar(64) NOT NULL DEFAULT '',
    suggested_display_name varchar(512) NOT NULL DEFAULT '',
    suggested_first_name varchar(256) NOT NULL DEFAULT '',
    suggested_last_name varchar(256) NOT NULL DEFAULT '',
    suggested_locale varchar(35) NOT NULL DEFAULT '',
    suggested_timezone varchar(64) NOT NULL DEFAULT '',
    intended_start_at timestamptz,
    intended_end_at timestamptz,
    preview_status varchar(16) NOT NULL CHECK (preview_status IN ('valid', 'invalid', 'duplicate')),
    preview_code varchar(128) NOT NULL DEFAULT '',
    status varchar(16) NOT NULL CHECK (status IN ('valid', 'invalid', 'duplicate', 'pending', 'succeeded', 'no_op', 'failed', 'skipped', 'canceled')),
    public_code varchar(128) NOT NULL DEFAULT '',
    invitation_id varchar(26) REFERENCES invitations(id),
    result_ref varchar(26),
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (import_id, row_number),
    CONSTRAINT onboarding_import_rows_result_check CHECK (
        (status <> 'succeeded' OR invitation_id IS NOT NULL OR result_ref IS NOT NULL) AND
        NOT (invitation_id IS NOT NULL AND result_ref IS NOT NULL) AND
        (invitation_id IS NULL OR status IN ('succeeded', 'no_op')) AND
        (result_ref IS NULL OR status IN ('succeeded', 'no_op')) AND
        (status = 'failed') = (public_code <> '')
    )
);

CREATE INDEX onboarding_import_rows_execution_idx
    ON onboarding_import_rows (import_id, row_number) WHERE status = 'pending';

-- One immutable logical occurrence owns one or more frozen recipient
-- deliveries. Occurrence actors and recipient targets are deliberately
-- independent because an administrator may notify a pre-User Invitation.
CREATE TABLE mail_occurrences (
    id varchar(26) PRIMARY KEY,
    kind varchar(32) NOT NULL CHECK (kind IN ('operator_test', 'account_token', 'security_notice', 'invitation', 'academic_administration', 'sitting_schedule', 'exam_management', 'submission_receipt', 'result_release')),
    template_key varchar(128) NOT NULL CHECK (template_key IN (
        'system.mail_test', 'identity.verify_email', 'identity.password_reset',
        'identity.password_changed', 'identity.email_change_warning_old',
        'identity.email_change_verify_new', 'identity.email_verified_by_admin',
		'identity.account_disabled', 'identity.account_enabled',
		'identity.sessions_revoked_by_admin',
		'identity.mfa_enabled', 'identity.mfa_disabled', 'identity.mfa_reset',
		'identity.mfa_recovery_codes_regenerated',
		'identity.personal_access_token_created', 'identity.personal_access_token_enabled',
		'identity.personal_access_token_disabled', 'identity.personal_access_token_revoked',
        'access.student_class_invitation', 'access.teacher_academic_unit_invitation',
        'access.academic_unit_role_invitation', 'access.institution_role_invitation',
        'access.invitation_accepted', 'access.invitation_revoked',
        'academic.class_enrolled', 'academic.class_enrollment_ended', 'academic.class_transferred',
        'academic.academic_unit_assigned', 'academic.academic_unit_assignment_ended',
        'authorization.scoped_role_assigned', 'authorization.scoped_role_ended',
        'authorization.institution_role_assigned', 'authorization.institution_role_ended',
        'exam.sitting_scheduled', 'exam.sitting_rescheduled',
        'exam.sitting_canceled', 'exam.sitting_assignment_removed',
        'exam.manager_added', 'exam.manager_removed',
        'exam.ownership_transferred_to_you', 'exam.ownership_transferred_from_you',
        'exam.submission_received', 'exam.submission_manager_ended', 'exam.submission_automatically_sealed',
        'exam.result_released', 'exam.retention_scheduled'
    )),
    actor_user_id varchar(26) NOT NULL REFERENCES users(id),
    created_at timestamptz NOT NULL,
    CONSTRAINT mail_occurrences_identity_key UNIQUE (id, template_key)
);

CREATE FUNCTION reject_mail_occurrence_update() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'mail occurrences are immutable' USING ERRCODE = '23514';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER mail_occurrences_reject_update
    BEFORE UPDATE ON mail_occurrences
    FOR EACH ROW EXECUTE FUNCTION reject_mail_occurrence_update();

CREATE TABLE mail_deliveries (
    id varchar(26) PRIMARY KEY,
    occurrence_id varchar(26) NOT NULL,
    job_id varchar(26) NOT NULL UNIQUE REFERENCES jobs(id),
    target_user_id varchar(26) REFERENCES users(id),
    -- Invitation rows are retention-bounded; the opaque ID remains in mail history after purge.
    target_invitation_id varchar(26),
    template_key varchar(128) NOT NULL CHECK (template_key IN (
        'system.mail_test', 'identity.verify_email', 'identity.password_reset',
        'identity.password_changed', 'identity.email_change_warning_old',
        'identity.email_change_verify_new', 'identity.email_verified_by_admin',
		'identity.account_disabled', 'identity.account_enabled',
		'identity.sessions_revoked_by_admin',
		'identity.mfa_enabled', 'identity.mfa_disabled', 'identity.mfa_reset',
		'identity.mfa_recovery_codes_regenerated',
		'identity.personal_access_token_created', 'identity.personal_access_token_enabled',
		'identity.personal_access_token_disabled', 'identity.personal_access_token_revoked',
        'access.student_class_invitation', 'access.teacher_academic_unit_invitation',
        'access.academic_unit_role_invitation', 'access.institution_role_invitation',
        'access.invitation_accepted', 'access.invitation_revoked',
        'academic.class_enrolled', 'academic.class_enrollment_ended', 'academic.class_transferred',
        'academic.academic_unit_assigned', 'academic.academic_unit_assignment_ended',
        'authorization.scoped_role_assigned', 'authorization.scoped_role_ended',
        'authorization.institution_role_assigned', 'authorization.institution_role_ended',
        'exam.sitting_scheduled', 'exam.sitting_rescheduled',
        'exam.sitting_canceled', 'exam.sitting_assignment_removed',
        'exam.manager_added', 'exam.manager_removed',
        'exam.ownership_transferred_to_you', 'exam.ownership_transferred_from_you',
        'exam.submission_received', 'exam.submission_manager_ended', 'exam.submission_automatically_sealed',
        'exam.result_released', 'exam.retention_scheduled'
    )),
    template_digest char(64) NOT NULL CHECK (template_digest ~ '^[0-9a-f]{64}$'),
    masked_recipient varchar(254) NOT NULL
        CHECK (masked_recipient ~ '^(\*{3}|[^*@[:space:]]\*{1,3})@[^*@[:space:]]+$'),
    state varchar(24) NOT NULL CHECK (state IN ('queued', 'sending', 'accepted', 'failed', 'suppressed', 'canceled')),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    message_date timestamptz NOT NULL,
    deadline timestamptz NOT NULL,
    message_id varchar(900) NOT NULL UNIQUE,
    attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count BETWEEN 0 AND 8),
    accepted_at timestamptz,
    failed_at timestamptz,
    public_failure_code varchar(128) NOT NULL DEFAULT ''
        CHECK (public_failure_code = '' OR public_failure_code ~ '^[a-z][a-z0-9_.-]{0,127}$'),
    payload_key_id char(32)
        CHECK (payload_key_id ~ '^[0-9a-f]{32}$'),
    encrypted_payload jsonb,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    CONSTRAINT mail_deliveries_occurrence_identity_fkey
        FOREIGN KEY (occurrence_id) REFERENCES mail_occurrences(id),
    CONSTRAINT mail_deliveries_exact_target_check CHECK (
        (target_user_id IS NULL) <> (target_invitation_id IS NULL)
    ),
    CONSTRAINT mail_deliveries_lifecycle_check CHECK (
        updated_at >= created_at AND message_date = created_at AND deadline > created_at AND
        ((state = 'accepted') = (accepted_at IS NOT NULL)) AND
        ((state = 'failed') = (failed_at IS NOT NULL)) AND
        ((state IN ('accepted', 'suppressed', 'canceled')) = (encrypted_payload IS NULL)) AND
        ((payload_key_id IS NULL) = (encrypted_payload IS NULL)) AND
        (state <> 'queued' OR ((attempt_count = 0) = (public_failure_code = ''))) AND
        (state <> 'sending' OR (attempt_count > 0 AND public_failure_code = '')) AND
        (state <> 'accepted' OR (attempt_count > 0 AND public_failure_code = '' AND accepted_at = updated_at)) AND
        (state <> 'failed' OR (attempt_count > 0 AND public_failure_code <> '' AND failed_at = updated_at)) AND
        (encrypted_payload IS NULL OR octet_length(encrypted_payload::text) <= 2097152)
    )
);

CREATE UNIQUE INDEX mail_deliveries_occurrence_user_recipient_key
    ON mail_deliveries (occurrence_id, target_user_id)
    WHERE target_user_id IS NOT NULL;

CREATE UNIQUE INDEX mail_deliveries_occurrence_invitation_recipient_key
    ON mail_deliveries (occurrence_id, target_invitation_id)
    WHERE target_invitation_id IS NOT NULL;

-- An invitation's newest delivery, which its summary and the delivery_state
-- filter read.
CREATE INDEX mail_deliveries_target_invitation_newest_idx
    ON mail_deliveries (target_invitation_id, created_at DESC, id DESC)
    WHERE target_invitation_id IS NOT NULL;

CREATE INDEX mail_deliveries_state_deadline_idx
    ON mail_deliveries (state, deadline, created_at, id);

CREATE INDEX mail_deliveries_operator_list_idx
    ON mail_deliveries (created_at DESC, id DESC)
    INCLUDE (state, template_key);

CREATE INDEX mail_deliveries_operator_updated_idx
    ON mail_deliveries (updated_at DESC, id DESC);

-- The operator listing filtered by recipient User; one User's deliveries are
-- few, so the update order sorts them rather than needing its own index.
CREATE INDEX mail_deliveries_target_user_id_created_at_id_idx
    ON mail_deliveries (target_user_id, created_at DESC, id DESC)
    WHERE target_user_id IS NOT NULL;

CREATE INDEX mail_deliveries_terminal_retention_idx
    ON mail_deliveries (state, updated_at, id);

-- This bounded aggregate makes startup key-ring validation independent of
-- delivery backlog size. Mail lifecycle transactions increment on enqueue and
-- decrement when ciphertext is destroyed or retained history is deleted.
CREATE TABLE mail_payload_keys (
    key_id char(32) PRIMARY KEY CHECK (key_id ~ '^[0-9a-f]{32}$'),
    active_references bigint NOT NULL CHECK (active_references >= 0),
    -- When the key's current use began: its first reference since it last had
    -- none. A key with no references has no row.
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- Fan-out expansion is delivered in later mail slices, but its frozen bundle
-- is already an active encrypted value and therefore participates in the same
-- bounded rekey/refcount contract from the first rotation implementation.
CREATE TABLE mail_fanout_bundles (
    id varchar(26) PRIMARY KEY,
    payload_key_id char(32) NOT NULL CHECK (payload_key_id ~ '^[0-9a-f]{32}$'),
    encrypted_payload jsonb NOT NULL
        CHECK (octet_length(encrypted_payload::text) <= 4194304),
    created_at timestamptz NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0)
);

-- One durable fence prevents an old-primary node from introducing work after
-- a rotation begins. The active Job identity also rejects stale attempts even
-- when a later operation promotes the same primary again.
CREATE TABLE mail_key_state (
    singleton boolean PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    required_primary_key_id char(32)
        CHECK (required_primary_key_id ~ '^[0-9a-f]{32}$'),
    active_rekey_job_id varchar(26) REFERENCES jobs(id) ON DELETE SET NULL,
    updated_at timestamptz NOT NULL,
    CONSTRAINT mail_key_state_operation_check CHECK (
        active_rekey_job_id IS NULL OR required_primary_key_id IS NOT NULL
    )
);

INSERT INTO mail_key_state(singleton, required_primary_key_id, active_rekey_job_id, updated_at)
VALUES (TRUE, NULL, NULL, clock_timestamp());

-- One PostgreSQL-owned token bucket coordinates outbound sends across every
-- application node in this installation. Ordinary work leaves four burst
-- tokens available for credential delivery.
CREATE TABLE mail_send_rate_limit (
    singleton boolean PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    tokens double precision NOT NULL CHECK (tokens >= 0 AND tokens <= 20),
    updated_at timestamptz NOT NULL
);

CREATE TABLE upload_leases (
    id varchar(26) PRIMARY KEY,
    file_revision_id varchar(26) NOT NULL UNIQUE REFERENCES file_revisions(id),
    created_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
	bytes_received bigint NOT NULL DEFAULT 0 CHECK (bytes_received >= 0),
    CONSTRAINT upload_leases_lifecycle_check CHECK (updated_at >= created_at AND expires_at > created_at)
);

CREATE TABLE file_legal_holds (
    file_entry_id varchar(26) PRIMARY KEY,
    purge_claimed boolean NOT NULL DEFAULT false CHECK (NOT purge_claimed),
    created_at timestamptz NOT NULL,
    reason_code varchar(128) NOT NULL,
    FOREIGN KEY (file_entry_id, purge_claimed) REFERENCES file_entries(id, purge_claimed)
);

CREATE TABLE external_identities (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    provider varchar(64) NOT NULL,
    subject varchar(2048) NOT NULL,
    last_seen_at timestamptz,
    CONSTRAINT external_identities_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX external_identities_provider_subject_key
    ON external_identities (provider, subject) WHERE archived_at IS NULL;

CREATE TABLE password_credentials (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    password_hash varchar(1024) NOT NULL,
    password_changed_at timestamptz NOT NULL,
    CONSTRAINT password_credentials_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX password_credentials_user_id_key
    ON password_credentials (user_id) WHERE archived_at IS NULL;

-- Superseded local password hashes, kept only so a new password can be
-- compared against recent ones. Each credential change prunes a User's rows
-- to Authentication.Password.HistoryCount, and the rows go with the User.
CREATE TABLE password_history_entries (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    user_id varchar(26) NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    password_hash varchar(1024) NOT NULL,
    password_changed_at timestamptz NOT NULL,
    CONSTRAINT password_history_entries_lifecycle_check CHECK (created_at >= password_changed_at)
);

CREATE INDEX password_history_entries_user_id_password_changed_at_idx
    ON password_history_entries (user_id, password_changed_at DESC);

CREATE TABLE affiliations (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    user_id varchar(26) NOT NULL REFERENCES users(id),
    kind varchar(32) NOT NULL CHECK (kind IN ('student', 'teacher', 'staff', 'external')),
    start_at timestamptz NOT NULL,
    end_at timestamptz,
    CONSTRAINT affiliations_start_at_end_at_check CHECK (end_at IS NULL OR end_at > start_at),
    CONSTRAINT affiliations_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX affiliations_user_id_kind_key
    ON affiliations (user_id, kind) WHERE archived_at IS NULL AND end_at IS NULL;
-- The User directory's affiliation filter starts from the kind.
CREATE INDEX affiliations_kind_user_id_idx
    ON affiliations (kind, user_id) WHERE archived_at IS NULL AND end_at IS NULL;

CREATE TABLE academic_unit_members (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    academic_unit_id varchar(26) NOT NULL REFERENCES academic_units(id),
    user_id varchar(26) NOT NULL REFERENCES users(id),
    start_at timestamptz NOT NULL,
    end_at timestamptz,
    CONSTRAINT academic_unit_members_start_at_end_at_check CHECK (end_at IS NULL OR end_at > start_at),
    CONSTRAINT academic_unit_members_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX academic_unit_members_academic_unit_id_user_id_key
    ON academic_unit_members (academic_unit_id, user_id)
    WHERE archived_at IS NULL AND end_at IS NULL;
CREATE INDEX academic_unit_members_current_exam_visibility_idx
    ON academic_unit_members (academic_unit_id, user_id, start_at, end_at)
    WHERE archived_at IS NULL;
-- Per-User membership listing feeds authorization resolution.
CREATE INDEX academic_unit_members_user_id_start_at_idx
    ON academic_unit_members (user_id, start_at DESC, id)
    WHERE archived_at IS NULL;

-- ---------------------------------------------------------------------------
-- Examination authoring
-- ---------------------------------------------------------------------------

CREATE TABLE exams (
    id varchar(26) PRIMARY KEY,
    academic_unit_id varchar(26) NOT NULL REFERENCES academic_units(id),
    creator_user_id varchar(26) NOT NULL REFERENCES users(id),
    owner_user_id varchar(26) NOT NULL REFERENCES users(id),
    default_revision_id varchar(26),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    -- Set while a copy is reserved and its bytes are written; every read
    -- treats such an exam as absent, and the purge job deletes one whose
    -- reservation lapsed.
    copying_until timestamptz,
    CONSTRAINT exams_lifecycle_check CHECK (
        updated_at >= created_at AND
        (archived_at IS NULL OR archived_at >= created_at)
    ),
    CONSTRAINT exams_copying_check CHECK (copying_until IS NULL OR copying_until > created_at)
);

CREATE INDEX exams_copying_until_idx ON exams (copying_until) WHERE copying_until IS NOT NULL;

CREATE INDEX exams_academic_unit_id_updated_at_id_idx
    ON exams (academic_unit_id, updated_at DESC, id DESC);
CREATE INDEX exams_updated_at_id_idx ON exams (updated_at DESC, id DESC);
CREATE INDEX exams_active_academic_unit_updated_at_id_idx
    ON exams (academic_unit_id, updated_at DESC, id DESC) WHERE archived_at IS NULL;
CREATE INDEX exams_archived_academic_unit_updated_at_id_idx
    ON exams (academic_unit_id, updated_at DESC, id DESC) WHERE archived_at IS NOT NULL;
CREATE INDEX exams_active_updated_at_id_idx
    ON exams (updated_at DESC, id DESC) WHERE archived_at IS NULL;
CREATE INDEX exams_archived_updated_at_id_idx
    ON exams (updated_at DESC, id DESC) WHERE archived_at IS NOT NULL;

CREATE TABLE exam_drafts (
    exam_id varchar(26) PRIMARY KEY REFERENCES exams(id) ON DELETE CASCADE,
    title text NOT NULL,
    instructions_markdown text NOT NULL DEFAULT '',
    policy jsonb NOT NULL,
    browser_policy jsonb NOT NULL DEFAULT '{"enabled":false}'::jsonb,
    base_revision_id varchar(26),
    updated_at timestamptz NOT NULL,
    updated_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    CONSTRAINT exam_drafts_title_check CHECK (char_length(title) BETWEEN 1 AND 200),
    CONSTRAINT exam_drafts_instructions_markdown_check
        CHECK (octet_length(instructions_markdown) <= 65536),
    CONSTRAINT exam_drafts_policy_size_check CHECK (octet_length(policy::text) <= 65536),
    CONSTRAINT exam_drafts_browser_policy_size_check CHECK (octet_length(browser_policy::text) <= 65536)
);

CREATE INDEX exam_drafts_title_search_idx
    ON exam_drafts USING gin (title gin_trgm_ops);

CREATE INDEX exam_drafts_updated_by_user_id_idx ON exam_drafts (updated_by_user_id);

CREATE TABLE exam_managers (
    exam_id varchar(26) NOT NULL REFERENCES exams(id) ON DELETE CASCADE,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    granted_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    granted_at timestamptz NOT NULL,
    PRIMARY KEY (exam_id, user_id)
);

CREATE INDEX exam_managers_user_id_exam_id_idx ON exam_managers (user_id, exam_id);
CREATE INDEX exam_managers_exam_id_granted_at_user_id_idx
    ON exam_managers (exam_id, granted_at DESC, user_id DESC);

ALTER TABLE exams
    ADD CONSTRAINT exams_owner_manager_fkey
    FOREIGN KEY (id, owner_user_id)
    REFERENCES exam_managers (exam_id, user_id)
    DEFERRABLE INITIALLY DEFERRED;

-- Stable Exam Resource identity is independent of mutable Draft attachment.
-- Published Revisions and purpose-bound live-correction stages pin this
-- catalog so old immutable bytes remain reachable after Draft replacement or
-- removal.
CREATE TABLE exam_resource_identities (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL REFERENCES exams(id) ON DELETE CASCADE,
    file_entry_id varchar(26) NOT NULL UNIQUE REFERENCES file_entries(id),
    UNIQUE (exam_id, id, file_entry_id)
);

CREATE TABLE exam_resources (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL REFERENCES exams(id) ON DELETE CASCADE,
    file_entry_id varchar(26) NOT NULL REFERENCES file_entries(id),
    selected_file_revision_id varchar(26) NOT NULL,
    display_name text NOT NULL,
    description_markdown text NOT NULL DEFAULT '',
    position smallint NOT NULL CHECK (position >= 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    UNIQUE (file_entry_id),
    CONSTRAINT exam_resources_selected_revision_fkey
        FOREIGN KEY (selected_file_revision_id, file_entry_id)
        REFERENCES file_revisions(id, file_entry_id),
    CONSTRAINT exam_resources_identity_fkey
        FOREIGN KEY (exam_id, id, file_entry_id)
        REFERENCES exam_resource_identities(exam_id, id, file_entry_id),
    CONSTRAINT exam_resources_display_name_check
        CHECK (char_length(display_name) BETWEEN 1 AND 255),
    CONSTRAINT exam_resources_description_markdown_check
        CHECK (octet_length(description_markdown) <= 16384),
    CONSTRAINT exam_resources_lifecycle_check CHECK (
        updated_at >= created_at AND
        (archived_at IS NULL OR archived_at >= created_at)
    )
);

CREATE UNIQUE INDEX exam_resources_active_position_key
    ON exam_resources (exam_id, position) WHERE archived_at IS NULL;

CREATE TABLE exam_starter_workspace_objects (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL REFERENCES exams(id) ON DELETE CASCADE,
    created_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    state varchar(16) NOT NULL CHECK (state IN ('staged', 'current', 'reclaimable', 'claimed')),
    content_version text,
    media_type varchar(255),
    size_bytes bigint,
    sha256 char(64),
    reclaim_after timestamptz,
    claim_token varchar(128),
    claimed_at timestamptz,
    retired_by_audit_event_id varchar(26),
    CONSTRAINT exam_starter_workspace_objects_retired_9cde8689_canonical_check CHECK (
        retired_by_audit_event_id IS NULL OR retired_by_audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'
    ),
    CONSTRAINT exam_starter_workspace_objects_retirement_check CHECK (
        retired_by_audit_event_id IS NULL OR state IN ('reclaimable', 'claimed')
    ),
    UNIQUE (exam_id, id),
    CONSTRAINT exam_starter_workspace_objects_lifecycle_check CHECK (
        updated_at >= created_at AND expires_at > created_at AND
        (reclaim_after IS NULL OR reclaim_after >= created_at) AND
        (claimed_at IS NULL OR claimed_at >= created_at)
    ),
    CONSTRAINT exam_starter_workspace_objects_content_check CHECK (
        (state = 'staged' AND
            content_version IS NULL AND media_type IS NULL AND
            size_bytes IS NULL AND sha256 IS NULL
        ) OR (state = 'current' AND
            content_version IS NOT NULL AND
            content_version ~ '^[A-Za-z0-9_-]{26}$' AND
            media_type IS NOT NULL AND char_length(btrim(media_type)) > 0 AND
            size_bytes IS NOT NULL AND
            size_bytes BETWEEN 0 AND 104857600 AND
            sha256 IS NOT NULL AND
            sha256 ~ '^[0-9a-f]{64}$'
        ) OR (state IN ('reclaimable', 'claimed') AND (
            (content_version IS NULL AND media_type IS NULL AND
                size_bytes IS NULL AND sha256 IS NULL) OR
            (content_version IS NOT NULL AND
                content_version ~ '^[A-Za-z0-9_-]{26}$' AND
                media_type IS NOT NULL AND char_length(btrim(media_type)) > 0 AND
                size_bytes IS NOT NULL AND
                size_bytes BETWEEN 0 AND 104857600 AND
                sha256 IS NOT NULL AND
                sha256 ~ '^[0-9a-f]{64}$')
        ))
    ),
    CONSTRAINT exam_starter_workspace_objects_reclaim_check CHECK (
        (state IN ('reclaimable', 'claimed')) = (reclaim_after IS NOT NULL)
    ),
    CONSTRAINT exam_starter_workspace_objects_claim_check CHECK (
        (claim_token IS NULL) = (claimed_at IS NULL) AND
        (state = 'claimed') = (claim_token IS NOT NULL) AND
        (claim_token IS NULL OR char_length(btrim(claim_token)) > 0)
    )
);

CREATE INDEX exam_starter_workspace_objects_cleanup_idx
    ON exam_starter_workspace_objects (state, reclaim_after, id)
    WHERE state IN ('reclaimable', 'claimed');
CREATE INDEX exam_starter_workspace_objects_expiry_idx
    ON exam_starter_workspace_objects (expires_at, id) WHERE state = 'staged';

CREATE TABLE exam_starter_workspace_entries (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL REFERENCES exams(id) ON DELETE CASCADE,
    kind varchar(16) NOT NULL CHECK (kind IN ('file', 'directory')),
    path text NOT NULL,
    current_object_id varchar(26),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    CONSTRAINT exam_starter_workspace_entries_current_object_fkey
        FOREIGN KEY (exam_id, current_object_id)
        REFERENCES exam_starter_workspace_objects(exam_id, id),
    CONSTRAINT exam_starter_workspace_entries_content_check CHECK (
        (kind = 'file' AND (archived_at IS NOT NULL OR current_object_id IS NOT NULL)) OR
        (kind = 'directory' AND current_object_id IS NULL)
    ),
    CONSTRAINT exam_starter_workspace_entries_path_check CHECK (
        octet_length(path) BETWEEN 1 AND 1024
    ),
    CONSTRAINT exam_starter_workspace_entries_lifecycle_check CHECK (
        updated_at >= created_at AND
        (archived_at IS NULL OR archived_at >= created_at)
    )
);

CREATE UNIQUE INDEX exam_starter_workspace_entries_active_path_key
    ON exam_starter_workspace_entries (exam_id, path) WHERE archived_at IS NULL;
CREATE UNIQUE INDEX exam_starter_workspace_entries_current_object_key
    ON exam_starter_workspace_entries (current_object_id)
    WHERE current_object_id IS NOT NULL;

-- Published Exam Revisions are immutable aggregate snapshots. Canonical policy
-- bytes remain bytea because JSONB textual order is not a digest contract.
ALTER TABLE exam_resources
    ADD CONSTRAINT exam_resources_exam_id_id_file_entry_id_key UNIQUE (exam_id, id, file_entry_id);
ALTER TABLE exam_starter_workspace_entries
    ADD CONSTRAINT exam_starter_workspace_entries_exam_id_id_key UNIQUE (exam_id, id);
ALTER TABLE file_renditions
    ADD CONSTRAINT file_renditions_id_file_revision_id_key UNIQUE (id, file_revision_id);

CREATE TABLE exam_revisions (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL REFERENCES exams(id),
    number bigint NOT NULL CHECK (number > 0),
    snapshot_schema_version integer NOT NULL CHECK (snapshot_schema_version = 1),
    source_draft_revision bigint NOT NULL CHECK (source_draft_revision > 0),
    title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 200),
    instructions_markdown text NOT NULL DEFAULT '' CHECK (octet_length(instructions_markdown) <= 65536),
    policy_schema_version integer NOT NULL CHECK (policy_schema_version > 0),
    policy_document jsonb NOT NULL,
    policy_canonical bytea NOT NULL CHECK (octet_length(policy_canonical) BETWEEN 1 AND 65536),
    policy_digest char(64) NOT NULL CHECK (policy_digest ~ '^[0-9a-f]{64}$'),
    browser_policy_document jsonb NOT NULL CHECK (octet_length(browser_policy_document::text) <= 65536),
    browser_policy_canonical bytea NOT NULL CHECK (octet_length(browser_policy_canonical) BETWEEN 1 AND 32768),
    browser_policy_digest varchar(71) NOT NULL CHECK (browser_policy_digest ~ '^sha256:[0-9a-f]{64}$'),
    candidate_correction_summary text,
    candidate_correction_changed_areas text[],
    candidate_correction_affected_capabilities text[],
    candidate_correction_acknowledgement_required boolean,
    starter_workspace_digest char(64) NOT NULL CHECK (starter_workspace_digest ~ '^[0-9a-f]{64}$'),
    content_digest char(64) NOT NULL CHECK (content_digest ~ '^[0-9a-f]{64}$'),
    exam_resource_max_count integer NOT NULL DEFAULT 10 CHECK (exam_resource_max_count BETWEEN 1 AND 100),
    exam_resource_max_bytes bigint NOT NULL DEFAULT 10485760 CHECK (exam_resource_max_bytes BETWEEN 1 AND 104857600),
    exam_workspace_max_entries integer NOT NULL DEFAULT 500 CHECK (exam_workspace_max_entries BETWEEN 1 AND 5000),
    exam_workspace_max_file_bytes bigint NOT NULL DEFAULT 10485760 CHECK (exam_workspace_max_file_bytes BETWEEN 1 AND 104857600),
    exam_workspace_max_total_bytes bigint NOT NULL DEFAULT 52428800 CHECK (
        exam_workspace_max_total_bytes BETWEEN exam_workspace_max_file_bytes AND 1073741824
    ),
    resource_count smallint NOT NULL CHECK (resource_count BETWEEN 0 AND exam_resource_max_count),
    starter_entry_count integer NOT NULL CHECK (starter_entry_count BETWEEN 0 AND exam_workspace_max_entries),
    starter_total_bytes bigint NOT NULL CHECK (starter_total_bytes BETWEEN 0 AND exam_workspace_max_total_bytes),
    published_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    published_at timestamptz NOT NULL,
    base_revision_id varchar(26),
    publication_kind varchar(24) NOT NULL CHECK (publication_kind IN ('standard', 'live_correction')),
    sealed boolean NOT NULL DEFAULT false,
    UNIQUE (exam_id, id),
    UNIQUE (exam_id, id, sealed),
    UNIQUE (exam_id, number),
    CONSTRAINT exam_revisions_base_revision_fkey
        FOREIGN KEY (exam_id, base_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT exam_revisions_base_not_self_check CHECK (base_revision_id IS NULL OR base_revision_id <> id),
    CONSTRAINT exam_revisions_candidate_correction_check CHECK (
        (publication_kind = 'standard' AND candidate_correction_summary IS NULL AND
            candidate_correction_changed_areas IS NULL AND candidate_correction_affected_capabilities IS NULL AND
            candidate_correction_acknowledgement_required IS NULL) OR
        (publication_kind = 'live_correction' AND base_revision_id IS NOT NULL AND
            candidate_correction_summary IS NOT NULL AND candidate_correction_changed_areas IS NOT NULL AND
            candidate_correction_affected_capabilities IS NOT NULL AND
            candidate_correction_summary = btrim(candidate_correction_summary) AND
            char_length(candidate_correction_summary) BETWEEN 1 AND 500 AND
            octet_length(candidate_correction_summary) <= 2000 AND
            cardinality(candidate_correction_changed_areas) BETWEEN 1 AND 3 AND
            candidate_correction_changed_areas <@ ARRAY['instructions','resources','browser_policy']::text[] AND
            cardinality(candidate_correction_affected_capabilities) BETWEEN 1 AND 4 AND
            candidate_correction_affected_capabilities = array_remove(ARRAY[
                CASE WHEN 'browser' = ANY(candidate_correction_affected_capabilities) THEN 'browser' END,
                CASE WHEN 'submission' = ANY(candidate_correction_affected_capabilities) THEN 'submission' END,
                CASE WHEN 'workspace' = ANY(candidate_correction_affected_capabilities) THEN 'workspace' END
            ], NULL) AND
            (NOT ('browser_policy' = ANY(candidate_correction_changed_areas)) OR
                'browser' = ANY(candidate_correction_affected_capabilities)) AND
            (NOT (candidate_correction_changed_areas && ARRAY['instructions','resources']::text[]) OR
                candidate_correction_affected_capabilities @> ARRAY['submission','workspace']::text[]) AND
            candidate_correction_acknowledgement_required IS NOT NULL)
    )
);


CREATE TABLE exam_revision_resources (
    exam_revision_id varchar(26) NOT NULL,
    exam_id varchar(26) NOT NULL,
    resource_id varchar(26) NOT NULL,
    file_entry_id varchar(26) NOT NULL,
    file_revision_id varchar(26) NOT NULL,
    rendition_id varchar(26) NOT NULL,
    display_name text NOT NULL CHECK (char_length(display_name) BETWEEN 1 AND 255),
    description_markdown text NOT NULL DEFAULT '' CHECK (octet_length(description_markdown) <= 16384),
    position smallint NOT NULL CHECK (position BETWEEN 0 AND 99),
    media_type varchar(255) NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes BETWEEN 0 AND 104857600),
    sha256 char(64) NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    PRIMARY KEY (exam_revision_id, resource_id),
    UNIQUE (exam_revision_id, position),
    CONSTRAINT exam_revision_resources_revision_fkey
        FOREIGN KEY (exam_id, exam_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT exam_revision_resources_resource_fkey
        FOREIGN KEY (exam_id, resource_id, file_entry_id) REFERENCES exam_resource_identities(exam_id, id, file_entry_id),
    CONSTRAINT exam_revision_resources_file_revision_fkey
        FOREIGN KEY (file_revision_id, file_entry_id) REFERENCES file_revisions(id, file_entry_id),
    CONSTRAINT exam_revision_resources_rendition_fkey
        FOREIGN KEY (rendition_id, file_revision_id) REFERENCES file_renditions(id, file_revision_id)
);

CREATE TABLE exam_revision_starter_workspace_entries (
    exam_revision_id varchar(26) NOT NULL,
    exam_id varchar(26) NOT NULL,
    entry_id varchar(26) NOT NULL,
    kind varchar(16) NOT NULL CHECK (kind IN ('file', 'directory')),
    path text NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 1024),
    object_id varchar(26),
    content_version text,
    media_type varchar(255),
    size_bytes bigint,
    sha256 char(64),
    PRIMARY KEY (exam_revision_id, entry_id),
    UNIQUE (exam_revision_id, path),
    CONSTRAINT exam_revision_workspace_revision_fkey
        FOREIGN KEY (exam_id, exam_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT exam_revision_workspace_entry_fkey
        FOREIGN KEY (exam_id, entry_id) REFERENCES exam_starter_workspace_entries(exam_id, id),
    CONSTRAINT exam_revision_workspace_object_fkey
        FOREIGN KEY (exam_id, object_id) REFERENCES exam_starter_workspace_objects(exam_id, id),
    CONSTRAINT exam_revision_workspace_content_check CHECK (
        (kind = 'directory' AND object_id IS NULL AND content_version IS NULL AND media_type IS NULL AND size_bytes IS NULL AND sha256 IS NULL) OR
        (kind = 'file' AND object_id IS NOT NULL AND content_version ~ '^[A-Za-z0-9_-]{26}$' AND
            media_type IS NOT NULL AND char_length(btrim(media_type)) > 0 AND
            size_bytes BETWEEN 0 AND 104857600 AND sha256 ~ '^[0-9a-f]{64}$')
    )
);

ALTER TABLE exams
    ADD CONSTRAINT exams_default_revision_fkey
    FOREIGN KEY (id, default_revision_id) REFERENCES exam_revisions(exam_id, id);
ALTER TABLE exam_drafts
    ADD CONSTRAINT exam_drafts_base_revision_fkey
    FOREIGN KEY (exam_id, base_revision_id) REFERENCES exam_revisions(exam_id, id);

CREATE FUNCTION guard_exam_revision_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND NOT OLD.sealed AND NEW.sealed AND
       (to_jsonb(NEW) - 'sealed') = (to_jsonb(OLD) - 'sealed') THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'published Exam Revisions are immutable' USING ERRCODE = '55000';
END;
$$;

CREATE FUNCTION reject_exam_revision_child_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'published Exam Revision children are immutable' USING ERRCODE = '55000';
END;
$$;

CREATE FUNCTION reject_sealed_exam_revision_child_insert() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    revision_sealed boolean;
BEGIN
    -- Publication already owns this Exam row. A concurrent insertion waits
    -- until that transaction seals the Revision before it can inspect it.
    PERFORM 1 FROM exams WHERE id = NEW.exam_id FOR KEY SHARE;
    SELECT sealed INTO revision_sealed FROM exam_revisions
        WHERE exam_id = NEW.exam_id AND id = NEW.exam_revision_id;
    IF revision_sealed THEN
        RAISE EXCEPTION 'published Exam Revision children are immutable' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION enforce_exam_revision_sealed() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    current_revision exam_revisions%ROWTYPE;
    actual_resources integer;
    actual_starter_entries integer;
    actual_starter_bytes bigint;
BEGIN
    SELECT * INTO current_revision FROM exam_revisions WHERE id = NEW.id;
    SELECT count(*) INTO actual_resources FROM exam_revision_resources
        WHERE exam_revision_id = NEW.id;
    SELECT count(*), COALESCE(sum(size_bytes), 0)
        INTO actual_starter_entries, actual_starter_bytes
        FROM exam_revision_starter_workspace_entries
        WHERE exam_revision_id = NEW.id;
    IF NOT current_revision.sealed OR current_revision.resource_count <> actual_resources OR
       current_revision.starter_entry_count <> actual_starter_entries OR
       current_revision.starter_total_bytes <> actual_starter_bytes THEN
        RAISE EXCEPTION 'Exam Revision snapshot was not sealed completely' USING ERRCODE = '23514';
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER exam_revisions_immutable
    BEFORE UPDATE OR DELETE ON exam_revisions
    FOR EACH ROW EXECUTE FUNCTION guard_exam_revision_mutation();
CREATE TRIGGER exam_revision_resources_immutable
    BEFORE UPDATE OR DELETE ON exam_revision_resources
    FOR EACH ROW EXECUTE FUNCTION reject_exam_revision_child_mutation();
CREATE TRIGGER exam_revision_workspace_immutable
    BEFORE UPDATE OR DELETE ON exam_revision_starter_workspace_entries
    FOR EACH ROW EXECUTE FUNCTION reject_exam_revision_child_mutation();
CREATE TRIGGER exam_revision_resources_insert_guard
    BEFORE INSERT ON exam_revision_resources
    FOR EACH ROW EXECUTE FUNCTION reject_sealed_exam_revision_child_insert();
CREATE TRIGGER exam_revision_workspace_insert_guard
    BEFORE INSERT ON exam_revision_starter_workspace_entries
    FOR EACH ROW EXECUTE FUNCTION reject_sealed_exam_revision_child_insert();
CREATE CONSTRAINT TRIGGER exam_revision_sealed_check
    AFTER INSERT OR UPDATE ON exam_revisions
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION enforce_exam_revision_sealed();

-- One Sitting delivers one sealed Exam Revision to one exact Class. The
-- constant boolean in the composite foreign key makes the sealed-only rule a
-- database invariant, rather than a convention of the scheduling adapter.
CREATE TABLE exam_sittings (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL REFERENCES exams(id),
    exam_revision_id varchar(26) NOT NULL,
    exam_revision_sealed boolean NOT NULL DEFAULT true CHECK (exam_revision_sealed),
    class_id varchar(26) NOT NULL REFERENCES classes(id),
    scheduled_start_at timestamptz NOT NULL,
    scheduled_end_at timestamptz NOT NULL,
    -- The optional join window: when candidates may join early to prepare,
    -- and when first entry closes. The sitting still opens at its scheduled
    -- start. Both freeze when the sitting opens.
    join_opens_at timestamptz,
    join_closes_at timestamptz,
    state varchar(16) NOT NULL CHECK (state IN ('scheduled', 'open', 'paused', 'closing', 'closed', 'canceled')),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    opened_at timestamptz,
    paused_at timestamptz,
    closing_at timestamptz,
    closed_at timestamptz,
    canceled_at timestamptz,
    reason_code varchar(32),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    -- Join-window changes do not change the schedule announced in mail.
    mail_schedule_revision bigint NOT NULL DEFAULT 1 CHECK (mail_schedule_revision BETWEEN 1 AND revision),
    mail_reconciliation_actor_user_id varchar(26) REFERENCES users(id),
    mail_disabled_suppressed_revision bigint,
    mail_disabled_suppressed_audience_revision bigint,
    mail_disabled_suppressed_eligibility_revision bigint,
    UNIQUE (exam_id, id),
    CONSTRAINT exam_sittings_revision_fkey
        FOREIGN KEY (exam_id, exam_revision_id, exam_revision_sealed)
        REFERENCES exam_revisions(exam_id, id, sealed),
    CONSTRAINT exam_sittings_schedule_check CHECK (scheduled_start_at < scheduled_end_at),
    CONSTRAINT exam_sittings_join_window_check CHECK (
        (join_opens_at IS NULL OR join_opens_at <= scheduled_start_at) AND
        (join_closes_at IS NULL OR (join_closes_at > scheduled_start_at AND join_closes_at <= scheduled_end_at))
    ),
    CONSTRAINT exam_sittings_mail_disabled_suppressed_revision_check CHECK (
        (mail_disabled_suppressed_revision IS NULL AND mail_disabled_suppressed_audience_revision IS NULL AND
            mail_disabled_suppressed_eligibility_revision IS NULL) OR
        (mail_disabled_suppressed_revision BETWEEN 1 AND mail_schedule_revision AND mail_disabled_suppressed_audience_revision >= 0 AND
            mail_disabled_suppressed_eligibility_revision >= 0)
    ),
    CONSTRAINT exam_sittings_timestamps_check CHECK (
        updated_at >= created_at AND
        (opened_at IS NULL OR opened_at BETWEEN created_at AND updated_at) AND
        (paused_at IS NULL OR paused_at BETWEEN created_at AND updated_at) AND
        (closing_at IS NULL OR closing_at BETWEEN created_at AND updated_at) AND
        (closed_at IS NULL OR closed_at BETWEEN created_at AND updated_at) AND
        (canceled_at IS NULL OR canceled_at BETWEEN created_at AND updated_at)
    ),
    CONSTRAINT exam_sittings_lifecycle_check CHECK (
        (state = 'scheduled' AND opened_at IS NULL AND paused_at IS NULL AND closing_at IS NULL AND
            closed_at IS NULL AND canceled_at IS NULL AND reason_code IS NULL) OR
        (state = 'open' AND opened_at IS NOT NULL AND paused_at IS NULL AND closing_at IS NULL AND
            closed_at IS NULL AND canceled_at IS NULL AND reason_code IS NULL) OR
        (state = 'paused' AND opened_at IS NOT NULL AND paused_at IS NOT NULL AND closing_at IS NULL AND
            closed_at IS NULL AND canceled_at IS NULL AND reason_code IS NULL) OR
        (state = 'closing' AND opened_at IS NOT NULL AND paused_at IS NULL AND closing_at IS NOT NULL AND
            closed_at IS NULL AND canceled_at IS NULL AND reason_code IN ('manager_closed', 'scheduled_end_reached')) OR
        (state = 'closed' AND opened_at IS NOT NULL AND paused_at IS NULL AND closing_at IS NOT NULL AND
            closed_at IS NOT NULL AND canceled_at IS NULL AND reason_code IN ('manager_closed', 'scheduled_end_reached')) OR
        (state = 'canceled' AND opened_at IS NULL AND paused_at IS NULL AND closing_at IS NULL AND
            closed_at IS NULL AND canceled_at IS NOT NULL AND
            reason_code IN ('manager_canceled', 'schedule_elapsed', 'academic_structure_invalid'))
    )
);

-- Pausing, resuming and entering Closing record their domain event in the
-- transaction that changes the state, whichever path changes it.
CREATE FUNCTION record_exam_sitting_state_event() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    sitting_data jsonb := jsonb_build_object('sitting_id', NEW.id, 'exam_id', NEW.exam_id);
BEGIN
    IF NEW.state = OLD.state THEN
        RETURN NEW;
    END IF;
    IF NEW.state = 'paused' THEN
        PERFORM enqueue_domain_event('exam.sitting.paused', sitting_data, NEW.paused_at);
    ELSIF OLD.state = 'paused' AND NEW.state = 'open' THEN
        PERFORM enqueue_domain_event('exam.sitting.resumed', sitting_data, NEW.updated_at);
    ELSIF NEW.state = 'closing' THEN
        PERFORM enqueue_domain_event('exam.sitting.closing', sitting_data, NEW.closing_at);
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_sittings_state_events
    AFTER UPDATE OF state ON exam_sittings FOR EACH ROW
    EXECUTE FUNCTION record_exam_sitting_state_event();

CREATE INDEX exam_sittings_exam_schedule_idx
    ON exam_sittings (exam_id, scheduled_start_at DESC, id DESC);
CREATE INDEX exam_sittings_exam_class_schedule_idx
    ON exam_sittings (exam_id, class_id, scheduled_start_at DESC, id DESC);
CREATE INDEX exam_sittings_exam_state_schedule_idx
    ON exam_sittings (exam_id, state, scheduled_start_at DESC, id DESC);
CREATE INDEX exam_sittings_lifecycle_open_due_idx
    ON exam_sittings (scheduled_start_at, id) WHERE state = 'scheduled';
CREATE INDEX exam_sittings_lifecycle_deadline_due_idx
    ON exam_sittings (scheduled_end_at, id) WHERE state IN ('open', 'paused');
CREATE INDEX exam_sittings_lifecycle_closing_due_idx
    ON exam_sittings (closing_at, id) WHERE state = 'closing';
-- The administration counts show how many Sittings are under way.
CREATE INDEX exam_sittings_under_way_idx
    ON exam_sittings (state) WHERE state IN ('open', 'paused', 'closing');

-- Resource bytes staged for a live correction remain pending and invisible
-- until the named correction transaction consumes them. Exact command replay
-- returns the same preallocated identities and current stage state.
CREATE TABLE exam_correction_resource_stages (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL,
    exam_sitting_id varchar(26) NOT NULL,
    base_revision_id varchar(26) NOT NULL,
    target varchar(16) NOT NULL CHECK (target IN ('addition', 'replacement')),
    resource_id varchar(26) NOT NULL,
    file_entry_id varchar(26) NOT NULL,
    file_revision_id varchar(26) NOT NULL UNIQUE,
    upload_lease_id varchar(26) NOT NULL UNIQUE,
    rendition_id varchar(26) NOT NULL UNIQUE,
    created_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    state varchar(16) NOT NULL CHECK (state IN ('pending', 'ready', 'consumed')),
    created_at timestamptz NOT NULL,
    cleanup_protected_until timestamptz NOT NULL,
    ready_at timestamptz,
    consumed_at timestamptz,
    CONSTRAINT exam_correction_stages_sitting_fkey
        FOREIGN KEY (exam_id, exam_sitting_id) REFERENCES exam_sittings(exam_id, id),
    CONSTRAINT exam_correction_stages_base_fkey
        FOREIGN KEY (exam_id, base_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT exam_correction_stages_identity_fkey
        FOREIGN KEY (exam_id, resource_id, file_entry_id)
        REFERENCES exam_resource_identities(exam_id, id, file_entry_id),
    CONSTRAINT exam_correction_stages_file_revision_fkey
        FOREIGN KEY (file_revision_id, file_entry_id) REFERENCES file_revisions(id, file_entry_id),
    CONSTRAINT exam_correction_stages_upload_lease_fkey
        FOREIGN KEY (upload_lease_id) REFERENCES upload_leases(id),
    CONSTRAINT exam_correction_stages_state_check CHECK (
        (state = 'pending' AND ready_at IS NULL AND consumed_at IS NULL) OR
        (state = 'ready' AND ready_at IS NOT NULL AND consumed_at IS NULL) OR
        (state = 'consumed' AND ready_at IS NOT NULL AND consumed_at IS NOT NULL)
    ),
    CONSTRAINT exam_correction_stages_time_check CHECK (
        cleanup_protected_until >= created_at AND
        (ready_at IS NULL OR ready_at >= created_at) AND
        (consumed_at IS NULL OR consumed_at >= ready_at)
    )
);

CREATE INDEX exam_correction_resource_stages_sitting_state_idx
    ON exam_correction_resource_stages (exam_sitting_id, state, id);

CREATE TABLE class_members (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    mail_audience_revision bigint NOT NULL CHECK (mail_audience_revision > 0),
    class_id varchar(26) NOT NULL,
    academic_period_id varchar(26) NOT NULL REFERENCES academic_periods(id),
    user_id varchar(26) NOT NULL REFERENCES users(id),
    start_at timestamptz NOT NULL,
    end_at timestamptz,
    CONSTRAINT class_members_start_at_end_at_check CHECK (end_at IS NULL OR end_at > start_at),
    CONSTRAINT class_members_class_id_academic_period_id_fkey
        FOREIGN KEY (class_id, academic_period_id)
        REFERENCES classes(id, academic_period_id),
    CONSTRAINT class_members_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX class_members_one_active_class_per_period_key
    ON class_members (user_id, academic_period_id)
    WHERE archived_at IS NULL AND end_at IS NULL;
CREATE INDEX class_members_current_class_user_idx
    ON class_members (class_id, user_id, start_at, end_at)
    WHERE archived_at IS NULL;
CREATE INDEX class_members_class_user_history_idx
    ON class_members (class_id, user_id, start_at, end_at, archived_at);

-- One bounded Sitting transition owns one encrypted, release-frozen render
-- bundle. Its expansion Job pages the current roster and the durable
-- last-communicated projection; deleting the bundle after terminal expansion
-- destroys the shared recoverable payload without deleting mail history.
CREATE TABLE exam_sitting_mail_fanouts (
    occurrence_id varchar(26) PRIMARY KEY REFERENCES mail_occurrences(id),
    bundle_id varchar(26) UNIQUE REFERENCES mail_fanout_bundles(id) ON DELETE SET NULL,
    exam_sitting_id varchar(26) NOT NULL REFERENCES exam_sittings(id),
    sitting_revision bigint NOT NULL CHECK (sitting_revision > 0),
    prior_class_id varchar(26) REFERENCES classes(id),
    change_kind varchar(16) NOT NULL CHECK (change_kind IN ('scheduled', 'rescheduled', 'canceled', 'reconciled')),
    created_at timestamptz NOT NULL,
    deadline timestamptz NOT NULL CHECK (deadline > created_at),
    completed_at timestamptz,
	terminal_reason varchar(24) NOT NULL DEFAULT '' CHECK (terminal_reason IN
		('', 'completed', 'superseded', 'suppressed_disabled', 'expired', 'failed', 'orphaned')),
    CONSTRAINT exam_sitting_mail_fanouts_lifecycle_check CHECK (
		((completed_at IS NULL AND bundle_id IS NOT NULL AND terminal_reason = '') OR
		 (completed_at IS NOT NULL AND bundle_id IS NULL AND terminal_reason <> '')) AND
        (completed_at IS NULL OR completed_at >= created_at)
    )
);

CREATE INDEX exam_sitting_mail_fanouts_sitting_revision_idx
    ON exam_sitting_mail_fanouts (exam_sitting_id, sitting_revision DESC);
CREATE UNIQUE INDEX exam_sitting_mail_fanouts_one_active_per_sitting_key
    ON exam_sitting_mail_fanouts (exam_sitting_id) WHERE completed_at IS NULL;

-- Desired delivery identity fences Start against a newer schedule fact. The
-- communicated columns advance only when SMTP accepts that desired delivery.
CREATE TABLE exam_sitting_mail_recipients (
    exam_sitting_id varchar(26) NOT NULL REFERENCES exam_sittings(id),
    user_id varchar(26) NOT NULL REFERENCES users(id),
    desired_occurrence_id varchar(26) REFERENCES mail_occurrences(id),
    desired_delivery_id varchar(26) REFERENCES mail_deliveries(id),
    desired_sitting_revision bigint CHECK (desired_sitting_revision > 0),
    desired_template_key varchar(128),
    communicated_sitting_revision bigint CHECK (communicated_sitting_revision > 0),
    communicated_template_key varchar(128),
    communicated_class_id varchar(26) REFERENCES classes(id),
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (exam_sitting_id, user_id),
    CONSTRAINT exam_sitting_mail_recipients_desired_check CHECK (
        (desired_occurrence_id IS NULL) = (desired_delivery_id IS NULL) AND
        (desired_delivery_id IS NULL) = (desired_sitting_revision IS NULL) AND
        (desired_sitting_revision IS NULL) = (desired_template_key IS NULL) AND
        (desired_template_key IS NULL OR desired_template_key IN
            ('exam.sitting_scheduled', 'exam.sitting_rescheduled', 'exam.sitting_canceled', 'exam.sitting_assignment_removed'))
    ),
    CONSTRAINT exam_sitting_mail_recipients_communicated_check CHECK (
        (communicated_sitting_revision IS NULL) = (communicated_template_key IS NULL) AND
        (communicated_template_key IS NULL) = (communicated_class_id IS NULL) AND
        (communicated_template_key IS NULL OR communicated_template_key IN
            ('exam.sitting_scheduled', 'exam.sitting_rescheduled', 'exam.sitting_canceled', 'exam.sitting_assignment_removed'))
    )
);

CREATE INDEX exam_sitting_mail_recipients_user_idx
    ON exam_sitting_mail_recipients (user_id, exam_sitting_id);

ALTER TABLE invitations
    ADD CONSTRAINT invitations_accepted_affiliation_id_fkey
    FOREIGN KEY (accepted_affiliation_id) REFERENCES affiliations(id),
    ADD CONSTRAINT invitations_accepted_class_member_id_fkey
    FOREIGN KEY (accepted_class_member_id) REFERENCES class_members(id),
    ADD CONSTRAINT invitations_accepted_academic_unit_member_id_fkey
    FOREIGN KEY (accepted_academic_unit_member_id) REFERENCES academic_unit_members(id);

CREATE TABLE roles (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    name varchar(64) NOT NULL,
    display_name varchar(512) NOT NULL,
    description varchar(4096) NOT NULL DEFAULT '',
    permissions text[] NOT NULL DEFAULT '{}',
    built_in boolean NOT NULL DEFAULT false,
    -- The person who last created, changed or archived the Role. Built-in
    -- roles change only with the server, so theirs stays empty.
    updated_by_user_id varchar(26) REFERENCES users(id),
    CONSTRAINT roles_lifecycle_check CHECK (updated_at >= created_at)
);

-- Removing a User checks the roles they last changed.
CREATE INDEX roles_updated_by_user_id_idx
    ON roles (updated_by_user_id)
    WHERE updated_by_user_id IS NOT NULL;

CREATE UNIQUE INDEX roles_name_key ON roles (name) WHERE archived_at IS NULL;

ALTER TABLE invitations
    ADD CONSTRAINT invitations_role_id_fkey FOREIGN KEY (role_id) REFERENCES roles(id);

ALTER TABLE onboarding_imports
    ADD CONSTRAINT onboarding_imports_role_id_fkey FOREIGN KEY (role_id) REFERENCES roles(id);

ALTER TABLE onboarding_import_rows
    ADD CONSTRAINT onboarding_import_rows_role_id_fkey FOREIGN KEY (role_id) REFERENCES roles(id);
ALTER TABLE onboarding_import_rows
    ADD CONSTRAINT onboarding_import_rows_destination_relationship_ref_fkey
    FOREIGN KEY (destination_relationship_ref) REFERENCES class_members(id);

CREATE TABLE role_bindings (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    role_id varchar(26) NOT NULL REFERENCES roles(id),
    -- Kept as a canonical provenance identifier without a foreign key because
    -- terminal Invitation rows are retention-bounded while Role history is not.
    origin_invitation_id varchar(26),
    origin_academic_unit_member_id varchar(26) REFERENCES academic_unit_members(id),
    scope_type varchar(32) NOT NULL CHECK (scope_type IN ('institution', 'academic_unit', 'class')),
    scope_id varchar(26) NOT NULL,
    start_at timestamptz NOT NULL,
    end_at timestamptz,
    -- Who granted the Role, kept for the record. An invitation row names its
    -- inviter, who is the importer for an imported invitation; the bootstrap
    -- row has no person behind it.
    granted_by_user_id varchar(26) REFERENCES users(id),
    granted_via varchar(16) NOT NULL CHECK (granted_via IN ('manual', 'invitation', 'import', 'bootstrap')),
    CONSTRAINT role_bindings_granted_by_check CHECK ((granted_via = 'bootstrap') = (granted_by_user_id IS NULL)),
    CONSTRAINT role_bindings_start_at_end_at_check CHECK (end_at IS NULL OR end_at > start_at),
    CONSTRAINT role_bindings_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX role_bindings_user_id_role_id_scope_type_scope_id_key
    ON role_bindings (user_id, role_id, scope_type, scope_id)
    WHERE archived_at IS NULL AND end_at IS NULL;

CREATE INDEX role_bindings_user_id_scope_type_scope_id_idx
    ON role_bindings (user_id, scope_type, scope_id)
    WHERE archived_at IS NULL AND end_at IS NULL;

-- Removing a User checks the bindings they granted.
CREATE INDEX role_bindings_granted_by_user_id_idx
    ON role_bindings (granted_by_user_id)
    WHERE granted_by_user_id IS NOT NULL;

CREATE INDEX role_bindings_user_id_start_at_end_at_idx
    ON role_bindings (user_id, start_at, end_at)
    WHERE archived_at IS NULL;

CREATE INDEX role_bindings_expiry_idx ON role_bindings (end_at, id)
    WHERE archived_at IS NULL AND end_at IS NOT NULL;

CREATE INDEX role_bindings_origin_invitation_id_idx
    ON role_bindings (origin_invitation_id)
    WHERE origin_invitation_id IS NOT NULL;

ALTER TABLE invitations
    ADD CONSTRAINT invitations_accepted_role_binding_id_fkey
    FOREIGN KEY (accepted_role_binding_id) REFERENCES role_bindings(id);

CREATE TABLE desktop_registrations (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    institution_id varchar(26) NOT NULL REFERENCES institutions(id),
    public_jwk jsonb NOT NULL,
    key_thumbprint varchar(43) NOT NULL,
    display_name varchar(512) NOT NULL DEFAULT '',
    desktop_release varchar(64) NOT NULL,
    desktop_build_id varchar(128) NOT NULL,
    platform varchar(32) NOT NULL CHECK (platform IN ('darwin', 'win32', 'linux')),
    architecture varchar(32) NOT NULL CHECK (architecture IN ('arm64', 'x64')),
    realtime_protocol integer NOT NULL CHECK (realtime_protocol > 0),
    last_used_at timestamptz NOT NULL,
    renamed_at timestamptz,
    revoked_at timestamptz,
    UNIQUE (id, user_id),
    UNIQUE (user_id, institution_id, key_thumbprint),
    CONSTRAINT desktop_registrations_lifecycle_check CHECK (
        updated_at >= created_at AND last_used_at BETWEEN created_at AND updated_at AND
        (renamed_at IS NULL OR renamed_at BETWEEN created_at AND updated_at) AND
        (revoked_at IS NULL OR revoked_at BETWEEN created_at AND updated_at)
    ),
    CONSTRAINT desktop_registrations_jwk_check CHECK (
        jsonb_typeof(public_jwk) = 'object' AND
        public_jwk - 'kty' - 'crv' - 'x' - 'y' = '{}'::jsonb AND
        public_jwk->>'kty' = 'EC' AND public_jwk->>'crv' = 'P-256' AND
        public_jwk->>'x' ~ '^[A-Za-z0-9_-]{43}$' AND public_jwk->>'y' ~ '^[A-Za-z0-9_-]{43}$' AND
        key_thumbprint ~ '^[A-Za-z0-9_-]{43}$'
    )
);

CREATE INDEX desktop_registrations_user_last_used_idx
    ON desktop_registrations (user_id, last_used_at DESC, id);

CREATE TABLE sessions (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    client_type varchar(16) NOT NULL CHECK (client_type IN ('desktop', 'cli', 'web')),
    desktop_registration_id varchar(26),
    dpop_key_thumbprint varchar(43),
    desktop_release varchar(64),
    desktop_build_id varchar(128),
    desktop_platform varchar(32),
    desktop_architecture varchar(32),
    desktop_realtime_protocol integer,
    device_id varchar(128) NOT NULL DEFAULT '',
	device_name varchar(512) NOT NULL DEFAULT '',
	authentication_method varchar(64) NOT NULL,
	authentication_provider_id varchar(64) NOT NULL DEFAULT ''
		CHECK (authentication_provider_id = '' OR authentication_provider_id ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
	external_identity_id varchar(26) REFERENCES external_identities(id),
	authentication_strength varchar(32) NOT NULL
        CHECK (authentication_strength IN ('single_factor', 'multi_factor')),
    authenticated_at timestamptz NOT NULL,
    reauthenticated_at timestamptz,
    mfa_recovery_required boolean NOT NULL DEFAULT false,
    -- A Web Session of a User the Access Policy requires to use two-step
    -- verification, issued before that User has a second factor: it may only
    -- set up two-step verification, complete a challenge, or sign out.
    mfa_enrollment_required boolean NOT NULL DEFAULT false,
    authentication_generation bigint NOT NULL DEFAULT 0 CHECK (authentication_generation >= 0),
    mfa_completed_at timestamptz,
    last_activity_at timestamptz NOT NULL,
    idle_expires_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    revocation_reason varchar(1024) NOT NULL DEFAULT '',
    CONSTRAINT sessions_lifecycle_check CHECK (updated_at >= created_at),
    CONSTRAINT sessions_mfa_enrollment_required_check CHECK (
        NOT mfa_enrollment_required OR (client_type = 'web' AND authentication_strength = 'single_factor')
    ),
    CONSTRAINT sessions_reauthentication_check CHECK (reauthenticated_at IS NULL OR
        (reauthenticated_at >= authenticated_at AND reauthenticated_at <= updated_at)),
	CONSTRAINT sessions_revocation_check CHECK (
		(revoked_at IS NULL AND revocation_reason = '') OR
		(revoked_at IS NOT NULL AND revocation_reason IN (
			'access_policy_changed', 'account_disabled', 'administrator_all_sessions',
			'administrator_session', 'authentication_audit_failed', 'desktop_authorization_failed', 'email_change_undone', 'external_identity_unlinked',
			'inactive_user', 'password_changed', 'password_removed', 'password_reset', 'refresh_replay', 'mfa_reset',
			'user_all_sessions', 'user_other_sessions', 'user_logout', 'user_session', 'desktop_registration_revoked',
			'exam_attempt_session_lock', 'expired'
		))
	),
    CONSTRAINT sessions_desktop_registration_fkey
        FOREIGN KEY (desktop_registration_id, user_id) REFERENCES desktop_registrations(id, user_id),
    CONSTRAINT sessions_desktop_binding_check CHECK (
        (client_type = 'desktop' AND desktop_registration_id IS NOT NULL AND
         dpop_key_thumbprint ~ '^[A-Za-z0-9_-]{43}$' AND desktop_release IS NOT NULL AND
         desktop_build_id IS NOT NULL AND desktop_platform IN ('darwin', 'win32', 'linux') AND
         desktop_architecture IN ('arm64', 'x64') AND desktop_realtime_protocol > 0) OR
        (client_type <> 'desktop' AND desktop_registration_id IS NULL AND dpop_key_thumbprint IS NULL AND
         desktop_release IS NULL AND desktop_build_id IS NULL AND desktop_platform IS NULL AND
         desktop_architecture IS NULL AND desktop_realtime_protocol IS NULL)
    ),
	CONSTRAINT sessions_authentication_identity_check CHECK (
		(authentication_provider_id = '' AND external_identity_id IS NULL) OR
		(authentication_provider_id <> '' AND external_identity_id IS NOT NULL)
	)
);

-- Serves ListByUser ordering and, through the user_id prefix, every
-- per-user active-session lookup and revocation.
CREATE INDEX sessions_user_id_created_at_idx
    ON sessions (user_id, created_at DESC, id) WHERE archived_at IS NULL;
CREATE INDEX sessions_expires_at_idx
	ON sessions (expires_at) WHERE archived_at IS NULL AND revoked_at IS NULL;
CREATE INDEX sessions_authentication_provider_id_idx
	ON sessions (authentication_provider_id) WHERE archived_at IS NULL AND revoked_at IS NULL;
CREATE INDEX sessions_external_identity_id_idx
	ON sessions (external_identity_id) WHERE external_identity_id IS NOT NULL AND archived_at IS NULL AND revoked_at IS NULL;

-- An Attempt is the stable work identity for one candidate in one Sitting.
-- Admission copies only logical workspace metadata; immutable starter bytes
-- remain pinned through opaque starter-object identities until copy-on-write.
CREATE TABLE exam_attempts (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL,
    exam_sitting_id varchar(26) NOT NULL,
    candidate_user_id varchar(26) NOT NULL REFERENCES users(id),
    admission_revision_id varchar(26) NOT NULL,
    attempt_configuration_canonical bytea NOT NULL,
    attempt_configuration_digest varchar(71) NOT NULL,
    initial_desktop_release varchar(64) NOT NULL,
    initial_desktop_build_id varchar(128) NOT NULL,
    initial_desktop_platform varchar(32) NOT NULL,
    initial_desktop_architecture varchar(32) NOT NULL,
    state varchar(16) NOT NULL CHECK (state IN ('ready', 'active', 'suspended', 'submitted')),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    submitted_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    UNIQUE (exam_sitting_id, candidate_user_id),
    UNIQUE (exam_sitting_id, id),
    UNIQUE (id, exam_id, exam_sitting_id),
    UNIQUE (id, admission_revision_id),
    UNIQUE (id, exam_id, admission_revision_id),
    CONSTRAINT exam_attempts_sitting_fkey
        FOREIGN KEY (exam_id, exam_sitting_id) REFERENCES exam_sittings(exam_id, id),
    CONSTRAINT exam_attempts_admission_revision_fkey
        FOREIGN KEY (exam_id, admission_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT exam_attempts_configuration_check CHECK (
        octet_length(attempt_configuration_canonical) BETWEEN 1 AND 16384 AND
        attempt_configuration_digest ~ '^sha256:[0-9a-f]{64}$'
    ),
    CONSTRAINT exam_attempts_initial_desktop_check CHECK (
        initial_desktop_release ~ '^[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.-]+)?$' AND
        initial_desktop_build_id ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$' AND
        initial_desktop_platform IN ('darwin', 'win32', 'linux') AND
        initial_desktop_architecture IN ('arm64', 'x64')
    ),
    CONSTRAINT exam_attempts_lifecycle_check CHECK (
        updated_at >= created_at AND
        ((state IN ('ready', 'active', 'suspended') AND submitted_at IS NULL) OR
         (state = 'submitted' AND submitted_at BETWEEN created_at AND updated_at))
    )
);

CREATE INDEX exam_attempts_sitting_state_created_id_idx
    ON exam_attempts (exam_sitting_id, state, created_at DESC, id DESC);
CREATE INDEX exam_attempts_sitting_unfinished_id_idx
    ON exam_attempts (exam_sitting_id, id)
    WHERE state IN ('ready', 'active', 'suspended');
CREATE INDEX exam_attempts_sitting_created_id_idx
    ON exam_attempts (exam_sitting_id, created_at DESC, id DESC);
CREATE INDEX exam_attempts_candidate_created_id_idx
    ON exam_attempts (candidate_user_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX exam_attempts_one_unresolved_candidate_key
    ON exam_attempts (candidate_user_id)
    WHERE state IN ('ready', 'active', 'suspended');

CREATE TABLE exam_attempt_workspaces (
    id varchar(26) PRIMARY KEY,
    exam_attempt_id varchar(26) NOT NULL UNIQUE,
    admission_revision_id varchar(26) NOT NULL,
    cursor bigint NOT NULL DEFAULT 0 CHECK (cursor >= 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    UNIQUE (id, admission_revision_id),
    CONSTRAINT exam_attempt_workspaces_attempt_fkey
        FOREIGN KEY (exam_attempt_id, admission_revision_id)
        REFERENCES exam_attempts(id, admission_revision_id),
    CONSTRAINT exam_attempt_workspaces_lifecycle_check CHECK (updated_at >= created_at)
);

ALTER TABLE exam_revision_starter_workspace_entries
    ADD CONSTRAINT exam_revision_workspace_entry_object_key
    UNIQUE (exam_revision_id, entry_id, object_id);

CREATE TABLE exam_attempt_workspace_objects (
    id varchar(26) PRIMARY KEY,
    workspace_id varchar(26) NOT NULL REFERENCES exam_attempt_workspaces(id),
    admission_revision_id varchar(26) NOT NULL,
    source_starter_entry_id varchar(26),
    storage_origin varchar(16) NOT NULL CHECK (storage_origin IN ('starter', 'attempt')),
    starter_object_id varchar(26) REFERENCES exam_starter_workspace_objects(id),
    state varchar(16) NOT NULL CHECK (state IN ('staged', 'current', 'reclaimable', 'claimed')),
    content_version varchar(26),
    media_type varchar(255),
    size_bytes bigint,
    sha256 char(64),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    expires_at timestamptz,
    reclaim_after timestamptz,
    claim_token varchar(128),
    claimed_at timestamptz,
    retired_by_audit_event_id varchar(26),
    CONSTRAINT exam_attempt_workspace_objects_retired_1fe5b1b6_canonical_check CHECK (
        retired_by_audit_event_id IS NULL OR retired_by_audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'
    ),
    CONSTRAINT exam_attempt_workspace_objects_retirement_check CHECK (
        retired_by_audit_event_id IS NULL OR (storage_origin = 'attempt' AND state IN ('reclaimable', 'claimed'))
    ),
    UNIQUE (workspace_id, id),
    UNIQUE (workspace_id, id, admission_revision_id, source_starter_entry_id),
    CONSTRAINT exam_attempt_workspace_objects_source_fkey
        FOREIGN KEY (admission_revision_id, source_starter_entry_id, starter_object_id)
        REFERENCES exam_revision_starter_workspace_entries(exam_revision_id, entry_id, object_id),
    CONSTRAINT exam_attempt_workspace_objects_origin_check CHECK (
        (storage_origin = 'starter' AND source_starter_entry_id IS NOT NULL AND starter_object_id IS NOT NULL AND state = 'current') OR
        (storage_origin = 'attempt' AND source_starter_entry_id IS NULL AND starter_object_id IS NULL)
    ),
    CONSTRAINT exam_attempt_workspace_objects_content_check CHECK (
        (content_version IS NULL AND media_type IS NULL AND size_bytes IS NULL AND sha256 IS NULL) OR
        (content_version ~ '^[A-Za-z0-9_-]{26}$' AND char_length(btrim(media_type)) > 0 AND
         size_bytes BETWEEN 0 AND 104857600 AND sha256 ~ '^[0-9a-f]{64}$')
    ),
    CONSTRAINT exam_attempt_workspace_objects_lifecycle_check CHECK (
        updated_at >= created_at AND (expires_at IS NULL OR expires_at > created_at) AND
        ((storage_origin = 'starter' AND content_version IS NOT NULL AND expires_at IS NULL AND
          reclaim_after IS NULL AND claim_token IS NULL AND claimed_at IS NULL) OR
         (storage_origin = 'attempt' AND state = 'staged' AND expires_at IS NOT NULL AND
          reclaim_after IS NULL AND claim_token IS NULL AND claimed_at IS NULL) OR
         (storage_origin = 'attempt' AND state = 'current' AND content_version IS NOT NULL AND expires_at IS NULL AND
          reclaim_after IS NULL AND claim_token IS NULL AND claimed_at IS NULL) OR
         (storage_origin = 'attempt' AND state = 'reclaimable' AND reclaim_after IS NOT NULL AND
          claim_token IS NULL AND claimed_at IS NULL) OR
         (storage_origin = 'attempt' AND state = 'claimed' AND reclaim_after IS NOT NULL AND
          claim_token IS NOT NULL AND char_length(btrim(claim_token)) > 0 AND claimed_at = updated_at))
    )
);

CREATE INDEX exam_attempt_workspace_objects_starter_idx
    ON exam_attempt_workspace_objects (starter_object_id)
    WHERE starter_object_id IS NOT NULL;

CREATE INDEX exam_attempt_workspace_objects_staged_cleanup_idx
    ON exam_attempt_workspace_objects (expires_at, id)
    WHERE storage_origin = 'attempt' AND state = 'staged';

CREATE INDEX exam_attempt_workspace_objects_reclaimable_cleanup_idx
    ON exam_attempt_workspace_objects (reclaim_after, id)
    WHERE storage_origin = 'attempt' AND state = 'reclaimable';

CREATE INDEX exam_attempt_workspace_objects_claimed_cleanup_idx
    ON exam_attempt_workspace_objects (claimed_at, id)
    WHERE storage_origin = 'attempt' AND state = 'claimed';

CREATE TABLE exam_attempt_workspace_entries (
    id varchar(26) PRIMARY KEY,
    workspace_id varchar(26) NOT NULL,
    admission_revision_id varchar(26) NOT NULL,
    source_starter_entry_id varchar(26),
    kind varchar(16) NOT NULL CHECK (kind IN ('file', 'directory')),
    path text NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 1024),
    current_object_id varchar(26),
    -- The author of the entry's last change; both are null for an entry
    -- seeded from the Starter Workspace and never changed since.
    last_author_kind varchar(16) CHECK (last_author_kind IN ('candidate', 'environment', 'assistant')),
    last_author_ref varchar(96) CHECK (octet_length(last_author_ref) BETWEEN 1 AND 96),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    UNIQUE (workspace_id, source_starter_entry_id),
    UNIQUE (workspace_id, id),
    CONSTRAINT exam_attempt_workspace_entries_last_author_check CHECK (
        (last_author_kind IS NULL) = (last_author_ref IS NULL)
    ),
    CONSTRAINT exam_attempt_workspace_entries_workspace_fkey
        FOREIGN KEY (workspace_id, admission_revision_id)
        REFERENCES exam_attempt_workspaces(id, admission_revision_id),
    CONSTRAINT exam_attempt_workspace_entries_source_fkey
        FOREIGN KEY (admission_revision_id, source_starter_entry_id)
        REFERENCES exam_revision_starter_workspace_entries(exam_revision_id, entry_id),
    CONSTRAINT exam_attempt_workspace_entries_workspace_object_fkey
        FOREIGN KEY (workspace_id, current_object_id)
        REFERENCES exam_attempt_workspace_objects(workspace_id, id),
    CONSTRAINT exam_attempt_workspace_entries_content_check CHECK (
        (kind = 'file' AND current_object_id IS NOT NULL) OR
        (kind = 'directory' AND current_object_id IS NULL)
    ),
    CONSTRAINT exam_attempt_workspace_entries_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX exam_attempt_workspace_entries_path_key
    ON exam_attempt_workspace_entries (workspace_id, path);
-- Object reclaim and cleanup ask whether any entry still points at an object;
-- without this they scan every entry of every Workspace.
CREATE INDEX exam_attempt_workspace_entries_current_object_idx
    ON exam_attempt_workspace_entries (current_object_id)
    WHERE current_object_id IS NOT NULL;

CREATE TABLE exam_attempt_workspace_journal (
    workspace_id varchar(26) NOT NULL REFERENCES exam_attempt_workspaces(id),
    cursor bigint NOT NULL CHECK (cursor > 0),
    entry_id varchar(26) NOT NULL,
    entry_kind varchar(16) NOT NULL CHECK (entry_kind IN ('file', 'directory')),
    operation varchar(24) NOT NULL CHECK (operation IN ('create_file', 'create_directory', 'replace_file', 'move_entry', 'delete_entry')),
    old_path text,
    new_path text,
    content_version varchar(26),
    mutation_key_digest bytea NOT NULL CHECK (octet_length(mutation_key_digest) = 32),
    changed_at timestamptz NOT NULL,
    recursive boolean NOT NULL DEFAULT false,
    -- Who made the change: the kind of author and a reference within it (the
    -- candidate's Attempt Connection, or the environment incarnation and the
    -- writing process's tag).
    author_kind varchar(16) NOT NULL CHECK (author_kind IN ('candidate', 'environment', 'assistant')),
    author_ref varchar(96) NOT NULL CHECK (octet_length(author_ref) BETWEEN 1 AND 96),
    CONSTRAINT exam_attempt_workspace_journal_recursive_check CHECK (
        NOT recursive OR (operation = 'delete_entry' AND entry_kind = 'directory')
    ),
    PRIMARY KEY (workspace_id, cursor),
    CONSTRAINT exam_attempt_workspace_journal_path_check CHECK (
        (old_path IS NULL OR octet_length(old_path) BETWEEN 1 AND 1024) AND
        (new_path IS NULL OR octet_length(new_path) BETWEEN 1 AND 1024)
    )
);

CREATE INDEX exam_attempt_workspace_journal_entry_cursor_idx
    ON exam_attempt_workspace_journal (workspace_id, entry_id, cursor DESC);

CREATE TABLE exam_attempt_participations (
    id varchar(26) PRIMARY KEY,
    exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
    session_id varchar(26) NOT NULL REFERENCES sessions(id),
    state varchar(16) NOT NULL CHECK (state IN ('active', 'ended')),
    generation bigint NOT NULL CHECK (generation > 0),
    renewal_sequence bigint NOT NULL DEFAULT 0 CHECK (renewal_sequence >= 0),
    continuity_credential_hash char(64) NOT NULL UNIQUE
        CHECK (continuity_credential_hash ~ '^[0-9a-f]{64}$'),
    started_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    lease_expires_at timestamptz NOT NULL,
    ended_at timestamptz,
    end_reason varchar(24) CHECK (end_reason IN (
        'interrupted', 'lease_expired', 'policy_suspended', 'kicked', 'submitted', 'manager_ended', 'sitting_closed'
    )),
    UNIQUE (exam_attempt_id, generation),
    UNIQUE (id, exam_attempt_id),
    UNIQUE (id, exam_attempt_id, generation),
    CONSTRAINT exam_attempt_participations_time_check CHECK (
        updated_at >= started_at AND lease_expires_at > started_at AND
        (renewal_sequence <> 0 OR lease_expires_at = started_at + INTERVAL '20 seconds')
    ),
    CONSTRAINT exam_attempt_participations_lifecycle_check CHECK (
        (state = 'active' AND ended_at IS NULL AND end_reason IS NULL) OR
        (state = 'ended' AND ended_at BETWEEN started_at AND updated_at AND end_reason IS NOT NULL)
    )
);

CREATE UNIQUE INDEX exam_attempt_participations_one_active_key
    ON exam_attempt_participations (exam_attempt_id) WHERE state = 'active';
CREATE INDEX exam_attempt_participations_expiry_idx
    ON exam_attempt_participations (lease_expires_at, id)
    WHERE state = 'active';
CREATE INDEX exam_attempt_participations_session_active_idx
    ON exam_attempt_participations (session_id, exam_attempt_id)
    WHERE state = 'active';

CREATE TABLE exam_attempt_connections (
    id varchar(26) PRIMARY KEY,
    exam_attempt_id varchar(26) NOT NULL,
    participation_id varchar(26) NOT NULL,
    session_id varchar(26) NOT NULL REFERENCES sessions(id),
    state varchar(16) NOT NULL CHECK (state IN ('open', 'closed')),
    opened_at timestamptz NOT NULL,
    closed_at timestamptz,
    close_reason varchar(24) CHECK (close_reason IN (
        'transport_closed', 'interrupted', 'lease_expired', 'policy_suspended', 'kicked', 'submitted', 'manager_ended', 'sitting_closed'
    )),
    UNIQUE (id, exam_attempt_id, participation_id),
    CONSTRAINT exam_attempt_connections_participation_fkey
        FOREIGN KEY (participation_id, exam_attempt_id)
        REFERENCES exam_attempt_participations(id, exam_attempt_id),
    CONSTRAINT exam_attempt_connections_lifecycle_check CHECK (
        (state = 'open' AND closed_at IS NULL AND close_reason IS NULL) OR
        (state = 'closed' AND closed_at >= opened_at AND close_reason IS NOT NULL)
    )
);

CREATE UNIQUE INDEX exam_attempt_connections_one_open_attempt_key
    ON exam_attempt_connections (exam_attempt_id) WHERE state = 'open';
CREATE UNIQUE INDEX exam_attempt_connections_one_open_participation_key
    ON exam_attempt_connections (participation_id) WHERE state = 'open';
CREATE INDEX exam_attempt_connections_attempt_opened_id_idx
    ON exam_attempt_connections (exam_attempt_id, opened_at DESC, id DESC);

-- Browser Activity is a privacy-minimized, Attempt-owned record family. A
-- UUIDv4 source is generated by the privileged Desktop collector but gains no
-- authority from its identifier; every append is fenced by Participation,
-- Session, Connection, generation, and continuity credential.
CREATE TABLE browser_activity_sources (
 upload_expires_at timestamptz,
 upload_expired boolean NOT NULL DEFAULT false,
 settlement_pending boolean NOT NULL DEFAULT false,
 settlement_incomplete boolean NOT NULL DEFAULT false,
    id uuid PRIMARY KEY,
    exam_id varchar(26) NOT NULL,
    exam_sitting_id varchar(26) NOT NULL,
    exam_attempt_id varchar(26) NOT NULL,
    participation_id varchar(26) NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    session_id varchar(26) NOT NULL REFERENCES sessions(id),
    connection_id varchar(26) NOT NULL,
    candidate_user_id varchar(26) NOT NULL REFERENCES users(id),
    registration_id varchar(26) NOT NULL REFERENCES desktop_registrations(id),
    key_thumbprint text NOT NULL,
    policy_revision_id varchar(26) NOT NULL REFERENCES exam_revisions(id),
    policy_digest varchar(71) NOT NULL CHECK(policy_digest ~ '^sha256:[0-9a-f]{64}$'),
    start_ordinal integer NOT NULL CHECK(start_ordinal BETWEEN 1 AND 49),
    UNIQUE(participation_id,start_ordinal),
    start_transition varchar(24) NOT NULL CHECK(start_transition IN ('initial','policy_correction','runtime_reset')),
    start_digest varchar(71) NOT NULL CHECK(start_digest ~ '^sha256:[0-9a-f]{64}$'),
    start_canonical bytea NOT NULL CHECK(octet_length(start_canonical)<=8192),
    refusal_canonical bytea CHECK(octet_length(refusal_canonical)<=2048),
    closure_canonical bytea CHECK(octet_length(closure_canonical)<=2048),
    allocated_through_sequence bigint NOT NULL DEFAULT 0 CHECK(allocated_through_sequence BETWEEN 0 AND 50000),
    terminal_missing_through_sequence bigint NOT NULL DEFAULT 0 CHECK(terminal_missing_through_sequence BETWEEN 0 AND allocated_through_sequence),
    settled_through_sequence bigint NOT NULL DEFAULT 0 CHECK(settled_through_sequence BETWEEN 0 AND allocated_through_sequence),
    declaration_revision bigint NOT NULL DEFAULT 0 CHECK(declaration_revision BETWEEN 0 AND 9007199254740991),
    summary_canonical bytea CHECK(octet_length(summary_canonical)<=2048),
    summary_received_at timestamptz,
    summary_final boolean NOT NULL DEFAULT false,
    reserved_bytes bigint NOT NULL CHECK(reserved_bytes>0 AND reserved_bytes<=2097152),
    predecessor_id uuid REFERENCES browser_activity_sources(id),
    reset_reason varchar(24) CHECK (reset_reason IN ('coordinator_restarted','spool_unavailable','source_corrupt')),
    state varchar(12) NOT NULL CHECK (state IN ('current','closed','gapped')),
    highest_contiguous bigint NOT NULL DEFAULT 0 CHECK (highest_contiguous >= 0),
    highest_seen bigint NOT NULL DEFAULT 0 CHECK (highest_seen >= highest_contiguous),
    started_at timestamptz NOT NULL,
    ended_at timestamptz,
    UNIQUE (id, exam_attempt_id, participation_id),
    CONSTRAINT browser_activity_sources_attempt_fkey
        FOREIGN KEY (exam_attempt_id, exam_id, exam_sitting_id)
        REFERENCES exam_attempts(id, exam_id, exam_sitting_id),
    CONSTRAINT browser_activity_sources_participation_fkey
        FOREIGN KEY (participation_id, exam_attempt_id)
        REFERENCES exam_attempt_participations(id, exam_attempt_id),
    CONSTRAINT browser_activity_sources_connection_fkey
        FOREIGN KEY (connection_id, exam_attempt_id, participation_id)
        REFERENCES exam_attempt_connections(id, exam_attempt_id, participation_id),
    CONSTRAINT browser_activity_sources_reset_check CHECK (
        (start_transition='initial' AND predecessor_id IS NULL AND reset_reason IS NULL) OR
        (start_transition='policy_correction' AND predecessor_id IS NOT NULL AND reset_reason IS NULL AND predecessor_id<>id) OR
        (start_transition='runtime_reset' AND predecessor_id IS NOT NULL AND reset_reason IS NOT NULL AND predecessor_id<>id)
    ),
    CONSTRAINT browser_activity_sources_lifecycle_check CHECK (
        (state='current' AND ended_at IS NULL) OR
        (state IN ('closed','gapped') AND ended_at >= started_at)
    )
);

CREATE UNIQUE INDEX browser_activity_sources_one_current_participation_key
    ON browser_activity_sources (participation_id) WHERE state='current';
CREATE INDEX browser_activity_sources_attempt_started_id_idx
    ON browser_activity_sources (exam_attempt_id, started_at, id);

CREATE TABLE browser_delivery_declarations (
 source_session_id uuid NOT NULL REFERENCES browser_activity_sources(id),
 declaration_id varchar(128) NOT NULL,
 kind varchar(8) NOT NULL CHECK(kind IN ('gaps','final')),
 canonical bytea NOT NULL CHECK(octet_length(canonical)<=16384),
 PRIMARY KEY(source_session_id,declaration_id)
);

CREATE TABLE browser_activity_events (
    source_session_id uuid NOT NULL REFERENCES browser_activity_sources(id),
    sequence bigint NOT NULL CHECK (sequence > 0),
    exam_id varchar(26) NOT NULL,
    exam_sitting_id varchar(26) NOT NULL,
    exam_attempt_id varchar(26) NOT NULL,
    participation_id varchar(26) NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    policy_revision_id varchar(26) NOT NULL,
    kind varchar(40) NOT NULL CHECK (kind IN (
        'browser_opened','browser_closed','top_level_navigation','top_level_redirect','blocked_top_level_navigation'
    )),
    record_canonical bytea NOT NULL CHECK(octet_length(record_canonical)<=262144),
    receipt_canonical bytea NOT NULL CHECK(octet_length(receipt_canonical)<=512),
    metadata_canonical bytea NOT NULL CHECK(octet_length(metadata_canonical)<=256),
    interpretation_state smallint NOT NULL DEFAULT 0 CHECK(interpretation_state BETWEEN 0 AND 2),
    redirect_from_sequence bigint CHECK(redirect_from_sequence>0 AND redirect_from_sequence<sequence),
    counted_bytes integer NOT NULL CHECK(counted_bytes BETWEEN 1 AND 262912),
    client_occurred_at timestamptz NOT NULL,
    location_scheme varchar(32),
    location_host text,
    location_port varchar(5),
    location_path text,
    matched_rule_id varchar(64),
    block_reason varchar(32) CHECK (block_reason IN (
        'scheme_not_allowed','origin_not_allowed','path_not_allowed','redirect_not_allowed','invalid_url'
    )),
    event_fingerprint varchar(71) NOT NULL CHECK (event_fingerprint ~ '^sha256:[0-9a-f]{64}$'),
    received_at timestamptz NOT NULL,
    PRIMARY KEY (source_session_id, sequence),
    CONSTRAINT browser_activity_events_revision_fkey
        FOREIGN KEY (exam_id, policy_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT browser_activity_events_source_fkey
        FOREIGN KEY (source_session_id, exam_attempt_id, participation_id)
        REFERENCES browser_activity_sources(id, exam_attempt_id, participation_id),
    CONSTRAINT browser_activity_events_location_check CHECK (
        (kind IN ('browser_opened','browser_closed') AND location_scheme IS NULL AND location_host IS NULL AND
            location_port IS NULL AND location_path IS NULL AND matched_rule_id IS NULL AND block_reason IS NULL) OR
        (kind IN ('top_level_navigation','top_level_redirect') AND location_scheme IN ('https','http') AND location_host IS NOT NULL AND
            location_path IS NOT NULL AND matched_rule_id IS NOT NULL AND block_reason IS NULL) OR
        (kind='blocked_top_level_navigation' AND (
            (block_reason='invalid_url' AND location_scheme='' AND location_host='' AND location_port IS NULL AND
                location_path='' AND matched_rule_id IS NULL) OR
            (block_reason='scheme_not_allowed' AND location_scheme ~ '^[a-z][a-z0-9+.-]{0,31}$' AND
                location_scheme<>'https' AND matched_rule_id IS NULL AND (
                    (location_scheme='http' AND location_host IS NOT NULL AND location_host<>'' AND
                        location_path IS NOT NULL AND location_path<>'') OR
                    (location_scheme<>'http' AND location_host='' AND location_port IS NULL AND location_path='')
                )) OR
            (block_reason IN ('origin_not_allowed','path_not_allowed','redirect_not_allowed') AND
                location_scheme='https' AND location_host IS NOT NULL AND location_host<>'' AND
                location_path IS NOT NULL AND location_path<>'')
        ))
    )
);

CREATE INDEX browser_activity_events_attempt_received_identity_idx
    ON browser_activity_events (exam_attempt_id, received_at, source_session_id, sequence);

CREATE FUNCTION guard_exam_attempt_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.exam_id IS DISTINCT FROM OLD.exam_id OR
       NEW.exam_sitting_id IS DISTINCT FROM OLD.exam_sitting_id OR
       NEW.candidate_user_id IS DISTINCT FROM OLD.candidate_user_id OR
       NEW.admission_revision_id IS DISTINCT FROM OLD.admission_revision_id OR
       NEW.created_at IS DISTINCT FROM OLD.created_at OR OLD.state = 'submitted' THEN
        RAISE EXCEPTION 'Exam Attempt immutable identity or terminal state changed' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_attempts_guard
    BEFORE UPDATE ON exam_attempts FOR EACH ROW EXECUTE FUNCTION guard_exam_attempt_mutation();

CREATE FUNCTION guard_exam_attempt_workspace_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.exam_attempt_id IS DISTINCT FROM OLD.exam_attempt_id OR
       NEW.admission_revision_id IS DISTINCT FROM OLD.admission_revision_id OR
       NEW.created_at IS DISTINCT FROM OLD.created_at OR NEW.cursor < OLD.cursor THEN
        RAISE EXCEPTION 'Exam Attempt Workspace immutable identity or cursor regressed' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_attempt_workspaces_guard
    BEFORE UPDATE ON exam_attempt_workspaces FOR EACH ROW EXECUTE FUNCTION guard_exam_attempt_workspace_mutation();

CREATE FUNCTION guard_exam_attempt_workspace_entry_object() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    object_origin varchar(16);
    object_revision_id varchar(26);
    object_source_entry_id varchar(26);
BEGIN
    IF NEW.current_object_id IS NULL THEN
        RETURN NEW;
    END IF;
    SELECT storage_origin, admission_revision_id, source_starter_entry_id
      INTO object_origin, object_revision_id, object_source_entry_id
      FROM exam_attempt_workspace_objects
     WHERE workspace_id = NEW.workspace_id AND id = NEW.current_object_id;
    IF object_origin IS NULL OR
       (object_origin = 'starter' AND (object_revision_id IS DISTINCT FROM NEW.admission_revision_id OR
        object_source_entry_id IS DISTINCT FROM NEW.source_starter_entry_id)) THEN
        RAISE EXCEPTION 'Exam Attempt Workspace object provenance does not match Entry'
            USING ERRCODE = '23503', CONSTRAINT = 'exam_attempt_workspace_entries_object_provenance';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_attempt_workspace_entries_object_provenance
    BEFORE INSERT OR UPDATE OF current_object_id, admission_revision_id, source_starter_entry_id
    ON exam_attempt_workspace_entries FOR EACH ROW
    EXECUTE FUNCTION guard_exam_attempt_workspace_entry_object();

CREATE FUNCTION reject_exam_attempt_workspace_object_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.workspace_id IS DISTINCT FROM OLD.workspace_id OR
       NEW.admission_revision_id IS DISTINCT FROM OLD.admission_revision_id OR
       NEW.source_starter_entry_id IS DISTINCT FROM OLD.source_starter_entry_id OR
       NEW.storage_origin IS DISTINCT FROM OLD.storage_origin OR
       NEW.starter_object_id IS DISTINCT FROM OLD.starter_object_id OR
       NEW.created_at IS DISTINCT FROM OLD.created_at OR NEW.updated_at < OLD.updated_at OR
       (OLD.content_version IS NOT NULL AND (NEW.content_version IS DISTINCT FROM OLD.content_version OR
        NEW.media_type IS DISTINCT FROM OLD.media_type OR NEW.size_bytes IS DISTINCT FROM OLD.size_bytes OR
        NEW.sha256 IS DISTINCT FROM OLD.sha256)) THEN
        RAISE EXCEPTION 'Exam Attempt Workspace object identity or content changed' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_attempt_workspace_objects_immutable
    BEFORE UPDATE ON exam_attempt_workspace_objects FOR EACH ROW
    EXECUTE FUNCTION reject_exam_attempt_workspace_object_update();

CREATE FUNCTION guard_attempt_participation_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.exam_attempt_id IS DISTINCT FROM OLD.exam_attempt_id OR
       NEW.session_id IS DISTINCT FROM OLD.session_id OR NEW.generation IS DISTINCT FROM OLD.generation OR
       NEW.continuity_credential_hash IS DISTINCT FROM OLD.continuity_credential_hash OR
       NEW.started_at IS DISTINCT FROM OLD.started_at OR OLD.state = 'ended' OR
       NEW.renewal_sequence < OLD.renewal_sequence OR NEW.updated_at < OLD.updated_at OR
       NEW.lease_expires_at < OLD.lease_expires_at THEN
        RAISE EXCEPTION 'Attempt Participation identity, terminal state, or fence regressed' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_attempt_participations_guard
    BEFORE UPDATE ON exam_attempt_participations FOR EACH ROW
    EXECUTE FUNCTION guard_attempt_participation_mutation();

-- attempt_participation_event_data is the identifier-only document of the
-- Participation events: model's examAttemptParticipationData.
CREATE FUNCTION attempt_participation_event_data(participation exam_attempt_participations) RETURNS jsonb
LANGUAGE sql STABLE AS $$
    SELECT jsonb_build_object('attempt_id', a.id, 'participation_id', participation.id,
        'generation', participation.generation, 'sitting_id', a.exam_sitting_id, 'exam_id', a.exam_id,
        'exam_revision_id', a.admission_revision_id)
      FROM exam_attempts a
     WHERE a.id = participation.exam_attempt_id
$$;

-- A Participation generation becomes active only by being inserted, at
-- admission, including the admission that follows a re-allow.
CREATE FUNCTION start_attempt_participation_generation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM enqueue_domain_event('exam.attempt.participation.started', attempt_participation_event_data(NEW),
        NEW.started_at);
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_attempt_participations_started
    AFTER INSERT ON exam_attempt_participations FOR EACH ROW
    EXECUTE FUNCTION start_attempt_participation_generation();

-- Every path that ends a Participation generation (lease expiry, Kick, policy
-- suspension, Session revocation, Submission, manager end, automatic seal)
-- records the exam.attempt.participation.ended event in the same
-- transaction. One trigger covers them all, so paths added later are covered
-- too.
CREATE FUNCTION end_attempt_participation_generation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.state = 'active' AND NEW.state = 'ended' THEN
        PERFORM enqueue_domain_event('exam.attempt.participation.ended',
            attempt_participation_event_data(NEW) || jsonb_build_object('reason', NEW.end_reason), NEW.ended_at);
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_attempt_participations_ended
    AFTER UPDATE OF state ON exam_attempt_participations FOR EACH ROW
    EXECUTE FUNCTION end_attempt_participation_generation();

CREATE FUNCTION guard_attempt_connection_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.exam_attempt_id IS DISTINCT FROM OLD.exam_attempt_id OR
       NEW.participation_id IS DISTINCT FROM OLD.participation_id OR NEW.session_id IS DISTINCT FROM OLD.session_id OR
       NEW.opened_at IS DISTINCT FROM OLD.opened_at OR OLD.state = 'closed' THEN
        RAISE EXCEPTION 'Attempt Connection immutable identity or terminal state changed' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_attempt_connections_guard
    BEFORE UPDATE ON exam_attempt_connections FOR EACH ROW
    EXECUTE FUNCTION guard_attempt_connection_mutation();

-- Revoking the Desktop Session bound by the current Participation is itself a
-- lifecycle fence. Keeping this as a database trigger makes every Session
-- invalidation path (logout, expiry enforcement, account security, key
-- revocation, and administrator revocation) atomic with releasing the active
-- Attempt account lock.
CREATE FUNCTION fence_active_attempt_on_session_revocation() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    fence_at timestamptz;
    fenced_attempt_id varchar(26);
    fenced_participation_id varchar(26);
    fenced_generation bigint;
    fenced_attempt_revision bigint;
BEGIN
    IF OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL THEN
        fence_at := NEW.revoked_at;

		SELECT a.id,p.id,p.generation,a.revision,GREATEST(fence_at,p.started_at,a.updated_at)
		  INTO fenced_attempt_id,fenced_participation_id,fenced_generation,fenced_attempt_revision,fence_at
		  FROM exam_attempt_participations p
		  JOIN exam_attempts a ON a.id=p.exam_attempt_id
		 WHERE p.session_id=NEW.id AND p.state='active' AND a.state='active'
		 FOR UPDATE OF a,p;

		IF fenced_attempt_id IS NULL THEN
			RETURN NEW;
		END IF;

        UPDATE exam_attempt_connections c
           SET state='closed', closed_at=GREATEST(fence_at,c.opened_at), close_reason='policy_suspended'
		 WHERE c.participation_id=fenced_participation_id
		   AND c.exam_attempt_id=fenced_attempt_id AND c.state='open';

        UPDATE exam_attempt_participations p
           SET state='ended', updated_at=GREATEST(fence_at,p.updated_at),
               ended_at=GREATEST(fence_at,p.started_at), end_reason='policy_suspended'
		 WHERE p.id=fenced_participation_id AND p.state='active';

        UPDATE exam_attempts a
           SET state='suspended', updated_at=GREATEST(fence_at,a.updated_at), revision=a.revision+1
		 WHERE a.id=fenced_attempt_id AND a.state='active' AND a.revision=fenced_attempt_revision
		 RETURNING revision INTO fenced_attempt_revision;

		INSERT INTO integrity_flags (id,exam_attempt_id,generation,policy_kind,state,created_at)
		VALUES (NEW.id,fenced_attempt_id,fenced_generation,'connection_loss','open',fence_at);

		INSERT INTO integrity_evidence (
			id,exam_attempt_id,participation_id,integrity_flag_id,generation,policy_kind,observed_at,recorded_at
		) VALUES (
			NEW.id,fenced_attempt_id,fenced_participation_id,NEW.id,fenced_generation,'connection_loss',fence_at,fence_at
		);

		INSERT INTO exam_attempt_suspensions (
			id,exam_attempt_id,participation_id,integrity_flag_id,generation,suspension_attempt_revision,
			state,source,candidate_reason,started_at
		) VALUES (
			fenced_participation_id,fenced_attempt_id,fenced_participation_id,NEW.id,fenced_generation,
			fenced_attempt_revision,'active','policy','secure_connectivity_lost',fence_at
		);
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER sessions_fence_active_attempt
    AFTER UPDATE OF revoked_at ON sessions FOR EACH ROW
    EXECUTE FUNCTION fence_active_attempt_on_session_revocation();

-- Integrity records are append-preserving facts. A Suspension is the one
-- mutable enforcement episode: only its active-to-closed re-allow transition
-- may add the manager actor and private reason. policy_kind is a core policy
-- or a capability's "<plugin-id>.<kind>"; a capability's evidence is its own
-- bounded detail object, which the core stores but does not read.
CREATE TABLE integrity_flags (
    id varchar(26) PRIMARY KEY,
    exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
    generation bigint NOT NULL CHECK (generation > 0),
    policy_kind varchar(97) NOT NULL CHECK (
        policy_kind IN ('connection_loss', 'focus_loss', 'browser_navigation') OR
        policy_kind ~ '^[a-z][a-z0-9.-]{0,63}\.[a-z][a-z0-9_]{0,31}$'
    ),
    native_rule_id varchar(128) CHECK (
        native_rule_id ~ '^[a-z][a-z0-9_]{0,63}(\.[a-z][a-z0-9_]{0,63})*$'
    ),
    state varchar(16) NOT NULL CHECK (state = 'open'),
    created_at timestamptz NOT NULL,

    UNIQUE (id, exam_attempt_id, generation),
    CONSTRAINT integrity_flags_native_rule_check CHECK (
        (policy_kind LIKE 'native.%') = (native_rule_id IS NOT NULL)
    )
);

CREATE TABLE integrity_evidence (
    id varchar(26) PRIMARY KEY,
    exam_attempt_id varchar(26) NOT NULL,
    participation_id varchar(26) NOT NULL,
    integrity_flag_id varchar(26) NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    policy_kind varchar(97) NOT NULL CHECK (
        policy_kind IN ('connection_loss', 'focus_loss', 'browser_navigation') OR
        policy_kind ~ '^[a-z][a-z0-9.-]{0,63}\.[a-z][a-z0-9_]{0,31}$'
    ),
    focus_loss_signal_id varchar(26),
    sequence bigint,
    duration_milliseconds bigint,
    source varchar(32),
    missing_before bigint,
    observed_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL,
    CONSTRAINT integrity_evidence_participation_fkey
        FOREIGN KEY (participation_id, exam_attempt_id, generation)
        REFERENCES exam_attempt_participations(id, exam_attempt_id, generation),
    CONSTRAINT integrity_evidence_flag_fkey
        FOREIGN KEY (integrity_flag_id, exam_attempt_id, generation)
        REFERENCES integrity_flags(id, exam_attempt_id, generation),
    CONSTRAINT integrity_evidence_time_check CHECK (recorded_at >= observed_at),
    CONSTRAINT integrity_evidence_kind_check CHECK (
        (policy_kind = 'connection_loss' AND focus_loss_signal_id IS NULL AND sequence IS NULL AND
         duration_milliseconds IS NULL AND source IS NULL AND missing_before IS NULL) OR
        (policy_kind = 'focus_loss' AND focus_loss_signal_id IS NOT NULL AND sequence > 0 AND
         duration_milliseconds BETWEEN 1 AND 86400000 AND
         (source IS NULL OR source IN ('window_blur', 'document_hidden', 'application_backgrounded', 'fullscreen_exited')) AND
         missing_before >= 0) OR
        (policy_kind = 'browser_navigation' AND browser_detail_canonical IS NOT NULL AND focus_loss_signal_id IS NULL AND sequence IS NULL AND duration_milliseconds IS NULL AND source IS NULL AND missing_before IS NULL) OR
        (policy_kind NOT IN ('connection_loss', 'focus_loss', 'browser_navigation') AND detail IS NOT NULL AND
         browser_detail_canonical IS NULL AND focus_loss_signal_id IS NULL AND sequence IS NULL AND
         duration_milliseconds IS NULL AND source IS NULL AND missing_before IS NULL)
    ),
    CONSTRAINT integrity_evidence_detail_check CHECK (
        detail IS NULL OR
        (policy_kind NOT IN ('connection_loss', 'focus_loss', 'browser_navigation') AND
         jsonb_typeof(detail) = 'object' AND octet_length(detail::text) <= 65536)
    ),
    browser_detail_canonical bytea CHECK(browser_detail_canonical IS NULL OR octet_length(browser_detail_canonical) BETWEEN 1 AND 262656),
    detail jsonb
);

CREATE UNIQUE INDEX integrity_flags_legacy_group_idx ON integrity_flags(exam_attempt_id,generation,policy_kind) WHERE policy_kind IN ('connection_loss', 'focus_loss');
CREATE UNIQUE INDEX integrity_flags_native_rule_idx ON integrity_flags(exam_attempt_id,generation,native_rule_id) WHERE native_rule_id IS NOT NULL;
CREATE UNIQUE INDEX integrity_evidence_legacy_sequence_idx ON integrity_evidence(exam_attempt_id,generation,policy_kind,sequence) WHERE policy_kind IN ('connection_loss', 'focus_loss');

-- One bounded mutable evaluator exists per Participation generation. It keeps
-- only the latest accepted outcome needed for natural sequence replay, bounded
-- aggregate diagnostics/overflow, and the current consumed-window state.
CREATE TABLE exam_attempt_focus_loss_evaluations (
    exam_attempt_id varchar(26) NOT NULL,
    participation_id varchar(26) NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    accepted_sequence bigint NOT NULL DEFAULT 0 CHECK (accepted_sequence >= 0),
    last_signal_id varchar(26),
    last_connection_id varchar(26),
    last_duration_milliseconds bigint,
    last_source varchar(32),
    last_received_at timestamptz,
    last_collection_enabled boolean NOT NULL DEFAULT false,
    last_qualified boolean NOT NULL DEFAULT false,
    last_missing_before bigint NOT NULL DEFAULT 0 CHECK (last_missing_before >= 0),
    unresolved_missing_count bigint NOT NULL DEFAULT 0 CHECK (unresolved_missing_count >= 0),
    last_window_incident_count integer NOT NULL DEFAULT 0 CHECK (last_window_incident_count BETWEEN 0 AND 99),
    last_threshold_crossed boolean NOT NULL DEFAULT false,
    last_policy_outcome varchar(32),
    retained_evidence_count integer NOT NULL DEFAULT 0 CHECK (retained_evidence_count BETWEEN 0 AND 100),
    overflow_count bigint NOT NULL DEFAULT 0 CHECK (overflow_count >= 0),
    overflow_first_received_at timestamptz,
    overflow_last_received_at timestamptz,
    overflow_maximum_duration_milliseconds bigint,
    diagnostic_count bigint NOT NULL DEFAULT 0 CHECK (diagnostic_count >= 0),
    integrity_flag_id varchar(26),
    warning_created boolean NOT NULL DEFAULT false,
    last_flag_returned boolean NOT NULL DEFAULT false,
    last_flag_created boolean NOT NULL DEFAULT false,
    last_warning_created boolean NOT NULL DEFAULT false,
    last_manager_notification_required boolean NOT NULL DEFAULT false,
    last_connection_closed boolean NOT NULL DEFAULT false,
    last_suspension_id varchar(26),
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (exam_attempt_id, generation),
    UNIQUE (participation_id, exam_attempt_id),
    UNIQUE (last_signal_id),
    CONSTRAINT exam_attempt_focus_loss_evaluations_participation_fkey
        FOREIGN KEY (participation_id, exam_attempt_id, generation)
        REFERENCES exam_attempt_participations(id, exam_attempt_id, generation),
    CONSTRAINT exam_attempt_focus_loss_evaluations_connection_fkey
        FOREIGN KEY (last_connection_id, exam_attempt_id, participation_id)
        REFERENCES exam_attempt_connections(id, exam_attempt_id, participation_id),
    CONSTRAINT exam_attempt_focus_loss_evaluations_flag_fkey
        FOREIGN KEY (integrity_flag_id, exam_attempt_id, generation)
        REFERENCES integrity_flags(id, exam_attempt_id, generation),
    CONSTRAINT exam_attempt_focus_loss_evaluations_last_claim_check CHECK (
        (accepted_sequence = 0 AND last_signal_id IS NULL AND last_connection_id IS NULL AND last_duration_milliseconds IS NULL AND
         last_source IS NULL AND last_received_at IS NULL AND last_policy_outcome IS NULL) OR
        (accepted_sequence > 0 AND last_signal_id IS NOT NULL AND last_connection_id IS NOT NULL AND last_duration_milliseconds BETWEEN 1 AND 86400000 AND
         (last_source IS NULL OR last_source IN ('window_blur', 'document_hidden', 'application_backgrounded', 'fullscreen_exited')) AND
         last_received_at IS NOT NULL AND
         ((last_collection_enabled AND last_threshold_crossed AND last_policy_outcome IN ('flag', 'flag_and_warn', 'flag_and_suspend')) OR
          (last_collection_enabled AND NOT last_threshold_crossed AND last_policy_outcome IS NULL) OR
          (NOT last_collection_enabled AND last_policy_outcome IS NULL)))
    ),
    CONSTRAINT exam_attempt_focus_loss_evaluations_overflow_check CHECK (
        (overflow_count = 0 AND overflow_first_received_at IS NULL AND overflow_last_received_at IS NULL AND
         overflow_maximum_duration_milliseconds IS NULL) OR
        (overflow_count > 0 AND retained_evidence_count = 100 AND overflow_first_received_at IS NOT NULL AND
         overflow_last_received_at >= overflow_first_received_at AND overflow_maximum_duration_milliseconds BETWEEN 1 AND 86400000)
    )
);

-- Pending qualifiers are internal evaluator state, capped by the policy's
-- maximum threshold minus one. They become evidence only when a threshold
-- consumes the bucket, so unconsumed observations are never presented as facts.
CREATE TABLE exam_attempt_focus_loss_pending (
    exam_attempt_id varchar(26) NOT NULL,
    participation_id varchar(26) NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    sequence bigint NOT NULL CHECK (sequence > 0),
    signal_id varchar(26) NOT NULL UNIQUE,
    evidence_id varchar(26) NOT NULL UNIQUE,
    duration_milliseconds bigint NOT NULL CHECK (duration_milliseconds BETWEEN 1 AND 86400000),
    source varchar(32) CHECK (source IS NULL OR source IN ('window_blur', 'document_hidden', 'application_backgrounded', 'fullscreen_exited')),
    missing_before bigint NOT NULL CHECK (missing_before >= 0),
    received_at timestamptz NOT NULL,
    PRIMARY KEY (exam_attempt_id, generation, sequence),
    CONSTRAINT exam_attempt_focus_loss_pending_evaluation_fkey
        FOREIGN KEY (exam_attempt_id, generation)
        REFERENCES exam_attempt_focus_loss_evaluations(exam_attempt_id, generation) ON DELETE CASCADE,
    CONSTRAINT exam_attempt_focus_loss_pending_participation_fkey
        FOREIGN KEY (participation_id, exam_attempt_id, generation)
        REFERENCES exam_attempt_participations(id, exam_attempt_id, generation)
);

-- A policy episode links its one Integrity Flag. A manual episode (an Exam
-- Manager's kick) links no Flag and retains its actor and private reason in
-- the dedicated suspension columns; private_reason remains the re-allow
-- reason for both sources.
CREATE TABLE exam_attempt_suspensions (
    id varchar(26) PRIMARY KEY,
    exam_attempt_id varchar(26) NOT NULL,
    participation_id varchar(26) NOT NULL,
    integrity_flag_id varchar(26) UNIQUE,
    generation bigint NOT NULL CHECK (generation > 0),
    suspension_attempt_revision bigint NOT NULL CHECK (suspension_attempt_revision > 1),
    state varchar(16) NOT NULL CHECK (state IN ('active', 'closed')),
    source varchar(16) NOT NULL CHECK (source IN ('policy', 'manual')),
    candidate_reason varchar(64) NOT NULL CHECK (candidate_reason IN ('secure_connectivity_lost', 'focus_policy_review_required', 'native_policy_review_required', 'manager_suspended')),
    started_at timestamptz NOT NULL,
    ended_at timestamptz,
    reallowed_by_user_id varchar(26) REFERENCES users(id),
    private_reason text,
    suspended_by_user_id varchar(26) REFERENCES users(id),
    suspension_private_reason text,
    UNIQUE (id, exam_attempt_id, participation_id, generation),
    CONSTRAINT exam_attempt_suspensions_provenance_check CHECK (
        (source = 'policy' AND integrity_flag_id IS NOT NULL AND suspended_by_user_id IS NULL AND
         suspension_private_reason IS NULL AND candidate_reason IN ('secure_connectivity_lost', 'focus_policy_review_required', 'native_policy_review_required')) OR
        (source = 'manual' AND integrity_flag_id IS NULL AND suspended_by_user_id IS NOT NULL AND
         candidate_reason = 'manager_suspended' AND suspension_private_reason = btrim(suspension_private_reason) AND
         char_length(suspension_private_reason) BETWEEN 1 AND 1000 AND octet_length(suspension_private_reason) <= 4000)
    ),
    CONSTRAINT exam_attempt_suspensions_participation_fkey
        FOREIGN KEY (participation_id, exam_attempt_id, generation)
        REFERENCES exam_attempt_participations(id, exam_attempt_id, generation),
    CONSTRAINT exam_attempt_suspensions_flag_fkey
        FOREIGN KEY (integrity_flag_id, exam_attempt_id, generation)
        REFERENCES integrity_flags(id, exam_attempt_id, generation),
    CONSTRAINT exam_attempt_suspensions_lifecycle_check CHECK (
        (state = 'active' AND ended_at IS NULL AND reallowed_by_user_id IS NULL AND private_reason IS NULL) OR
        (state = 'closed' AND ended_at >= started_at AND reallowed_by_user_id IS NOT NULL AND
         private_reason = btrim(private_reason) AND char_length(private_reason) BETWEEN 1 AND 1000 AND
         octet_length(private_reason) <= 4000)
    )
);

CREATE UNIQUE INDEX exam_attempt_suspensions_one_active_key
    ON exam_attempt_suspensions (exam_attempt_id) WHERE state = 'active';

-- A screen clip is one requested range of a candidate's screen, which
-- Desktop records on the device for the whole session. A request waits as
-- requested until the Desktop of a current Participation takes it, so a
-- request made while the Attempt is suspended is queued. A manager's request
-- keeps its private reason here and nowhere else; an incident's names the
-- Flag it is about.
CREATE TABLE exam_attempt_screen_clips (
    id varchar(26) PRIMARY KEY,
    exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
    source varchar(16) NOT NULL CHECK (source IN ('manager', 'incident')),
    requested_by_user_id varchar(26) REFERENCES users(id),
    private_reason text,
    integrity_flag_id varchar(26) REFERENCES integrity_flags(id),
    range_from_session_start boolean NOT NULL,
    range_start timestamptz,
    range_end timestamptz NOT NULL,
    state varchar(16) NOT NULL CHECK (state IN ('requested', 'recording', 'uploading', 'ready', 'failed')),
    failure varchar(32) CHECK (failure IN ('attempt_ended', 'not_recorded', 'upload_deadline', 'rejected')),
    delivered_participation_id varchar(26) REFERENCES exam_attempt_participations(id),
    media_type varchar(32) CHECK (media_type IN ('video/mp4', 'video/webm')),
    size_bytes bigint CHECK (size_bytes BETWEEN 1 AND 3221225472),
    chunk_sha256 text[] CHECK (cardinality(chunk_sha256) BETWEEN 1 AND 384),
    content_digest char(64) CHECK (content_digest ~ '^[0-9a-f]{64}$'),
    content_signature varchar(86) CHECK (content_signature ~ '^[A-Za-z0-9_-]{86}$'),
    requested_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL CHECK (updated_at >= requested_at),
    revision bigint NOT NULL CHECK (revision > 0),
    CONSTRAINT exam_attempt_screen_clips_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT exam_attempt_screen_clips_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT exam_attempt_screen_clips_requested_by_user_id_canonical_check CHECK (requested_by_user_id IS NULL OR requested_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT exam_attempt_screen_clips_integrity_flag_id_canonical_check CHECK (integrity_flag_id IS NULL OR integrity_flag_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT exam_attempt_screen_clips_delivered_pa_d3ddaa2b_canonical_check CHECK (delivered_participation_id IS NULL OR delivered_participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT exam_attempt_screen_clips_provenance_check CHECK (
        (source = 'manager' AND requested_by_user_id IS NOT NULL AND integrity_flag_id IS NULL AND
         private_reason = btrim(private_reason) AND char_length(private_reason) BETWEEN 1 AND 1000 AND
         octet_length(private_reason) <= 4000) OR
        (source = 'incident' AND integrity_flag_id IS NOT NULL AND requested_by_user_id IS NULL AND
         private_reason IS NULL AND NOT range_from_session_start)
    ),
    CONSTRAINT exam_attempt_screen_clips_range_check CHECK (
        (range_from_session_start AND range_start IS NULL) OR
        (NOT range_from_session_start AND range_start < range_end AND range_end - range_start <= interval '6 hours')
    ),
    CONSTRAINT exam_attempt_screen_clips_lifecycle_check CHECK (
        (state = 'requested' AND delivered_participation_id IS NULL AND failure IS NULL) OR
        (state IN ('recording', 'uploading', 'ready') AND delivered_participation_id IS NOT NULL AND failure IS NULL) OR
        (state = 'failed' AND failure IS NOT NULL AND
         (delivered_participation_id IS NOT NULL OR failure = 'attempt_ended'))
    ),
    CONSTRAINT exam_attempt_screen_clips_upload_check CHECK (
        (state IN ('requested', 'recording') AND media_type IS NULL AND size_bytes IS NULL AND
         chunk_sha256 IS NULL AND content_digest IS NULL AND content_signature IS NULL) OR
        (state IN ('uploading', 'ready') AND media_type IS NOT NULL AND size_bytes IS NOT NULL AND
         chunk_sha256 IS NOT NULL AND content_digest IS NOT NULL AND
         cardinality(chunk_sha256) = (size_bytes + 8388607) / 8388608 AND
         (content_signature IS NOT NULL) = (state = 'ready')) OR
        state = 'failed'
    )
);

-- The chunks of a clip that have arrived. Each was checked against the hash
-- its clip declared before its row was written, so a clip whose chunks are
-- all here is whole.
CREATE TABLE exam_attempt_screen_clip_chunks (
    screen_clip_id varchar(26) NOT NULL REFERENCES exam_attempt_screen_clips(id),
    chunk_index integer NOT NULL CHECK (chunk_index BETWEEN 0 AND 383),
    CONSTRAINT exam_attempt_screen_clip_chunks_screen_clip_id_canonical_check CHECK (screen_clip_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    sha256 char(64) NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes BETWEEN 1 AND 8388608),
    received_at timestamptz NOT NULL,
    PRIMARY KEY (screen_clip_id, chunk_index)
);

CREATE INDEX exam_attempt_screen_clips_attempt_idx ON exam_attempt_screen_clips (exam_attempt_id, requested_at);
CREATE INDEX exam_attempt_screen_clips_requested_by_idx ON exam_attempt_screen_clips (requested_by_user_id)
    WHERE requested_by_user_id IS NOT NULL;
CREATE INDEX exam_attempt_screen_clips_flag_idx ON exam_attempt_screen_clips (integrity_flag_id)
    WHERE integrity_flag_id IS NOT NULL;
CREATE INDEX exam_attempt_screen_clips_participation_idx ON exam_attempt_screen_clips (delivered_participation_id)
    WHERE delivered_participation_id IS NOT NULL;

-- A request Desktop never took can no longer be recorded once the Attempt is
-- submitted, whichever path submitted it. Requests already taken may finish
-- uploading until their Participation's upload deadline.
CREATE FUNCTION fail_untaken_screen_clips() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE exam_attempt_screen_clips
    SET state = 'failed', failure = 'attempt_ended',
        updated_at = GREATEST(statement_timestamp(), requested_at), revision = revision + 1
    WHERE exam_attempt_id = NEW.id AND state = 'requested';
    RETURN NEW;
END $$;
CREATE TRIGGER exam_attempts_fail_untaken_screen_clips
    AFTER UPDATE OF state ON exam_attempts
    FOR EACH ROW WHEN (NEW.state = 'submitted' AND OLD.state IS DISTINCT FROM 'submitted')
    EXECUTE FUNCTION fail_untaken_screen_clips();

ALTER TABLE exam_attempt_focus_loss_evaluations
    ADD CONSTRAINT exam_attempt_focus_loss_evaluations_suspension_fkey
    FOREIGN KEY (last_suspension_id, exam_attempt_id, participation_id, generation)
    REFERENCES exam_attempt_suspensions(id, exam_attempt_id, participation_id, generation);

CREATE FUNCTION reject_integrity_record_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP = 'DELETE' AND retention_allows_integrity_delete(OLD.exam_attempt_id) THEN RETURN OLD; END IF;
    RAISE EXCEPTION 'Integrity records are immutable' USING ERRCODE = '55000';
END;
$$;
CREATE TRIGGER integrity_flags_immutable BEFORE UPDATE OR DELETE ON integrity_flags
    FOR EACH ROW EXECUTE FUNCTION reject_integrity_record_update();
CREATE TRIGGER integrity_evidence_immutable BEFORE UPDATE OR DELETE ON integrity_evidence
    FOR EACH ROW EXECUTE FUNCTION reject_integrity_record_update();

CREATE FUNCTION guard_exam_attempt_suspension_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.exam_attempt_id IS DISTINCT FROM OLD.exam_attempt_id OR
       NEW.participation_id IS DISTINCT FROM OLD.participation_id OR
       NEW.integrity_flag_id IS DISTINCT FROM OLD.integrity_flag_id OR
       NEW.generation IS DISTINCT FROM OLD.generation OR
       NEW.suspension_attempt_revision IS DISTINCT FROM OLD.suspension_attempt_revision OR NEW.source IS DISTINCT FROM OLD.source OR
       NEW.candidate_reason IS DISTINCT FROM OLD.candidate_reason OR NEW.started_at IS DISTINCT FROM OLD.started_at OR
       NEW.suspended_by_user_id IS DISTINCT FROM OLD.suspended_by_user_id OR
       NEW.suspension_private_reason IS DISTINCT FROM OLD.suspension_private_reason OR
       OLD.state = 'closed' THEN
        RAISE EXCEPTION 'Attempt Suspension identity or terminal state changed' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_attempt_suspensions_guard BEFORE UPDATE ON exam_attempt_suspensions
    FOR EACH ROW EXECUTE FUNCTION guard_exam_attempt_suspension_mutation();

-- A Submission seals one exact acknowledged Workspace state without copying
-- bytes. The header is created unsealed only inside the sealing transaction;
-- its children are inserted from locked authoritative Workspace rows and the
-- header is sealed before commit. Exact owner keys prevent cross-Attempt,
-- cross-Participation, and cross-Workspace references.
ALTER TABLE exam_attempt_workspaces
    ADD CONSTRAINT exam_attempt_workspaces_submission_owner_key
    UNIQUE (exam_attempt_id, id);
ALTER TABLE exam_attempt_workspace_entries
    ADD CONSTRAINT exam_attempt_workspace_entries_submission_owner_key
    UNIQUE (workspace_id, id, current_object_id);

CREATE TABLE exam_submissions (
    id varchar(26) PRIMARY KEY,
    -- Short candidate-quotable code: 16 Crockford base32 characters (80
    -- random bits) in canonical uppercase, minted once at seal time.
    receipt_code char(16) NOT NULL
        CONSTRAINT exam_submissions_receipt_code_key UNIQUE
        CONSTRAINT exam_submissions_receipt_code_canonical_check CHECK (receipt_code ~ '^[0-9A-HJKMNP-TV-Z]{16}$'),
    exam_attempt_id varchar(26) NOT NULL UNIQUE,
    exam_revision_id varchar(26) NOT NULL REFERENCES exam_revisions(id),
    workspace_id varchar(26) NOT NULL UNIQUE,
    participation_id varchar(26) NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    connection_id varchar(26) NOT NULL,
    manifest_schema_version integer NOT NULL CHECK (manifest_schema_version = 1),
    workspace_cursor bigint NOT NULL CHECK (workspace_cursor >= 0),
    manifest_digest char(64) NOT NULL CHECK (manifest_digest ~ '^[0-9a-f]{64}$'),
    manifest_entry_count integer NOT NULL CHECK (manifest_entry_count BETWEEN 0 AND 5000),
    manifest_total_file_bytes bigint NOT NULL CHECK (manifest_total_file_bytes BETWEEN 0 AND 1073741824),
    final_focus_loss_sequence bigint NOT NULL CHECK (final_focus_loss_sequence >= 0),
    integrity_state varchar(16) NOT NULL CHECK (integrity_state IN ('settled', 'gapped')),
    unresolved_integrity_count bigint NOT NULL CHECK (unresolved_integrity_count >= 0),
    provenance varchar(32) NOT NULL CHECK (provenance IN ('candidate_submitted', 'manager_ended_attempt', 'sitting_closed')),
    submitted_at timestamptz NOT NULL,
    sealed boolean NOT NULL DEFAULT false,
    UNIQUE (id, workspace_id),
    CONSTRAINT exam_submissions_workspace_fkey
        FOREIGN KEY (exam_attempt_id, workspace_id)
        REFERENCES exam_attempt_workspaces(exam_attempt_id, id),
    CONSTRAINT exam_submissions_participation_fkey
        FOREIGN KEY (participation_id, exam_attempt_id, generation)
        REFERENCES exam_attempt_participations(id, exam_attempt_id, generation),
    CONSTRAINT exam_submissions_connection_fkey
        FOREIGN KEY (connection_id, exam_attempt_id, participation_id)
        REFERENCES exam_attempt_connections(id, exam_attempt_id, participation_id),
    CONSTRAINT exam_submissions_integrity_check CHECK (
        (integrity_state = 'settled' AND unresolved_integrity_count = 0) OR
        (integrity_state = 'gapped' AND unresolved_integrity_count > 0)
    )
);

CREATE TABLE exam_submission_manifest_entries (
    submission_id varchar(26) NOT NULL,
    workspace_id varchar(26) NOT NULL,
    entry_id varchar(26) NOT NULL,
    kind varchar(16) NOT NULL CHECK (kind IN ('file', 'directory')),
    path text NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 1024),
    content_version varchar(26),
    media_type varchar(255),
    size_bytes bigint,
    sha256 char(64),
    storage_origin varchar(16),
    starter_object_id varchar(26),
    attempt_object_id varchar(26),
    workspace_object_id varchar(26),
    -- The author of the entry's last change when it was sealed; both are null
    -- for an entry unchanged since the Starter Workspace.
    author_kind varchar(16) CHECK (author_kind IN ('candidate', 'environment', 'assistant')),
    author_ref varchar(96) CHECK (octet_length(author_ref) BETWEEN 1 AND 96),
    PRIMARY KEY (submission_id, entry_id),
    UNIQUE (submission_id, path),
    CONSTRAINT exam_submission_manifest_entries_author_check CHECK (
        (author_kind IS NULL) = (author_ref IS NULL)
    ),
    CONSTRAINT exam_submission_manifest_entries_submission_fkey
        FOREIGN KEY (submission_id, workspace_id)
        REFERENCES exam_submissions(id, workspace_id),
    CONSTRAINT exam_submission_manifest_entries_workspace_entry_fkey
        FOREIGN KEY (workspace_id, entry_id, workspace_object_id)
        REFERENCES exam_attempt_workspace_entries(workspace_id, id, current_object_id),
    CONSTRAINT exam_submission_manifest_entries_workspace_object_fkey
        FOREIGN KEY (workspace_id, workspace_object_id)
        REFERENCES exam_attempt_workspace_objects(workspace_id, id),
    CONSTRAINT exam_submission_manifest_entries_starter_object_fkey
        FOREIGN KEY (starter_object_id) REFERENCES exam_starter_workspace_objects(id),
    CONSTRAINT exam_submission_manifest_entries_attempt_object_fkey
        FOREIGN KEY (workspace_id, attempt_object_id)
        REFERENCES exam_attempt_workspace_objects(workspace_id, id),
    CONSTRAINT exam_submission_manifest_entries_content_check CHECK (
        (kind = 'directory' AND content_version IS NULL AND media_type IS NULL AND size_bytes IS NULL AND
         sha256 IS NULL AND storage_origin IS NULL AND starter_object_id IS NULL AND attempt_object_id IS NULL AND
         workspace_object_id IS NULL) OR
        (kind = 'file' AND content_version ~ '^[A-Za-z0-9_-]{26}$' AND
         media_type IS NOT NULL AND media_type = btrim(media_type) AND char_length(media_type) BETWEEN 1 AND 255 AND
         size_bytes BETWEEN 0 AND 104857600 AND sha256 ~ '^[0-9a-f]{64}$' AND workspace_object_id IS NOT NULL AND
         ((storage_origin = 'starter' AND starter_object_id IS NOT NULL AND attempt_object_id IS NULL) OR
          (storage_origin = 'attempt' AND starter_object_id IS NULL AND attempt_object_id = workspace_object_id)))
    )
);

CREATE FUNCTION guard_exam_submission_manifest_object() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    current_kind varchar(16);
    current_path text;
    current_object_id varchar(26);
    current_content_version varchar(26);
    current_media_type varchar(255);
    current_size_bytes bigint;
    current_sha256 char(64);
    current_origin varchar(16);
    current_starter_id varchar(26);
    current_attempt_id varchar(26);
BEGIN
    SELECT e.kind, e.path, e.current_object_id, o.content_version, o.media_type,
           o.size_bytes, o.sha256, o.storage_origin, o.starter_object_id,
           CASE WHEN o.storage_origin = 'attempt' THEN o.id END
      INTO current_kind, current_path, current_object_id, current_content_version,
           current_media_type, current_size_bytes, current_sha256, current_origin,
           current_starter_id, current_attempt_id
      FROM exam_attempt_workspace_entries e
      LEFT JOIN exam_attempt_workspace_objects o
        ON o.workspace_id = e.workspace_id AND o.id = e.current_object_id
     WHERE e.workspace_id = NEW.workspace_id AND e.id = NEW.entry_id;
    IF NOT FOUND OR
       current_kind IS DISTINCT FROM NEW.kind OR
       current_path IS DISTINCT FROM NEW.path OR
       current_object_id IS DISTINCT FROM NEW.workspace_object_id OR
       current_content_version IS DISTINCT FROM NEW.content_version OR
       current_media_type IS DISTINCT FROM NEW.media_type OR
       current_size_bytes IS DISTINCT FROM NEW.size_bytes OR
       current_sha256 IS DISTINCT FROM NEW.sha256 OR
       current_origin IS DISTINCT FROM NEW.storage_origin OR
       current_starter_id IS DISTINCT FROM NEW.starter_object_id OR
       current_attempt_id IS DISTINCT FROM NEW.attempt_object_id THEN
        RAISE EXCEPTION 'Submission manifest row does not match authoritative Workspace state'
            USING ERRCODE = '23503', CONSTRAINT = 'exam_submission_manifest_entries_object_provenance';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION guard_exam_submission_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.sealed AND NEW.sealed AND
       (NEW.work_retired_at IS DISTINCT FROM OLD.work_retired_at OR NEW.integrity_retired_at IS DISTINCT FROM OLD.integrity_retired_at) AND
       (to_jsonb(NEW) - 'work_retired_at' - 'integrity_retired_at' - 'workspace_cursor' - 'manifest_digest' - 'manifest_entry_count' - 'manifest_total_file_bytes' - 'integrity_state' - 'final_focus_loss_sequence' - 'unresolved_integrity_count') =
       (to_jsonb(OLD) - 'work_retired_at' - 'integrity_retired_at' - 'workspace_cursor' - 'manifest_digest' - 'manifest_entry_count' - 'manifest_total_file_bytes' - 'integrity_state' - 'final_focus_loss_sequence' - 'unresolved_integrity_count') AND
       (((NEW.work_retired_at IS NOT DISTINCT FROM OLD.work_retired_at) AND
         ROW(NEW.workspace_cursor,NEW.manifest_digest,NEW.manifest_entry_count,NEW.manifest_total_file_bytes) IS NOT DISTINCT FROM
         ROW(OLD.workspace_cursor,OLD.manifest_digest,OLD.manifest_entry_count,OLD.manifest_total_file_bytes)) OR
        (OLD.work_retired_at IS NULL AND NEW.work_retired_at IS NOT NULL AND
         EXISTS(SELECT 1 FROM retention_retirements WHERE submission_id=OLD.id AND category='work' AND state='retired' AND retired_at=NEW.work_retired_at))) AND
       (((NEW.integrity_retired_at IS NOT DISTINCT FROM OLD.integrity_retired_at) AND
         ROW(NEW.integrity_state,NEW.final_focus_loss_sequence,NEW.unresolved_integrity_count) IS NOT DISTINCT FROM
         ROW(OLD.integrity_state,OLD.final_focus_loss_sequence,OLD.unresolved_integrity_count)) OR
        (OLD.integrity_retired_at IS NULL AND NEW.integrity_retired_at IS NOT NULL AND
         EXISTS(SELECT 1 FROM retention_retirements WHERE submission_id=OLD.id AND state='retired' AND retired_at=NEW.integrity_retired_at))) THEN
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' AND NOT OLD.sealed AND NEW.sealed AND
       (to_jsonb(NEW) - 'sealed') = (to_jsonb(OLD) - 'sealed') THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'sealed Submission is immutable' USING ERRCODE = '55000';
END;
$$;

CREATE FUNCTION reject_exam_submission_manifest_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP = 'DELETE' AND EXISTS(SELECT 1 FROM retention_retirements
	   WHERE submission_id=OLD.submission_id AND category='work' AND state='retired') THEN
		RETURN OLD;
	END IF;
    RAISE EXCEPTION 'sealed Submission manifest is immutable' USING ERRCODE = '55000';
END;
$$;

CREATE FUNCTION guard_exam_submission_manifest_insert() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    submission_sealed boolean;
BEGIN
    SELECT sealed INTO submission_sealed FROM exam_submissions WHERE id = NEW.submission_id FOR KEY SHARE;
    IF submission_sealed THEN
        RAISE EXCEPTION 'sealed Submission manifest is immutable' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION enforce_exam_submission_sealed() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    current_submission exam_submissions%ROWTYPE;
    actual_entries integer;
    actual_bytes bigint;
BEGIN
    IF TG_OP = 'INSERT' AND (NEW.work_retired_at IS NOT NULL OR NEW.integrity_retired_at IS NOT NULL) THEN
        RAISE EXCEPTION 'Submission cannot be created retired' USING ERRCODE = '23514';
    END IF;
    SELECT * INTO current_submission FROM exam_submissions WHERE id = NEW.id;
	IF current_submission.work_retired_at IS NOT NULL AND current_submission.sealed THEN
		RETURN NULL;
	END IF;
    SELECT count(*), COALESCE(sum(size_bytes), 0) INTO actual_entries, actual_bytes
      FROM exam_submission_manifest_entries WHERE submission_id = NEW.id;
    IF NOT current_submission.sealed OR current_submission.manifest_entry_count <> actual_entries OR
       current_submission.manifest_total_file_bytes <> actual_bytes THEN
        RAISE EXCEPTION 'Submission manifest was not sealed completely' USING ERRCODE = '23514';
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER exam_submissions_immutable
    BEFORE UPDATE OR DELETE ON exam_submissions
    FOR EACH ROW EXECUTE FUNCTION guard_exam_submission_mutation();
CREATE TRIGGER exam_submission_manifest_entries_immutable
    BEFORE UPDATE OR DELETE ON exam_submission_manifest_entries
    FOR EACH ROW EXECUTE FUNCTION reject_exam_submission_manifest_mutation();
CREATE TRIGGER exam_submission_manifest_entries_insert_guard
    BEFORE INSERT ON exam_submission_manifest_entries
    FOR EACH ROW EXECUTE FUNCTION guard_exam_submission_manifest_insert();
CREATE TRIGGER exam_submission_manifest_entries_object_provenance
    BEFORE INSERT ON exam_submission_manifest_entries
    FOR EACH ROW EXECUTE FUNCTION guard_exam_submission_manifest_object();
CREATE CONSTRAINT TRIGGER exam_submissions_sealed_check
    AFTER INSERT OR UPDATE ON exam_submissions
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION enforce_exam_submission_sealed();

-- One post-seal Integrity Review is mutable only while draft. Finalization
-- snapshots the exact Flag/evidence inventory and release is a later one-way
-- transition. Private rationale and manager notes never enter audit/events.
ALTER TABLE exam_submissions
    ADD CONSTRAINT exam_submissions_review_owner_key UNIQUE (id, exam_attempt_id);
ALTER TABLE integrity_flags
    ADD CONSTRAINT integrity_flags_review_owner_key UNIQUE (id, exam_attempt_id);
ALTER TABLE integrity_evidence
    ADD CONSTRAINT integrity_evidence_review_owner_key UNIQUE (id, integrity_flag_id, exam_attempt_id);

CREATE TABLE integrity_discrepancies (
    id varchar(26) PRIMARY KEY,
    submission_id varchar(26) NOT NULL,
    exam_attempt_id varchar(26) NOT NULL,
    participation_id varchar(26) NOT NULL,
    connection_id varchar(26) NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    kind varchar(48) NOT NULL CHECK (kind IN (
        'late_focus_loss', 'focus_loss_gap', 'browser_activity_gap', 'correction_acknowledgement_missing'
    )),
    focus_loss_signal_id varchar(26) UNIQUE,
    sequence bigint CHECK (sequence > 0),
    duration_milliseconds bigint CHECK (duration_milliseconds BETWEEN 1 AND 86400000),
    source varchar(32) CHECK (source IN ('window_blur', 'document_hidden', 'application_backgrounded', 'fullscreen_exited')),
    missing_before bigint CHECK (missing_before >= 0),
    correction_revision_id varchar(26) REFERENCES exam_revisions(id),
    browser_activity_source_session_id uuid REFERENCES browser_activity_sources(id),
    final_sequence bigint CHECK (final_sequence > 0),
    gap_reason varchar(48) CHECK (gap_reason IN (
        'sequence_gap', 'source_not_finalized', 'sequence_gap_and_source_not_finalized',
        'spool_overflow', 'spool_corrupt', 'spool_key_unavailable', 'delivery_incomplete', 'prior_source_gap'
    )),
    unresolved_count bigint CHECK (unresolved_count > 0),
    received_at timestamptz NOT NULL,
    UNIQUE (id, submission_id, exam_attempt_id),
    UNIQUE (submission_id, participation_id, generation, sequence),
    CONSTRAINT integrity_discrepancies_submission_fkey
        FOREIGN KEY (submission_id, exam_attempt_id)
        REFERENCES exam_submissions(id, exam_attempt_id),
    CONSTRAINT integrity_discrepancies_participation_fkey
        FOREIGN KEY (participation_id, exam_attempt_id, generation)
        REFERENCES exam_attempt_participations(id, exam_attempt_id, generation),
    CONSTRAINT integrity_discrepancies_connection_fkey
        FOREIGN KEY (connection_id, exam_attempt_id, participation_id)
        REFERENCES exam_attempt_connections(id, exam_attempt_id, participation_id),
    CONSTRAINT integrity_discrepancies_value_check CHECK (
        (kind = 'late_focus_loss' AND focus_loss_signal_id IS NOT NULL AND sequence IS NOT NULL AND
            duration_milliseconds IS NOT NULL AND correction_revision_id IS NULL AND
            browser_activity_source_session_id IS NULL AND final_sequence IS NULL AND gap_reason IS NULL AND
            unresolved_count IS NULL AND missing_before IS NOT NULL) OR
        (kind = 'focus_loss_gap' AND focus_loss_signal_id IS NULL AND sequence IS NULL AND
            duration_milliseconds IS NULL AND source IS NULL AND missing_before IS NULL AND
            correction_revision_id IS NULL AND browser_activity_source_session_id IS NULL AND final_sequence IS NULL AND
            gap_reason IN ('sequence_gap', 'source_not_finalized', 'sequence_gap_and_source_not_finalized') AND
            unresolved_count IS NOT NULL) OR
        (kind = 'browser_activity_gap' AND focus_loss_signal_id IS NULL AND sequence IS NULL AND
            duration_milliseconds IS NULL AND source IS NULL AND missing_before IS NULL AND
            correction_revision_id IS NULL AND browser_activity_source_session_id IS NOT NULL AND
            gap_reason IN ('source_not_finalized', 'spool_overflow', 'spool_corrupt', 'spool_key_unavailable', 'delivery_incomplete', 'prior_source_gap') AND
            unresolved_count IS NOT NULL) OR
        (kind = 'correction_acknowledgement_missing' AND focus_loss_signal_id IS NULL AND sequence IS NULL AND
            duration_milliseconds IS NULL AND source IS NULL AND missing_before IS NULL AND
            correction_revision_id IS NOT NULL AND browser_activity_source_session_id IS NULL AND
            final_sequence IS NULL AND gap_reason IS NULL AND unresolved_count = 1)
    )
);
CREATE INDEX integrity_discrepancies_submission_page_idx
    ON integrity_discrepancies (submission_id, id);
CREATE UNIQUE INDEX integrity_discrepancies_terminal_kind_key
    ON integrity_discrepancies (submission_id, kind)
    WHERE kind IN ('focus_loss_gap', 'browser_activity_gap');
CREATE UNIQUE INDEX integrity_discrepancies_correction_key
    ON integrity_discrepancies (submission_id, correction_revision_id)
    WHERE kind = 'correction_acknowledgement_missing';
CREATE TRIGGER integrity_discrepancies_immutable BEFORE UPDATE OR DELETE ON integrity_discrepancies
    FOR EACH ROW EXECUTE FUNCTION reject_integrity_record_update();

CREATE TABLE submission_reviews (
    id varchar(26) PRIMARY KEY,
    submission_id varchar(26) NOT NULL UNIQUE,
    exam_attempt_id varchar(26) NOT NULL,
    state varchar(16) NOT NULL CHECK (state IN ('draft', 'finalized')),
    release_state varchar(16) NOT NULL CHECK (release_state IN ('withheld', 'released')),
    revision bigint NOT NULL CHECK (revision > 0),
    created_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    manager_notes text NOT NULL DEFAULT '',
    student_remarks_markdown text NOT NULL DEFAULT '',
    flag_count integer NOT NULL DEFAULT 0 CHECK (flag_count BETWEEN 0 AND 456),
    evidence_count integer NOT NULL DEFAULT 0 CHECK (evidence_count BETWEEN 0 AND 30000),
    discrepancy_count integer NOT NULL DEFAULT 0 CHECK (discrepancy_count BETWEEN 0 AND 200),
    evidence_inventory_digest char(64),
    delivery_inventory_revision bigint NOT NULL DEFAULT 0 CHECK(delivery_inventory_revision>=0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    finalized_at timestamptz,
    finalized_by_user_id varchar(26) REFERENCES users(id),
    released_at timestamptz,
    released_by_user_id varchar(26) REFERENCES users(id),
    UNIQUE (id, exam_attempt_id),
    UNIQUE (id, submission_id),
    UNIQUE (id, submission_id, exam_attempt_id),
    CONSTRAINT submission_reviews_submission_fkey
        FOREIGN KEY (submission_id, exam_attempt_id)
        REFERENCES exam_submissions(id, exam_attempt_id),
    CONSTRAINT submission_reviews_text_check CHECK (
        manager_notes = btrim(manager_notes) AND char_length(manager_notes) <= 3000 AND octet_length(manager_notes) <= 12000 AND
        student_remarks_markdown = btrim(student_remarks_markdown) AND char_length(student_remarks_markdown) <= 8192 AND
        octet_length(student_remarks_markdown) <= 32768
    ),
    CONSTRAINT submission_reviews_lifecycle_check CHECK (
        (state = 'draft' AND release_state = 'withheld' AND flag_count = 0 AND evidence_count = 0 AND discrepancy_count = 0 AND
         evidence_inventory_digest IS NULL AND finalized_at IS NULL AND finalized_by_user_id IS NULL AND
         released_at IS NULL AND released_by_user_id IS NULL) OR
        (state = 'finalized' AND evidence_inventory_digest ~ '^[0-9a-f]{64}$' AND finalized_at >= created_at AND
         finalized_by_user_id IS NOT NULL AND
         ((release_state = 'withheld' AND released_at IS NULL AND released_by_user_id IS NULL) OR
          (release_state = 'released' AND released_at >= finalized_at AND released_by_user_id IS NOT NULL)))
    )
);

-- A fresh Result release reserves one PostgreSQL timestamp before rendering
-- its candidate notice. The terminal aggregate consumes this bounded row so
-- callers cannot substitute a node-supplied release time.
CREATE TABLE submission_review_release_preparations (
    submission_review_id varchar(26) PRIMARY KEY REFERENCES submission_reviews(id) ON DELETE CASCADE,
    submission_id varchar(26) NOT NULL REFERENCES exam_submissions(id) ON DELETE CASCADE,
    expected_review_revision bigint NOT NULL CHECK (expected_review_revision > 0),
    release_at timestamptz NOT NULL,
    CONSTRAINT submission_review_release_preparations_review_submission_fkey
        FOREIGN KEY (submission_review_id, submission_id)
        REFERENCES submission_reviews(id, submission_id),
    CONSTRAINT submission_review_release_preparations_12fe2934_canonical_check
        CHECK (submission_review_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT submission_review_release_preparations_0fbd1888_canonical_check
        CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$')
);

-- Each manager reopening of a finalized review, with the manager's private
-- reason. Append-only: it is the record of why a decision was revisited.
CREATE TABLE submission_review_reopenings (
    submission_review_id varchar(26) NOT NULL REFERENCES submission_reviews(id) ON DELETE CASCADE,
    review_revision bigint NOT NULL CHECK (review_revision > 1),
    actor_user_id varchar(26) NOT NULL REFERENCES users(id),
    reason text NOT NULL,
    reopened_at timestamptz NOT NULL,
    PRIMARY KEY (submission_review_id, review_revision),
    CONSTRAINT submission_review_reopenings_reason_check CHECK (
        reason = btrim(reason) AND char_length(reason) BETWEEN 1 AND 1000 AND octet_length(reason) <= 4000
    ),
    CONSTRAINT submission_review_reopenings_submissio_b3fd9e0b_canonical_check
        CHECK (submission_review_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT submission_review_reopenings_actor_user_id_canonical_check
        CHECK (actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$')
);

CREATE INDEX submission_review_reopenings_actor_user_id_idx ON submission_review_reopenings (actor_user_id);

CREATE TABLE integrity_review_decisions (
    id varchar(26) PRIMARY KEY,
    submission_review_id varchar(26) NOT NULL,
    exam_attempt_id varchar(26) NOT NULL,
    integrity_flag_id varchar(26) NOT NULL,
    outcome varchar(16) NOT NULL CHECK (outcome IN ('confirmed', 'dismissed', 'inconclusive')),
    revision bigint NOT NULL CHECK (revision > 0),
    actor_user_id varchar(26) NOT NULL REFERENCES users(id),
    private_rationale text NOT NULL,
    inventory_stale boolean NOT NULL DEFAULT false,
    decided_at timestamptz NOT NULL,
    UNIQUE (submission_review_id, integrity_flag_id),
    UNIQUE (id, submission_review_id, integrity_flag_id),
    CONSTRAINT integrity_review_decisions_review_fkey
        FOREIGN KEY (submission_review_id, exam_attempt_id)
        REFERENCES submission_reviews(id, exam_attempt_id),
    CONSTRAINT integrity_review_decisions_flag_fkey
        FOREIGN KEY (integrity_flag_id, exam_attempt_id)
        REFERENCES integrity_flags(id, exam_attempt_id),
    CONSTRAINT integrity_review_decisions_rationale_check CHECK (
        private_rationale = btrim(private_rationale) AND char_length(private_rationale) BETWEEN 1 AND 1000 AND
        octet_length(private_rationale) <= 4000
    )
);

CREATE TABLE submission_review_inventory_flags (
    submission_review_id varchar(26) NOT NULL,
    finalization_revision bigint NOT NULL CHECK(finalization_revision>0),
    exam_attempt_id varchar(26) NOT NULL,
    integrity_flag_id varchar(26) NOT NULL,
    decision_id varchar(26) NOT NULL,
    decision_revision bigint NOT NULL CHECK (decision_revision > 0),
    PRIMARY KEY (submission_review_id, finalization_revision, integrity_flag_id),
    CONSTRAINT submission_review_inventory_flags_review_fkey
        FOREIGN KEY (submission_review_id, exam_attempt_id)
        REFERENCES submission_reviews(id, exam_attempt_id),
    CONSTRAINT submission_review_inventory_flags_flag_fkey
        FOREIGN KEY (integrity_flag_id, exam_attempt_id)
        REFERENCES integrity_flags(id, exam_attempt_id),
    CONSTRAINT submission_review_inventory_flags_decision_fkey
        FOREIGN KEY (decision_id, submission_review_id, integrity_flag_id)
        REFERENCES integrity_review_decisions(id, submission_review_id, integrity_flag_id)
);

CREATE TABLE submission_review_inventory_evidence (
    submission_review_id varchar(26) NOT NULL,
    finalization_revision bigint NOT NULL CHECK(finalization_revision>0),
    exam_attempt_id varchar(26) NOT NULL,
    integrity_flag_id varchar(26) NOT NULL,
    integrity_evidence_id varchar(26) NOT NULL,
    PRIMARY KEY (submission_review_id, finalization_revision, integrity_evidence_id),
    CONSTRAINT submission_review_inventory_evidence_review_fkey
        FOREIGN KEY (submission_review_id, exam_attempt_id)
        REFERENCES submission_reviews(id, exam_attempt_id),
    CONSTRAINT submission_review_inventory_evidence_evidence_fkey
        FOREIGN KEY (integrity_evidence_id, integrity_flag_id, exam_attempt_id)
        REFERENCES integrity_evidence(id, integrity_flag_id, exam_attempt_id)
);

CREATE TABLE submission_review_inventory_discrepancies (
    submission_review_id varchar(26) NOT NULL,
    finalization_revision bigint NOT NULL CHECK(finalization_revision>0),
    submission_id varchar(26) NOT NULL,
    exam_attempt_id varchar(26) NOT NULL,
    integrity_discrepancy_id varchar(26) NOT NULL,
    PRIMARY KEY (submission_review_id, finalization_revision, integrity_discrepancy_id),
    CONSTRAINT submission_review_inventory_discrepancies_review_fkey
        FOREIGN KEY (submission_review_id, submission_id, exam_attempt_id)
        REFERENCES submission_reviews(id, submission_id, exam_attempt_id),
    CONSTRAINT submission_review_inventory_discrepancies_discrepancy_fkey
        FOREIGN KEY (integrity_discrepancy_id, submission_id, exam_attempt_id)
        REFERENCES integrity_discrepancies(id, submission_id, exam_attempt_id)
);

CREATE FUNCTION guard_submission_review_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP = 'DELETE' AND retention_allows_integrity_delete(OLD.exam_attempt_id) THEN RETURN OLD; END IF;
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.submission_id IS DISTINCT FROM OLD.submission_id OR
       NEW.exam_attempt_id IS DISTINCT FROM OLD.exam_attempt_id OR NEW.created_by_user_id IS DISTINCT FROM OLD.created_by_user_id OR
       NEW.created_at IS DISTINCT FROM OLD.created_at OR NEW.revision <> OLD.revision + 1 OR NEW.updated_at < OLD.updated_at THEN
        RAISE EXCEPTION 'Submission Review immutable identity or revision changed' USING ERRCODE = '55000';
    END IF;
    IF NEW.delivery_inventory_revision > OLD.delivery_inventory_revision AND
       NEW.delivery_inventory_revision = (SELECT review_inventory_revision FROM exam_attempt_delivery_budgets WHERE exam_attempt_id=OLD.exam_attempt_id) AND
       NEW.state='draft' AND NEW.release_state='withheld' AND NEW.manager_notes=OLD.manager_notes AND
       NEW.student_remarks_markdown=OLD.student_remarks_markdown AND NEW.flag_count=0 AND NEW.evidence_count=0 AND NEW.discrepancy_count=0 AND
       NEW.evidence_inventory_digest IS NULL AND NEW.finalized_at IS NULL AND NEW.finalized_by_user_id IS NULL AND NEW.released_at IS NULL AND NEW.released_by_user_id IS NULL AND
       (OLD.state='draft' OR EXISTS(SELECT 1 FROM submission_review_finalizations WHERE submission_review_id=OLD.id AND finalization_revision<=OLD.revision)) THEN RETURN NEW; END IF;
    IF NEW.delivery_inventory_revision IS DISTINCT FROM OLD.delivery_inventory_revision THEN
       RAISE EXCEPTION 'Review inventory revision is server-owned' USING ERRCODE='55000'; END IF;
    -- A manager may reopen a finalized review whose result is still withheld.
    -- Its finalization snapshot and inventory stay as history.
    IF OLD.state = 'finalized' AND OLD.release_state = 'withheld' AND NEW.state = 'draft' AND
       NEW.release_state = 'withheld' AND NEW.manager_notes = OLD.manager_notes AND
       NEW.student_remarks_markdown = OLD.student_remarks_markdown AND NEW.flag_count = 0 AND
       NEW.evidence_count = 0 AND NEW.discrepancy_count = 0 AND NEW.evidence_inventory_digest IS NULL AND
       NEW.finalized_at IS NULL AND NEW.finalized_by_user_id IS NULL AND NEW.released_at IS NULL AND
       NEW.released_by_user_id IS NULL AND
       EXISTS(SELECT 1 FROM submission_review_finalizations WHERE submission_review_id=OLD.id AND finalization_revision<=OLD.revision) THEN
        RETURN NEW;
    END IF;
    IF OLD.state = 'draft' AND NEW.state = 'draft' AND NEW.release_state = 'withheld' AND
       NEW.flag_count = 0 AND NEW.evidence_count = 0 AND NEW.discrepancy_count = 0 AND NEW.evidence_inventory_digest IS NULL AND
       NEW.finalized_at IS NULL AND NEW.finalized_by_user_id IS NULL AND NEW.released_at IS NULL AND NEW.released_by_user_id IS NULL THEN
        RETURN NEW;
    END IF;
    IF OLD.state = 'draft' AND NEW.state = 'finalized' AND NEW.release_state = 'withheld' AND
       NEW.manager_notes = OLD.manager_notes AND NEW.student_remarks_markdown = OLD.student_remarks_markdown THEN
        RETURN NEW;
    END IF;
    IF OLD.state = 'finalized' AND OLD.release_state = 'withheld' AND NEW.state = 'finalized' AND
       NEW.release_state = 'released' AND NEW.manager_notes = OLD.manager_notes AND
       NEW.student_remarks_markdown = OLD.student_remarks_markdown AND NEW.flag_count = OLD.flag_count AND
       NEW.evidence_count = OLD.evidence_count AND NEW.discrepancy_count = OLD.discrepancy_count AND
       NEW.evidence_inventory_digest = OLD.evidence_inventory_digest AND NEW.finalized_at = OLD.finalized_at AND
       NEW.finalized_by_user_id = OLD.finalized_by_user_id THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'Submission Review terminal or frozen state changed' USING ERRCODE = '55000';
END;
$$;

CREATE FUNCTION guard_integrity_review_decision_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    review_state varchar(16);
BEGIN
	IF TG_OP = 'DELETE' AND retention_allows_integrity_delete(OLD.exam_attempt_id) THEN RETURN OLD; END IF;
    SELECT state INTO review_state FROM submission_reviews WHERE id = COALESCE(NEW.submission_review_id, OLD.submission_review_id);
    IF TG_OP='UPDATE' AND NOT OLD.inventory_stale AND NEW.inventory_stale AND
       (to_jsonb(NEW)-'inventory_stale')=(to_jsonb(OLD)-'inventory_stale') AND review_state='draft' THEN RETURN NEW; END IF;
    IF TG_OP = 'DELETE' OR review_state IS DISTINCT FROM 'draft' THEN
        RAISE EXCEPTION 'Integrity Review decision is frozen' USING ERRCODE = '55000';
    END IF;
    IF TG_OP = 'UPDATE' AND (NEW.id IS DISTINCT FROM OLD.id OR
       NEW.submission_review_id IS DISTINCT FROM OLD.submission_review_id OR
       NEW.exam_attempt_id IS DISTINCT FROM OLD.exam_attempt_id OR NEW.integrity_flag_id IS DISTINCT FROM OLD.integrity_flag_id OR
       NEW.revision <> OLD.revision + 1 OR NEW.decided_at < OLD.decided_at) THEN
        RAISE EXCEPTION 'Integrity Review decision identity or revision changed' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION reject_submission_review_inventory_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP = 'DELETE' AND EXISTS(SELECT 1 FROM submission_reviews r
	   WHERE r.id=OLD.submission_review_id AND retention_allows_integrity_delete(r.exam_attempt_id)) THEN RETURN OLD; END IF;
    RAISE EXCEPTION 'Submission Review inventory is immutable' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER submission_reviews_guard BEFORE UPDATE OR DELETE ON submission_reviews
    FOR EACH ROW EXECUTE FUNCTION guard_submission_review_mutation();
CREATE TRIGGER integrity_review_decisions_guard BEFORE INSERT OR UPDATE OR DELETE ON integrity_review_decisions
    FOR EACH ROW EXECUTE FUNCTION guard_integrity_review_decision_mutation();
CREATE TRIGGER submission_review_inventory_flags_immutable BEFORE UPDATE OR DELETE ON submission_review_inventory_flags
    FOR EACH ROW EXECUTE FUNCTION reject_submission_review_inventory_mutation();
CREATE TRIGGER submission_review_inventory_evidence_immutable BEFORE UPDATE OR DELETE ON submission_review_inventory_evidence
    FOR EACH ROW EXECUTE FUNCTION reject_submission_review_inventory_mutation();
CREATE TRIGGER submission_review_inventory_discrepancies_immutable BEFORE UPDATE OR DELETE ON submission_review_inventory_discrepancies
    FOR EACH ROW EXECUTE FUNCTION reject_submission_review_inventory_mutation();

CREATE INDEX integrity_flags_attempt_id_idx ON integrity_flags (exam_attempt_id, id);
CREATE INDEX integrity_evidence_flag_id_idx ON integrity_evidence (integrity_flag_id, id);

CREATE TABLE session_credentials (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    session_id varchar(26) NOT NULL REFERENCES sessions(id),
    kind varchar(16) NOT NULL CHECK (kind IN ('access', 'refresh')),
    token_hash char(64) NOT NULL,
    family_id varchar(26),
    parent_id varchar(26) REFERENCES session_credentials(id),
    replaced_by_id varchar(26) REFERENCES session_credentials(id),
    expires_at timestamptz NOT NULL,
    used_at timestamptz,
    revoked_at timestamptz,
    CONSTRAINT session_credentials_parent_id_not_self_check CHECK (parent_id IS NULL OR parent_id <> id),
    CONSTRAINT session_credentials_replaced_by_id_not_self_check
        CHECK (replaced_by_id IS NULL OR replaced_by_id <> id),
    CONSTRAINT session_credentials_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX session_credentials_token_hash_key ON session_credentials (token_hash);
CREATE INDEX session_credentials_family_id_kind_idx
    ON session_credentials (family_id)
    WHERE family_id IS NOT NULL AND archived_at IS NULL;
-- Credential revocation and rotation address every credential of one Session.
CREATE INDEX session_credentials_session_id_idx ON session_credentials (session_id);

CREATE TABLE personal_access_tokens (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    description varchar(1024) NOT NULL,
    token_hash char(64) NOT NULL,
    scopes text[] NOT NULL,
    academic_unit_id varchar(26) REFERENCES academic_units(id),
    expires_at timestamptz NOT NULL,
    last_used_at timestamptz,
    disabled_at timestamptz,
    revoked_at timestamptz,
    CONSTRAINT personal_access_tokens_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX personal_access_tokens_token_hash_key
    ON personal_access_tokens (token_hash);
CREATE INDEX personal_access_tokens_user_id_created_at_idx
    ON personal_access_tokens (user_id)
    WHERE archived_at IS NULL AND revoked_at IS NULL AND disabled_at IS NULL;

-- A preparation is the bounded durable attempt for one PAT transition. It
-- holds only the safe audit draft until rendering completes. Fresh success or
-- explicit/maintenance failure replaces it with one terminal AuditEvent;
-- authoritative replay removes it without producing audit or mail noise.
CREATE TABLE personal_access_token_mutation_preparations (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    token_id varchar(26) REFERENCES personal_access_tokens(id),
    kind varchar(16) NOT NULL CHECK (kind IN ('create', 'enable', 'disable', 'revoke')),
    actor_id varchar(26) NOT NULL REFERENCES users(id),
    session_id varchar(26) NOT NULL REFERENCES sessions(id),
    action varchar(128) NOT NULL,
    resource_type varchar(32) NOT NULL,
    resource_id varchar(128) NOT NULL,
    scope_type varchar(32) NOT NULL,
    scope_id varchar(128) NOT NULL,
    request_id varchar(128) NOT NULL DEFAULT '',
    node_id varchar(128) NOT NULL,
    client_type varchar(32) NOT NULL DEFAULT '',
    authentication_method varchar(64) NOT NULL DEFAULT '',
    ip_address varchar(64) NOT NULL DEFAULT '',
    user_agent varchar(512) NOT NULL DEFAULT '',
    parameters jsonb,
    prior_state jsonb,
    CONSTRAINT personal_access_token_mutation_preparations_lifecycle_check CHECK (expires_at > created_at),
    CONSTRAINT personal_access_token_mutation_preparations_target_check CHECK (
        (kind = 'create' AND token_id IS NULL) OR
        (kind <> 'create' AND token_id IS NOT NULL)
    ),
    CONSTRAINT personal_access_token_mutation_preparations_actor_check CHECK (actor_id = user_id),
    CONSTRAINT personal_access_token_mutation_preparations_action_check CHECK (
        (kind = 'create' AND action = 'personal_access_token.create') OR
        (kind = 'enable' AND action = 'personal_access_token.enable') OR
        (kind = 'disable' AND action = 'personal_access_token.disable') OR
        (kind = 'revoke' AND action = 'personal_access_token.revoke')
    ),
    CONSTRAINT personal_access_token_mutation_preparations_payload_check CHECK (
        COALESCE(octet_length(parameters::text), 0) <= 16384 AND
        COALESCE(octet_length(prior_state::text), 0) <= 16384
    )
);

CREATE INDEX personal_access_token_mutation_preparations_expiry_idx
    ON personal_access_token_mutation_preparations (expires_at, id);

CREATE TABLE user_tokens (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    purpose varchar(32) NOT NULL CHECK (purpose IN ('password_reset', 'email_verification', 'email_change_undo')),
    token_hash char(64) NOT NULL,
    target varchar(254) NOT NULL,
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    CONSTRAINT user_tokens_target_not_empty_check CHECK (target <> ''),
    CONSTRAINT user_tokens_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX user_tokens_token_hash_key ON user_tokens (token_hash);
CREATE INDEX user_tokens_user_id_purpose_created_at_idx
    ON user_tokens (user_id, purpose)
    WHERE archived_at IS NULL AND consumed_at IS NULL;

CREATE TABLE mfa_credentials (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    state varchar(16) NOT NULL CHECK (state IN ('pending', 'active')),
    encrypted_secret varchar(4096) NOT NULL,
    encryption_key_id char(32) NOT NULL,
    pending_expires_at timestamptz,
    activated_at timestamptz,
    last_used_time_step bigint NOT NULL DEFAULT 0,
    CONSTRAINT mfa_credentials_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX mfa_credentials_user_id_key
    ON mfa_credentials (user_id) WHERE archived_at IS NULL;

CREATE TABLE mfa_recovery_codes (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz,
    user_id varchar(26) NOT NULL REFERENCES users(id),
    code_hash char(64) NOT NULL,
    consumed_at timestamptz,
    CONSTRAINT mfa_recovery_codes_lifecycle_check CHECK (updated_at >= created_at)
);

CREATE UNIQUE INDEX mfa_recovery_codes_code_hash_key ON mfa_recovery_codes (code_hash);
CREATE INDEX mfa_recovery_codes_user_id_idx
    ON mfa_recovery_codes (user_id)
    WHERE archived_at IS NULL AND consumed_at IS NULL;

-- The MFA key-ring fence. Once a rekey starts, every new TOTP secret must be
-- sealed with required_primary_key_id, so a node still on the old primary
-- cannot write behind the rekey scan or its zero-reference proof.
CREATE TABLE mfa_key_state (
    singleton boolean PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    required_primary_key_id char(32)
        CHECK (required_primary_key_id ~ '^[0-9a-f]{32}$'),
    active_rekey_job_id varchar(26) REFERENCES jobs(id) ON DELETE SET NULL,
    updated_at timestamptz NOT NULL,
    CONSTRAINT mfa_key_state_operation_check CHECK (
        active_rekey_job_id IS NULL OR required_primary_key_id IS NOT NULL
    )
);

INSERT INTO mfa_key_state(singleton, required_primary_key_id, active_rekey_job_id, updated_at)
VALUES (TRUE, NULL, NULL, clock_timestamp());

CREATE TABLE external_login_states (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    provider varchar(64) NOT NULL,
	purpose varchar(32) NOT NULL CHECK (purpose IN ('login', 'connect', 'invitation_admission', 'desktop_authorization', 'desktop_reauthentication', 'reauthenticate', 'mfa_recovery')),
	target_user_id varchar(26) REFERENCES users(id),
	session_id varchar(26) REFERENCES sessions(id),
	session_credential_id varchar(26) REFERENCES session_credentials(id),
	external_identity_id varchar(26) REFERENCES external_identities(id),
	invitation_id varchar(26) REFERENCES invitations(id),
	browser_authentication_transaction_id varchar(26),
	audit_event_id varchar(26),
    state_hash char(64) NOT NULL,
    binding_hash char(64) NOT NULL,
    return_to varchar(2048) NOT NULL,
    client_type varchar(32) NOT NULL CHECK (client_type IN ('desktop', 'web')),
    device_id varchar(128) NOT NULL DEFAULT '',
    device_name varchar(512) NOT NULL DEFAULT '',
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    CONSTRAINT external_login_states_created_at_expires_at_check
        CHECK (
            expires_at > created_at AND
            (consumed_at IS NULL OR (consumed_at >= created_at AND consumed_at < expires_at))
		),
	CONSTRAINT external_login_states_purpose_target_check CHECK (
		(purpose = 'reauthenticate' AND target_user_id IS NOT NULL AND audit_event_id IS NOT NULL AND
		 session_id IS NOT NULL AND session_credential_id IS NOT NULL AND external_identity_id IS NOT NULL AND
		 invitation_id IS NULL AND browser_authentication_transaction_id IS NULL) OR
		(session_id IS NULL AND session_credential_id IS NULL AND external_identity_id IS NULL AND (
		(purpose = 'mfa_recovery' AND target_user_id IS NOT NULL AND invitation_id IS NULL AND browser_authentication_transaction_id IS NULL AND audit_event_id IS NULL AND return_to='/account/security') OR
		(purpose = 'login' AND target_user_id IS NULL AND invitation_id IS NULL AND browser_authentication_transaction_id IS NULL AND audit_event_id IS NULL) OR
		(purpose = 'connect' AND target_user_id IS NOT NULL AND invitation_id IS NULL AND browser_authentication_transaction_id IS NULL AND audit_event_id IS NOT NULL) OR
		(purpose = 'invitation_admission' AND target_user_id IS NULL AND invitation_id IS NOT NULL AND browser_authentication_transaction_id IS NULL AND audit_event_id IS NULL) OR
		(purpose IN ('desktop_authorization', 'desktop_reauthentication') AND target_user_id IS NULL AND invitation_id IS NULL AND browser_authentication_transaction_id IS NOT NULL AND audit_event_id IS NULL)))
	)
);

CREATE UNIQUE INDEX external_login_states_state_hash_key
    ON external_login_states (state_hash);

CREATE INDEX external_login_states_expires_at_idx
    ON external_login_states (expires_at);

CREATE TABLE browser_authentication_transactions (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    purpose varchar(32) NOT NULL CHECK (purpose IN ('desktop_authorization', 'desktop_reauthentication', 'invitation_acceptance')),
    state varchar(16) NOT NULL CHECK (state IN ('pending', 'bound', 'authenticated', 'code_issued', 'exchanged', 'completed', 'canceled', 'denied', 'expired')),
    institution_id varchar(26) NOT NULL REFERENCES institutions(id),
    issuer varchar(2048) NOT NULL,
    invitation_id varchar(26) REFERENCES invitations(id),
    handle_hash char(64),
    browser_proof_hash char(64),
    invitation_claim_hash char(64),
    state_hash char(64),
    callback_url text,
    code_challenge varchar(128),
    expected_authentication_method varchar(64) NOT NULL,
    expected_provider_id varchar(64),
    client_type varchar(32) NOT NULL CHECK (client_type IN ('desktop', 'web')),
    device_id varchar(128) NOT NULL DEFAULT '',
    device_name varchar(512) NOT NULL DEFAULT '',
    proposed_public_jwk jsonb,
    proposed_key_thumbprint varchar(43),
    desktop_release varchar(64),
    desktop_build_id varchar(128),
    desktop_platform varchar(32),
    desktop_architecture varchar(32),
    desktop_realtime_protocol integer,
    expires_at timestamptz NOT NULL,
    user_id varchar(26) REFERENCES users(id),
    authentication_method varchar(64),
    password_credential_id varchar(26) REFERENCES password_credentials(id),
    password_credential_revision bigint,
    authentication_provider_id varchar(64),
	external_identity_id varchar(26) REFERENCES external_identities(id),
    authentication_strength varchar(32),
    authenticated_at timestamptz,
    mfa_completed_at timestamptz,
    code_hash char(64),
    code_expires_at timestamptz,
    canceled_at timestamptz,
    denied_at timestamptz,
    denial_reason varchar(48) CHECK (denial_reason IN ('active_attempt_session_lock', 'account_mismatch')),
    exchanged_at timestamptz,
    completed_at timestamptz,
    expired_at timestamptz,
    -- Desktop reauthentication refreshes primary proof on this exact live
    -- Desktop Session; only that Session's registered key may complete it.
    session_id varchar(26) REFERENCES sessions(id) ON DELETE CASCADE,
    desktop_registration_id varchar(26) REFERENCES desktop_registrations(id),
    dpop_key_thumbprint varchar(43),
    CONSTRAINT browser_authentication_transactions_desktop_session_check CHECK (
        (purpose = 'desktop_reauthentication') = (session_id IS NOT NULL) AND
        (purpose = 'desktop_reauthentication') = (desktop_registration_id IS NOT NULL) AND
        (purpose = 'desktop_reauthentication') = (dpop_key_thumbprint IS NOT NULL) AND
        (dpop_key_thumbprint IS NULL OR dpop_key_thumbprint ~ '^[A-Za-z0-9_-]{43}$')
    ),
    CONSTRAINT browser_authentication_transactions_password_proof_check CHECK (
        (authentication_method IS NOT DISTINCT FROM 'password' AND
         password_credential_id IS NOT NULL AND password_credential_revision IS NOT NULL AND password_credential_revision > 0) OR
        (authentication_method IS DISTINCT FROM 'password' AND
         password_credential_id IS NULL AND password_credential_revision IS NULL)
    ),
    CONSTRAINT browser_authentication_transactions_pa_3658da5d_canonical_check CHECK (
        password_credential_id IS NULL OR password_credential_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'
    ),
    CONSTRAINT browser_authentication_transactions_lifecycle_check CHECK (
        updated_at >= created_at AND expires_at > created_at AND expires_at <= created_at + interval '5 minutes'
    ),
    CONSTRAINT browser_authentication_transactions_expected_path_check CHECK (
        (purpose <> 'desktop_reauthentication' AND expected_authentication_method = '' AND expected_provider_id IS NULL) OR
        (purpose = 'desktop_reauthentication' AND (
         (expected_authentication_method = 'password' AND expected_provider_id IS NULL) OR
         (expected_authentication_method NOT IN ('', 'password') AND expected_provider_id IS NOT NULL)))
    ),
    CONSTRAINT browser_authentication_transactions_desktop_key_check CHECK (
        (purpose = 'desktop_authorization' AND state IN ('pending', 'bound', 'authenticated', 'code_issued') AND
         jsonb_typeof(proposed_public_jwk) = 'object' AND
         proposed_public_jwk - 'kty' - 'crv' - 'x' - 'y' = '{}'::jsonb AND
         proposed_public_jwk->>'kty' = 'EC' AND proposed_public_jwk->>'crv' = 'P-256' AND
         proposed_public_jwk->>'x' ~ '^[A-Za-z0-9_-]{43}$' AND proposed_public_jwk->>'y' ~ '^[A-Za-z0-9_-]{43}$' AND
         proposed_key_thumbprint ~ '^[A-Za-z0-9_-]{43}$' AND
         desktop_release IS NOT NULL AND desktop_build_id IS NOT NULL AND
         desktop_platform IN ('darwin', 'win32', 'linux') AND desktop_architecture IN ('arm64', 'x64') AND
         desktop_realtime_protocol > 0) OR
        ((purpose = 'desktop_authorization' AND state IN ('exchanged', 'canceled', 'denied', 'expired')) OR
         purpose IN ('invitation_acceptance', 'desktop_reauthentication')) AND
         proposed_public_jwk IS NULL AND proposed_key_thumbprint IS NULL AND desktop_release IS NULL AND
         desktop_build_id IS NULL AND desktop_platform IS NULL AND desktop_architecture IS NULL AND
         desktop_realtime_protocol IS NULL
    ),
    CONSTRAINT browser_authentication_transactions_state_shape_check CHECK (
      (purpose = 'desktop_authorization' AND client_type = 'desktop' AND invitation_id IS NULL AND
       invitation_claim_hash IS NULL AND completed_at IS NULL AND expected_authentication_method = '' AND expected_provider_id IS NULL AND (
        (state = 'pending' AND handle_hash IS NOT NULL AND browser_proof_hash IS NOT NULL AND
         state_hash IS NOT NULL AND callback_url IS NOT NULL AND code_challenge IS NOT NULL AND
         user_id IS NULL AND authentication_method IS NULL AND authentication_provider_id IS NULL AND external_identity_id IS NULL AND
         authentication_strength IS NULL AND authenticated_at IS NULL AND mfa_completed_at IS NULL AND code_hash IS NULL AND
         code_expires_at IS NULL AND canceled_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL AND expired_at IS NULL) OR
        (state = 'bound' AND handle_hash IS NULL AND browser_proof_hash IS NOT NULL AND
         state_hash IS NOT NULL AND callback_url IS NOT NULL AND code_challenge IS NOT NULL AND
         user_id IS NULL AND authentication_method IS NULL AND authentication_provider_id IS NULL AND external_identity_id IS NULL AND
         authentication_strength IS NULL AND authenticated_at IS NULL AND mfa_completed_at IS NULL AND code_hash IS NULL AND
         code_expires_at IS NULL AND canceled_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL AND expired_at IS NULL) OR
        (state = 'authenticated' AND handle_hash IS NULL AND browser_proof_hash IS NOT NULL AND
         state_hash IS NOT NULL AND callback_url IS NOT NULL AND code_challenge IS NOT NULL AND
         user_id IS NOT NULL AND authentication_method IS NOT NULL AND
         ((authentication_method = 'password' AND authentication_provider_id IS NULL AND external_identity_id IS NULL) OR
          (authentication_method <> 'password' AND authentication_provider_id IS NOT NULL AND external_identity_id IS NOT NULL)) AND
         authentication_strength IN ('single_factor', 'multi_factor') AND authenticated_at IS NOT NULL AND
         ((authentication_strength = 'single_factor' AND mfa_completed_at IS NULL) OR
          (authentication_strength = 'multi_factor' AND mfa_completed_at BETWEEN authenticated_at AND updated_at)) AND
         code_hash IS NULL AND code_expires_at IS NULL AND canceled_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND
         exchanged_at IS NULL AND expired_at IS NULL) OR
        (state = 'code_issued' AND handle_hash IS NULL AND browser_proof_hash IS NULL AND
         state_hash IS NOT NULL AND callback_url IS NOT NULL AND code_challenge IS NOT NULL AND
         user_id IS NOT NULL AND authentication_method IS NOT NULL AND
         ((authentication_method = 'password' AND authentication_provider_id IS NULL AND external_identity_id IS NULL) OR
          (authentication_method <> 'password' AND authentication_provider_id IS NOT NULL AND external_identity_id IS NOT NULL)) AND
         authentication_strength IN ('single_factor', 'multi_factor') AND authenticated_at IS NOT NULL AND
         ((authentication_strength = 'single_factor' AND mfa_completed_at IS NULL) OR
          (authentication_strength = 'multi_factor' AND mfa_completed_at BETWEEN authenticated_at AND updated_at)) AND
         code_hash IS NOT NULL AND code_expires_at > updated_at AND
         code_expires_at <= LEAST(expires_at, updated_at + interval '1 minute') AND
         canceled_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL AND expired_at IS NULL) OR
        (state = 'canceled' AND handle_hash IS NULL AND browser_proof_hash IS NULL AND
         state_hash IS NULL AND callback_url IS NULL AND code_challenge IS NULL AND
         user_id IS NULL AND authentication_method IS NULL AND authentication_provider_id IS NULL AND external_identity_id IS NULL AND
         authentication_strength IS NULL AND authenticated_at IS NULL AND mfa_completed_at IS NULL AND code_hash IS NULL AND
         code_expires_at IS NULL AND canceled_at = updated_at AND denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL AND expired_at IS NULL) OR
        (state = 'denied' AND handle_hash IS NULL AND browser_proof_hash IS NULL AND
         state_hash IS NULL AND callback_url IS NULL AND code_challenge IS NULL AND
         user_id IS NULL AND authentication_method IS NULL AND authentication_provider_id IS NULL AND external_identity_id IS NULL AND
         authentication_strength IS NULL AND authenticated_at IS NULL AND mfa_completed_at IS NULL AND code_hash IS NULL AND
         code_expires_at IS NULL AND canceled_at IS NULL AND denied_at = updated_at AND denial_reason = 'active_attempt_session_lock' AND
         exchanged_at IS NULL AND expired_at IS NULL) OR
        (state = 'exchanged' AND handle_hash IS NULL AND browser_proof_hash IS NULL AND
         state_hash IS NULL AND callback_url IS NULL AND code_challenge IS NULL AND
         user_id IS NOT NULL AND authentication_method IS NOT NULL AND
         ((authentication_method = 'password' AND authentication_provider_id IS NULL AND external_identity_id IS NULL) OR
          (authentication_method <> 'password' AND authentication_provider_id IS NOT NULL AND external_identity_id IS NOT NULL)) AND
         authentication_strength IN ('single_factor', 'multi_factor') AND authenticated_at IS NOT NULL AND
         ((authentication_strength = 'single_factor' AND mfa_completed_at IS NULL) OR
          (authentication_strength = 'multi_factor' AND mfa_completed_at BETWEEN authenticated_at AND updated_at)) AND
         code_hash IS NULL AND code_expires_at IS NULL AND canceled_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND
         exchanged_at = updated_at AND expired_at IS NULL) OR
        (state = 'expired' AND handle_hash IS NULL AND browser_proof_hash IS NULL AND
         state_hash IS NULL AND callback_url IS NULL AND code_challenge IS NULL AND code_hash IS NULL AND
         code_expires_at IS NULL AND canceled_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL AND
         expired_at = updated_at AND updated_at <= expires_at AND
		 ((user_id IS NULL AND authentication_method IS NULL AND authentication_provider_id IS NULL AND external_identity_id IS NULL AND
		   authentication_strength IS NULL AND authenticated_at IS NULL AND mfa_completed_at IS NULL AND updated_at = expires_at) OR
          (user_id IS NOT NULL AND authentication_method IS NOT NULL AND
           ((authentication_method = 'password' AND authentication_provider_id IS NULL AND external_identity_id IS NULL) OR
            (authentication_method <> 'password' AND authentication_provider_id IS NOT NULL AND external_identity_id IS NOT NULL)) AND
           authentication_strength IN ('single_factor', 'multi_factor') AND authenticated_at IS NOT NULL AND
           ((authentication_strength = 'single_factor' AND mfa_completed_at IS NULL) OR
            (authentication_strength = 'multi_factor' AND mfa_completed_at BETWEEN authenticated_at AND updated_at))))
        ))) OR
      (purpose = 'desktop_reauthentication' AND client_type = 'desktop' AND invitation_id IS NULL AND
       invitation_claim_hash IS NULL AND completed_at IS NULL AND user_id IS NOT NULL AND
       authentication_strength IS NULL AND
       (mfa_completed_at IS NULL OR (authenticated_at IS NOT NULL AND mfa_completed_at BETWEEN authenticated_at AND updated_at)) AND (
        (state IN ('pending', 'bound') AND (handle_hash IS NOT NULL) = (state = 'pending') AND browser_proof_hash IS NOT NULL AND
         state_hash IS NOT NULL AND callback_url IS NOT NULL AND code_challenge IS NOT NULL AND
         authentication_method IS NULL AND authentication_provider_id IS NULL AND external_identity_id IS NULL AND
         authenticated_at IS NULL AND code_hash IS NULL AND code_expires_at IS NULL AND canceled_at IS NULL AND
         denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL AND expired_at IS NULL) OR
        (state IN ('authenticated', 'code_issued') AND handle_hash IS NULL AND
         (browser_proof_hash IS NOT NULL) = (state = 'authenticated') AND
         state_hash IS NOT NULL AND callback_url IS NOT NULL AND code_challenge IS NOT NULL AND
         authentication_method = expected_authentication_method AND
         authentication_provider_id IS NOT DISTINCT FROM expected_provider_id AND
         ((authentication_method = 'password' AND external_identity_id IS NULL) OR
          (authentication_method <> 'password' AND external_identity_id IS NOT NULL)) AND
         authenticated_at IS NOT NULL AND authenticated_at <= updated_at AND
         ((state = 'authenticated' AND code_hash IS NULL AND code_expires_at IS NULL) OR
          (state = 'code_issued' AND code_hash IS NOT NULL AND code_expires_at > updated_at AND
           code_expires_at <= LEAST(expires_at, updated_at + interval '1 minute'))) AND
         canceled_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL AND expired_at IS NULL) OR
        (state IN ('exchanged', 'canceled', 'denied', 'expired') AND handle_hash IS NULL AND browser_proof_hash IS NULL AND
         state_hash IS NULL AND callback_url IS NULL AND code_challenge IS NULL AND code_hash IS NULL AND code_expires_at IS NULL AND (
          (state = 'exchanged' AND exchanged_at = updated_at AND authenticated_at IS NOT NULL AND
           canceled_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND expired_at IS NULL) OR
          (state = 'canceled' AND canceled_at = updated_at AND authentication_method IS NULL AND
           authentication_provider_id IS NULL AND external_identity_id IS NULL AND authenticated_at IS NULL AND
           denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL AND expired_at IS NULL) OR
          (state = 'denied' AND denied_at = updated_at AND denial_reason = 'account_mismatch' AND authentication_method IS NULL AND
           authentication_provider_id IS NULL AND external_identity_id IS NULL AND authenticated_at IS NULL AND
           canceled_at IS NULL AND exchanged_at IS NULL AND expired_at IS NULL) OR
          (state = 'expired' AND expired_at = updated_at AND updated_at <= expires_at AND
           canceled_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL))))) OR
      (purpose = 'invitation_acceptance' AND client_type = 'web' AND invitation_id IS NOT NULL AND
       state_hash IS NULL AND callback_url IS NULL AND code_challenge IS NULL AND
       expected_authentication_method = '' AND expected_provider_id IS NULL AND device_id = '' AND device_name = '' AND
       authentication_method IS NULL AND authentication_provider_id IS NULL AND external_identity_id IS NULL AND
       authentication_strength IS NULL AND authenticated_at IS NULL AND mfa_completed_at IS NULL AND
       code_hash IS NULL AND code_expires_at IS NULL AND denied_at IS NULL AND denial_reason IS NULL AND exchanged_at IS NULL AND (
        (state = 'pending' AND handle_hash IS NOT NULL AND browser_proof_hash IS NOT NULL AND invitation_claim_hash IS NOT NULL AND
         user_id IS NULL AND canceled_at IS NULL AND completed_at IS NULL AND expired_at IS NULL) OR
        (state = 'completed' AND handle_hash IS NULL AND browser_proof_hash IS NULL AND invitation_claim_hash IS NULL AND
         user_id IS NOT NULL AND canceled_at IS NULL AND completed_at = updated_at AND expired_at IS NULL) OR
        (state = 'canceled' AND handle_hash IS NULL AND browser_proof_hash IS NULL AND invitation_claim_hash IS NULL AND
         user_id IS NULL AND canceled_at = updated_at AND completed_at IS NULL AND expired_at IS NULL) OR
        (state = 'expired' AND handle_hash IS NULL AND browser_proof_hash IS NULL AND invitation_claim_hash IS NULL AND
         user_id IS NULL AND canceled_at IS NULL AND completed_at IS NULL AND expired_at = updated_at AND updated_at = expires_at)
       ))
    )
);

ALTER TABLE external_login_states
    ADD CONSTRAINT external_login_states_browser_authentication_transaction_fkey
    FOREIGN KEY (browser_authentication_transaction_id) REFERENCES browser_authentication_transactions(id);

CREATE UNIQUE INDEX browser_authentication_transactions_handle_hash_key
    ON browser_authentication_transactions (handle_hash) WHERE handle_hash IS NOT NULL;
CREATE UNIQUE INDEX browser_authentication_transactions_code_hash_key
    ON browser_authentication_transactions (code_hash) WHERE code_hash IS NOT NULL;
CREATE INDEX browser_authentication_transactions_expiry_idx
	ON browser_authentication_transactions (expires_at, id)
	WHERE state IN ('pending', 'bound', 'authenticated', 'code_issued');
CREATE INDEX browser_authentication_transactions_code_expiry_idx
	ON browser_authentication_transactions (code_expires_at, id)
	WHERE state = 'code_issued';
CREATE INDEX browser_authentication_transactions_terminal_retention_idx
    ON browser_authentication_transactions (updated_at, id)
    WHERE state IN ('canceled', 'denied', 'exchanged', 'completed', 'expired');

-- ---------------------------------------------------------------------------
-- Authorization audit and installation marker
-- ---------------------------------------------------------------------------

CREATE TABLE audit_events (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    actor_id varchar(26) REFERENCES users(id),
    session_id varchar(26) REFERENCES sessions(id),
    -- The User whose account the event concerns, when there is one. A User
    -- resource is always its own subject; Role Bindings, Class and Academic
    -- Unit membership, and self-service actions recorded against the
    -- Institution name the User here so their own history can find them.
    subject_user_id varchar(26) REFERENCES users(id),
    action varchar(128) NOT NULL,
    resource_type varchar(32) NOT NULL
        CHECK (resource_type IN ('institution', 'academic_unit', 'programme', 'programme_level', 'academic_period', 'class', 'user', 'exam', 'exam_sitting', 'submission', 'mail_delivery')),
    resource_id varchar(26) NOT NULL,
    scope_type varchar(32) NOT NULL
        CHECK (scope_type IN ('institution', 'academic_unit', 'class')),
    scope_id varchar(26) NOT NULL,
    status varchar(16) NOT NULL CHECK (status IN ('attempt', 'success', 'fail')),
    request_id varchar(128) NOT NULL DEFAULT '',
    node_id varchar(128) NOT NULL,
    client_type varchar(32) NOT NULL DEFAULT '',
    authentication_method varchar(64) NOT NULL DEFAULT '',
    ip_address varchar(64) NOT NULL DEFAULT '',
    user_agent varchar(512) NOT NULL DEFAULT '',
    error_code varchar(128) NOT NULL DEFAULT '',
    parameters jsonb,
    prior_state jsonb,
    result jsonb,
    CONSTRAINT audit_events_lifecycle_check CHECK (updated_at >= created_at),
    CONSTRAINT audit_events_user_subject_check
        CHECK (resource_type <> 'user' OR subject_user_id IS NOT DISTINCT FROM resource_id)
);

CREATE TABLE external_second_factor_states (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    purpose varchar(32) NOT NULL CHECK (purpose IN ('login', 'desktop_authorization', 'desktop_reauthentication')),
    user_id varchar(26) NOT NULL REFERENCES users(id),
    external_identity_id varchar(26) REFERENCES external_identities(id),
    provider varchar(64) NOT NULL,
    authentication_method varchar(64) NOT NULL CHECK (authentication_method <> ''),
    browser_authentication_transaction_id varchar(26),
    binding_hash char(64) NOT NULL CHECK (binding_hash ~ '^[0-9a-f]{64}$'),
    authentication_generation bigint NOT NULL CHECK (authentication_generation >= 0),
    primary_authenticated_at timestamptz NOT NULL,
    return_to varchar(2048) NOT NULL,
    client_type varchar(32) NOT NULL CHECK (client_type IN ('web', 'desktop')),
    device_id varchar(128) NOT NULL DEFAULT '',
    device_name varchar(512) NOT NULL DEFAULT '',
    audit_event_id varchar(26) REFERENCES audit_events(id),
    external_login_state_id varchar(26) REFERENCES external_login_states(id),
    password_credential_id varchar(26) REFERENCES password_credentials(id),
    password_credential_revision bigint,
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    CHECK (expires_at > created_at AND updated_at >= created_at AND
        (consumed_at IS NULL OR (consumed_at >= created_at AND consumed_at < expires_at))),
    CHECK ((authentication_method = 'password' AND purpose = 'desktop_reauthentication' AND provider = '' AND
        external_identity_id IS NULL AND password_credential_id IS NOT NULL AND
        password_credential_revision IS NOT NULL AND password_credential_revision > 0) OR
        (authentication_method <> 'password' AND provider <> '' AND external_identity_id IS NOT NULL AND
         password_credential_id IS NULL AND password_credential_revision IS NULL)),
    CHECK ((purpose = 'login' AND client_type = 'web' AND external_login_state_id IS NOT NULL AND
         browser_authentication_transaction_id IS NULL) OR
        (purpose <> 'login' AND client_type = 'desktop' AND external_login_state_id IS NULL AND
         browser_authentication_transaction_id IS NOT NULL AND
         browser_authentication_transaction_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$')),
    CHECK ((purpose = 'desktop_reauthentication') = (audit_event_id IS NULL))
);

CREATE UNIQUE INDEX external_second_factor_states_binding_idx
    ON external_second_factor_states (binding_hash) WHERE consumed_at IS NULL;
CREATE INDEX external_second_factor_states_expiry_idx ON external_second_factor_states (expires_at);
CREATE INDEX external_second_factor_states_user_idx ON external_second_factor_states (user_id);
CREATE INDEX external_second_factor_states_identity_idx
    ON external_second_factor_states (external_identity_id) WHERE external_identity_id IS NOT NULL;
CREATE INDEX external_second_factor_states_transaction_idx
    ON external_second_factor_states (browser_authentication_transaction_id) WHERE consumed_at IS NULL;
CREATE INDEX external_second_factor_states_audit_idx
    ON external_second_factor_states (audit_event_id) WHERE audit_event_id IS NOT NULL;
CREATE INDEX external_second_factor_states_login_state_idx
    ON external_second_factor_states (external_login_state_id) WHERE external_login_state_id IS NOT NULL;
CREATE INDEX external_second_factor_states_password_idx
    ON external_second_factor_states (password_credential_id) WHERE password_credential_id IS NOT NULL;


CREATE INDEX audit_events_created_at_id_idx ON audit_events (created_at DESC, id DESC);
-- An audit page counts how often each event repeated in the ten minutes up to
-- it: the same actor, action and resource.
CREATE INDEX audit_events_repeat_idx
    ON audit_events (actor_id, action, resource_type, resource_id, created_at)
    WHERE actor_id IS NOT NULL;
CREATE INDEX audit_events_actor_id_created_at_id_idx
    ON audit_events (actor_id, created_at DESC, id DESC)
    WHERE actor_id IS NOT NULL;
CREATE INDEX audit_events_subject_user_id_created_at_id_idx
    ON audit_events (subject_user_id, created_at DESC, id DESC)
    WHERE subject_user_id IS NOT NULL;
CREATE INDEX audit_events_action_created_at_id_idx
    ON audit_events (action, created_at DESC, id DESC);
CREATE INDEX audit_events_resource_type_resource_id_created_at_id_idx
    ON audit_events (resource_type, resource_id, created_at DESC, id DESC);
CREATE INDEX audit_events_status_created_at_id_idx
    ON audit_events (created_at, id) WHERE status = 'attempt';
-- Retention retirement deletes the retry outcomes of one Attempt, Workspace,
-- Submission or delivery stream through the identities their audit results
-- record. Each key is indexed only where present.
CREATE INDEX audit_events_result_exam_attempt_id_idx
    ON audit_events ((result->>'exam_attempt_id')) WHERE (result->>'exam_attempt_id') IS NOT NULL;
CREATE INDEX audit_events_result_workspace_id_idx
    ON audit_events ((result->>'workspace_id')) WHERE (result->>'workspace_id') IS NOT NULL;
CREATE INDEX audit_events_result_exam_attempt_workspace_id_idx
    ON audit_events ((result->>'exam_attempt_workspace_id')) WHERE (result->>'exam_attempt_workspace_id') IS NOT NULL;
CREATE INDEX audit_events_result_exam_submission_id_idx
    ON audit_events ((result->>'exam_submission_id')) WHERE (result->>'exam_submission_id') IS NOT NULL;
CREATE INDEX audit_events_result_stream_id_idx
    ON audit_events ((result->>'stream_id')) WHERE (result->>'stream_id') IS NOT NULL;
CREATE INDEX audit_events_result_source_session_id_idx
    ON audit_events ((result->>'source_session_id')) WHERE (result->>'source_session_id') IS NOT NULL;
-- PostgreSQL does not estimate from partial expression indexes, so the same
-- expressions carry statistics that keep these lookups on their indexes.
CREATE STATISTICS audit_events_result_identity_stats
    ON (result->>'exam_attempt_id'), (result->>'workspace_id'), (result->>'exam_attempt_workspace_id'),
       (result->>'exam_submission_id'), (result->>'stream_id'), (result->>'source_session_id')
    FROM audit_events;

ALTER TABLE external_login_states
    ADD CONSTRAINT external_login_states_audit_event_id_fkey
    FOREIGN KEY (audit_event_id) REFERENCES audit_events(id);

-- The manager's private reason is retained separately from the immutable
-- candidate-safe Submission. It is written once by the same transaction and
-- cannot become an integrity or grading judgment.
CREATE TABLE exam_attempt_manager_end_actions (
    submission_id varchar(26) PRIMARY KEY REFERENCES exam_submissions(id),
    exam_attempt_id varchar(26) NOT NULL UNIQUE REFERENCES exam_attempts(id),
    actor_user_id varchar(26) NOT NULL REFERENCES users(id),
    private_reason text NOT NULL,
    audit_event_id varchar(26) NOT NULL UNIQUE REFERENCES audit_events(id),
    ended_at timestamptz NOT NULL,
    CONSTRAINT exam_attempt_manager_end_actions_reason_check CHECK (
        private_reason = btrim(private_reason) AND char_length(private_reason) BETWEEN 1 AND 1000 AND
        octet_length(private_reason) <= 4000
    )
);

CREATE TABLE exam_sitting_private_actions (
    audit_event_id varchar(26) PRIMARY KEY REFERENCES audit_events(id),
    exam_sitting_id varchar(26) NOT NULL REFERENCES exam_sittings(id),
    actor_user_id varchar(26) NOT NULL REFERENCES users(id),
    action_code varchar(32) NOT NULL CHECK (action_code IN (
        'manager_canceled', 'manager_paused', 'manager_resumed', 'manager_extended', 'manager_closed'
    )),
    private_reason text NOT NULL,
    created_at timestamptz NOT NULL,
    sitting_revision bigint NOT NULL CHECK (sitting_revision > 1),
    UNIQUE (exam_sitting_id, sitting_revision),
    CONSTRAINT exam_sitting_private_actions_reason_check CHECK (
        private_reason = btrim(private_reason) AND
        char_length(private_reason) BETWEEN 1 AND 1000 AND
        octet_length(private_reason) <= 4000
    )
);

CREATE FUNCTION reject_exam_sitting_private_action_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'Exam Sitting private action provenance is append-only' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER exam_sitting_private_actions_append_only
    BEFORE UPDATE OR DELETE ON exam_sitting_private_actions
    FOR EACH ROW EXECUTE FUNCTION reject_exam_sitting_private_action_mutation();

CREATE TABLE exam_sitting_live_corrections (
    audit_event_id varchar(26) PRIMARY KEY REFERENCES audit_events(id),
    exam_id varchar(26) NOT NULL,
    exam_sitting_id varchar(26) NOT NULL,
    previous_revision_id varchar(26) NOT NULL,
    correction_revision_id varchar(26) NOT NULL,
    actor_user_id varchar(26) NOT NULL REFERENCES users(id),
    private_reason text NOT NULL,
    effective_at timestamptz NOT NULL,
    sitting_revision bigint NOT NULL CHECK (sitting_revision > 1),
    UNIQUE (exam_sitting_id, sitting_revision),
    CONSTRAINT exam_sitting_live_corrections_sitting_fkey
        FOREIGN KEY (exam_id, exam_sitting_id) REFERENCES exam_sittings(exam_id, id),
    CONSTRAINT exam_sitting_live_corrections_previous_fkey
        FOREIGN KEY (exam_id, previous_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT exam_sitting_live_corrections_correction_fkey
        FOREIGN KEY (exam_id, correction_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT exam_sitting_live_corrections_distinct_revision_check
        CHECK (previous_revision_id <> correction_revision_id),
    CONSTRAINT exam_sitting_live_corrections_reason_check CHECK (
        private_reason = btrim(private_reason) AND
        char_length(private_reason) BETWEEN 1 AND 1000 AND
        octet_length(private_reason) <= 4000
    )
);

CREATE TRIGGER exam_sitting_live_corrections_append_only
    BEFORE UPDATE OR DELETE ON exam_sitting_live_corrections
    FOR EACH ROW EXECUTE FUNCTION reject_exam_sitting_private_action_mutation();

CREATE TABLE exam_attempt_correction_acknowledgements (
    exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
    exam_id varchar(26) NOT NULL,
    exam_sitting_id varchar(26) NOT NULL,
    correction_revision_id varchar(26) NOT NULL,
    current_revision_id varchar(26) NOT NULL,
    audit_event_id varchar(26) NOT NULL UNIQUE REFERENCES audit_events(id),
    acknowledged_at timestamptz NOT NULL,
    PRIMARY KEY (exam_attempt_id, correction_revision_id),
    CONSTRAINT exam_attempt_correction_ack_revision_fkey
        FOREIGN KEY (exam_id, correction_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT exam_attempt_correction_ack_current_revision_fkey
        FOREIGN KEY (exam_id, current_revision_id) REFERENCES exam_revisions(exam_id, id),
    CONSTRAINT exam_attempt_correction_ack_sitting_fkey
        FOREIGN KEY (exam_id, exam_sitting_id) REFERENCES exam_sittings(exam_id, id)
);

CREATE INDEX exam_attempt_correction_ack_sitting_attempt_idx
    ON exam_attempt_correction_acknowledgements (exam_sitting_id, exam_attempt_id, correction_revision_id);

CREATE TRIGGER exam_attempt_correction_acknowledgements_append_only
    BEFORE UPDATE OR DELETE ON exam_attempt_correction_acknowledgements
    FOR EACH ROW EXECUTE FUNCTION reject_exam_sitting_private_action_mutation();

CREATE TABLE command_outcomes (
    user_id varchar(26) NOT NULL REFERENCES users(id),
    operation varchar(128) NOT NULL,
    key_digest bytea NOT NULL CHECK (octet_length(key_digest) = 32),
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    outcome jsonb NOT NULL CHECK (octet_length(outcome::text) <= 65536),
    batch_group_digest bytea CHECK (batch_group_digest IS NULL OR octet_length(batch_group_digest) = 32),
    duplicate_of_key_digest bytea CHECK (duplicate_of_key_digest IS NULL OR octet_length(duplicate_of_key_digest) = 32),
    original_audit_event_id varchar(26) REFERENCES audit_events(id),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    CONSTRAINT command_outcomes_audit_required_check CHECK (
        original_audit_event_id IS NOT NULL OR operation = 'user_settings.replace'
    ),
    PRIMARY KEY (user_id, operation, key_digest),
    CONSTRAINT command_outcomes_lifecycle_check CHECK (expires_at > created_at),
    CONSTRAINT command_outcomes_batch_duplicate_check CHECK (
        duplicate_of_key_digest IS NULL OR batch_group_digest IS NOT NULL
    ),
    CONSTRAINT command_outcomes_operation_check
        CHECK (operation ~ '^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$')
);

CREATE INDEX command_outcomes_expires_at_idx
    ON command_outcomes (expires_at, user_id, operation);

CREATE INDEX command_outcomes_original_audit_event_idx
    ON command_outcomes (original_audit_event_id) WHERE original_audit_event_id IS NOT NULL;

-- Attempt Workspace object reclaim and cleanup ask whether a retained batch
-- outcome still protects an object. Without this every check scans every
-- retained batch outcome.
CREATE INDEX command_outcomes_workspace_objects_idx
    ON command_outcomes USING gin ((outcome->'o'))
    WHERE operation = 'exam.attempt.workspace.batch';

ALTER TABLE exam_starter_workspace_objects
    ADD CONSTRAINT exam_starter_workspace_objects_retirement_fkey
    FOREIGN KEY (retired_by_audit_event_id) REFERENCES audit_events(id);

ALTER TABLE exam_attempt_workspace_objects
    ADD CONSTRAINT exam_attempt_workspace_objects_retirement_fkey
    FOREIGN KEY (retired_by_audit_event_id) REFERENCES audit_events(id);

CREATE TABLE access_policies (
    singleton smallint PRIMARY KEY CHECK (singleton = 1),
    id varchar(26) NOT NULL UNIQUE,
    revision bigint NOT NULL CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    local_login_enabled boolean NOT NULL,
    public_registration_enabled boolean NOT NULL,
    invitation_admission_enabled boolean NOT NULL,
    invitation_local_credential_enabled boolean NOT NULL,
    desktop_authorization_enabled boolean NOT NULL,
    provider_admissions jsonb NOT NULL DEFAULT '{}'::jsonb,
    -- A role holder is any User with a current Role Binding at any scope.
    role_holder_mfa_required boolean NOT NULL DEFAULT false,
    -- Shorter idle and absolute Session lengths; NULL keeps the deployment
    -- default, which is also the ceiling the application enforces.
    session_idle_minutes integer CHECK (session_idle_minutes BETWEEN 1 AND 527040),
    session_absolute_minutes integer CHECK (session_absolute_minutes BETWEEN 1 AND 527040),
    CONSTRAINT access_policies_session_lengths_check CHECK (
        session_idle_minutes IS NULL OR session_absolute_minutes IS NULL OR
        session_idle_minutes <= session_absolute_minutes
    ),
    CONSTRAINT access_policies_lifecycle_check CHECK (updated_at >= created_at),
    CONSTRAINT access_policies_provider_admissions_check CHECK (
        jsonb_typeof(provider_admissions) = 'object' AND
        octet_length(provider_admissions::text) <= 16384
    )
);

CREATE TABLE retention_policies (
    institution_id varchar(26) PRIMARY KEY REFERENCES institutions(id),
    revision bigint NOT NULL CHECK (revision > 0),
    submission_retention_days integer NOT NULL CHECK (submission_retention_days BETWEEN 0 AND 36500),
    integrity_retention_days integer NOT NULL CHECK (integrity_retention_days BETWEEN 0 AND 36500),
    browser_activity_retention_days integer NOT NULL CHECK (browser_activity_retention_days BETWEEN 0 AND 36500),
    security_operational_retention_days integer NOT NULL CHECK (security_operational_retention_days BETWEEN 0 AND 36500),
    audit_retention_days integer NOT NULL CHECK (audit_retention_days BETWEEN 0 AND 36500),
    export_retention_days integer NOT NULL CHECK (export_retention_days BETWEEN 0 AND 7),
    deletion_grace_days integer NOT NULL CHECK (deletion_grace_days BETWEEN 0 AND 36500),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL CHECK (updated_at >= created_at),
    CONSTRAINT retention_policies_institution_id_canonical_check
        CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$')
);

CREATE TABLE desktop_compatibility_policies (
    singleton smallint PRIMARY KEY CHECK (singleton = 1),
    institution_id varchar(26) NOT NULL UNIQUE REFERENCES institutions(id),
    revision bigint NOT NULL CHECK (revision > 0),
    minimum_desktop_release varchar(64) NOT NULL,
    -- Each entry is {build_id, reason, revoked_at, revoked_by_user_id}.
    revoked_desktop_builds jsonb NOT NULL CHECK (
        jsonb_typeof(revoked_desktop_builds) = 'array' AND
        jsonb_array_length(revoked_desktop_builds) <= 256
    ),
    administrator_message varchar(2048) NOT NULL CHECK (
        char_length(administrator_message) <= 500 AND
        octet_length(administrator_message) <= 2048
    ),
	availability varchar(16) NOT NULL CHECK (availability IN ('ready','maintenance')),
	retry_at timestamptz NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL CHECK (updated_at >= created_at),
	CONSTRAINT desktop_compatibility_policies_retry_check CHECK (
		(availability = 'ready' AND retry_at IS NULL) OR availability = 'maintenance'
	),
    CONSTRAINT desktop_compatibility_policies_institution_id_canonical_check
        CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$')
);

CREATE TABLE plugin_settings (
    plugin_id varchar(64) PRIMARY KEY CHECK (plugin_id ~ '^[a-z][a-z0-9.-]{0,63}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    enabled boolean NOT NULL,
    settings jsonb NOT NULL CHECK (
        jsonb_typeof(settings) = 'object' AND
        octet_length(settings::text) <= 65536
    ),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL CHECK (updated_at >= created_at)
);

-- The administrator-managed recipes for assistant models and execution.
-- A profile is never edited or deleted: a change is a new profile and the old
-- one is retired, so a published Exam Revision always names a profile that
-- still exists. The name is unique among the profiles that are not retired.
CREATE TABLE assistant_profiles (
 id varchar(26) PRIMARY KEY CONSTRAINT assistant_profiles_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 name varchar(63) NOT NULL CHECK (name ~ '^[a-z][a-z0-9-]{0,62}$'),
 specification jsonb NOT NULL CHECK (jsonb_typeof(specification) = 'object' AND octet_length(specification::text) <= 16384),
 created_by_user_id varchar(26) NOT NULL REFERENCES users(id)
  CONSTRAINT assistant_profiles_created_by_user_id_canonical_check
  CHECK (created_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 created_at timestamptz NOT NULL,
 retired_at timestamptz CHECK (retired_at IS NULL OR retired_at >= created_at),
 revision bigint NOT NULL CHECK (revision > 0)
);
CREATE UNIQUE INDEX assistant_profiles_live_name_key ON assistant_profiles(name) WHERE retired_at IS NULL;
CREATE INDEX assistant_profiles_created_by_user_id_idx ON assistant_profiles(created_by_user_id);
CREATE FUNCTION guard_assistant_profile_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP = 'DELETE' THEN
  RAISE EXCEPTION 'assistant profiles are never deleted' USING ERRCODE = '55000';
 END IF;
 IF OLD.retired_at IS NOT NULL OR NEW.retired_at IS NULL OR NEW.revision <> OLD.revision + 1 OR
  ROW(NEW.id, NEW.name, NEW.specification, NEW.created_by_user_id, NEW.created_at) IS DISTINCT FROM
  ROW(OLD.id, OLD.name, OLD.specification, OLD.created_by_user_id, OLD.created_at) THEN
  RAISE EXCEPTION 'an assistant profile only retires' USING ERRCODE = '55000';
 END IF;
 RETURN NEW;
END;
$$;
CREATE TRIGGER assistant_profiles_guard BEFORE UPDATE OR DELETE ON assistant_profiles
 FOR EACH ROW EXECUTE FUNCTION guard_assistant_profile_mutation();

CREATE TABLE environment_profiles (
    id varchar(26) PRIMARY KEY CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    name varchar(63) NOT NULL CHECK (name ~ '^[a-z][a-z0-9-]{0,62}$'),
    image varchar(64) NOT NULL CHECK (image ~ '^[A-Za-z0-9._:-]{1,64}$'),
    cpu_millis bigint NOT NULL CHECK (cpu_millis BETWEEN 100 AND 64000),
    memory_bytes bigint NOT NULL CHECK (memory_bytes BETWEEN 134217728 AND 68719476736),
    disk_bytes bigint NOT NULL CHECK (disk_bytes BETWEEN 67108864 AND 274877906944),
    network varchar(16) NOT NULL CHECK (network IN ('none', 'allowlist')),
    idle_window_seconds integer NOT NULL CHECK (idle_window_seconds BETWEEN 60 AND 86400),
    max_terminals smallint NOT NULL CHECK (max_terminals BETWEEN 1 AND 8),
    created_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    created_at timestamptz NOT NULL,
    retired_at timestamptz CHECK (retired_at IS NULL OR retired_at >= created_at)
);
CREATE UNIQUE INDEX environment_profiles_live_name_key
    ON environment_profiles (name) WHERE retired_at IS NULL;
CREATE INDEX environment_profiles_created_by_user_id_idx ON environment_profiles (created_by_user_id);

CREATE FUNCTION guard_environment_profile_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'environment profiles are never deleted' USING ERRCODE = '55000';
    END IF;
    IF OLD.retired_at IS NOT NULL OR NEW.retired_at IS NULL OR
       ROW(NEW.id, NEW.name, NEW.image, NEW.cpu_millis, NEW.memory_bytes, NEW.disk_bytes, NEW.network,
           NEW.idle_window_seconds, NEW.max_terminals, NEW.created_by_user_id, NEW.created_at) IS DISTINCT FROM
       ROW(OLD.id, OLD.name, OLD.image, OLD.cpu_millis, OLD.memory_bytes, OLD.disk_bytes, OLD.network,
           OLD.idle_window_seconds, OLD.max_terminals, OLD.created_by_user_id, OLD.created_at) THEN
        RAISE EXCEPTION 'an environment profile only retires' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER environment_profiles_guard BEFORE UPDATE OR DELETE ON environment_profiles
    FOR EACH ROW EXECUTE FUNCTION guard_environment_profile_mutation();

CREATE TABLE access_policy_transitions (
    access_policy_id varchar(26) NOT NULL REFERENCES access_policies(id) ON DELETE CASCADE,
    from_revision bigint NOT NULL CHECK (from_revision > 0),
    to_revision bigint NOT NULL CHECK (to_revision = from_revision + 1),
    actor_user_id varchar(26) NOT NULL REFERENCES users(id),
    changed_fields text[] NOT NULL,
    changed_at timestamptz NOT NULL,
    outcome varchar(16) NOT NULL CHECK (outcome = 'applied'),
    PRIMARY KEY (access_policy_id, to_revision),
    UNIQUE (access_policy_id, from_revision),
    CONSTRAINT access_policy_transitions_changed_fields_check CHECK (
        cardinality(changed_fields) BETWEEN 1 AND 10 AND
        changed_fields <@ ARRAY[
            'local_login_enabled', 'public_registration_enabled',
            'invitation_admission_enabled', 'invitation_local_credential_enabled',
            'desktop_authorization_enabled', 'provider_admissions',
            'role_holder_mfa_required', 'session_idle_minutes', 'session_absolute_minutes',
            'revoke_existing_sessions'
        ]::text[]
    ),
    CONSTRAINT access_policy_transitions_access_policy_id_canonical_check
        CHECK (access_policy_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT access_policy_transitions_actor_user_id_canonical_check
        CHECK (actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$')
);

CREATE FUNCTION reject_access_policy_transition_update() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'access policy transitions are append-only';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER access_policy_transitions_append_only
    BEFORE UPDATE ON access_policy_transitions
    FOR EACH ROW EXECUTE FUNCTION reject_access_policy_transition_update();

CREATE TABLE installation_states (
    singleton smallint PRIMARY KEY CHECK (singleton = 1),
    initialized_at timestamptz NOT NULL,
    institution_id varchar(26) NOT NULL REFERENCES institutions(id),
    administrator_user_id varchar(26) NOT NULL REFERENCES users(id),
    access_policy_id varchar(26) NOT NULL REFERENCES access_policies(id),
    bootstrap_secret_digest bytea NOT NULL CHECK (octet_length(bootstrap_secret_digest) = 32),
    bootstrap_command_fingerprint bytea NOT NULL CHECK (octet_length(bootstrap_command_fingerprint) = 32),
    bootstrap_result jsonb NOT NULL CHECK (octet_length(bootstrap_result::text) <= 65536)
);

-- Offline host recovery commits its security-sensitive fact with the
-- credential/policy mutation. A later normal startup reconciles the pending
-- row into audit before jobs or network transports begin serving.
CREATE TABLE administrator_recovery_records (
    id varchar(26) PRIMARY KEY,
    created_at timestamptz NOT NULL,
    institution_id varchar(26) NOT NULL REFERENCES institutions(id),
    user_id varchar(26) NOT NULL REFERENCES users(id),
    local_login_enabled boolean NOT NULL,
    password_rotated boolean NOT NULL,
    mfa_reset boolean NOT NULL DEFAULT false,
    mfa_recovery_generation bigint,
    policy_from_revision bigint CHECK (policy_from_revision > 0),
    policy_to_revision bigint,
    reconciled_at timestamptz,
    audit_event_id varchar(26) UNIQUE REFERENCES audit_events(id),
    CONSTRAINT administrator_recovery_records_action_check
        CHECK ((mfa_reset AND NOT local_login_enabled AND NOT password_rotated) OR
            (NOT mfa_reset AND (local_login_enabled OR password_rotated))),
    CONSTRAINT administrator_recovery_records_mfa_check CHECK (
        (mfa_reset AND mfa_recovery_generation IS NOT NULL AND mfa_recovery_generation > 0) OR
        (NOT mfa_reset AND mfa_recovery_generation IS NULL)
    ),
    CONSTRAINT administrator_recovery_records_lifecycle_check CHECK (
        (reconciled_at IS NULL AND audit_event_id IS NULL) OR
        (reconciled_at IS NOT NULL AND audit_event_id IS NOT NULL AND reconciled_at >= created_at)
    ),
    CONSTRAINT administrator_recovery_records_policy_revision_check CHECK (
        (local_login_enabled AND policy_from_revision IS NOT NULL AND policy_to_revision = policy_from_revision + 1) OR
        (NOT local_login_enabled AND policy_from_revision IS NULL AND policy_to_revision IS NULL)
    ),
    CONSTRAINT administrator_recovery_records_id_canonical_check
        CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT administrator_recovery_records_institution_id_canonical_check
        CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT administrator_recovery_records_user_id_canonical_check
        CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT administrator_recovery_records_audit_event_id_canonical_check
        CHECK (audit_event_id IS NULL OR audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$')
);

CREATE UNIQUE INDEX administrator_recovery_records_one_pending_idx
    ON administrator_recovery_records ((1)) WHERE reconciled_at IS NULL;

-- ---------------------------------------------------------------------------
-- Cluster bootstrap discovery (disposable leases; not a message bus)
-- ---------------------------------------------------------------------------

-- Every backend, including the single-node local backend, holds this
-- PostgreSQL-clocked lease while it may serve. Offline administrator recovery
-- shares a transaction fence with lease renewal and fails while any row is
-- unexpired.
CREATE TABLE serving_node_leases (
    node_id varchar(128) PRIMARY KEY,
    lease_id varchar(26) NOT NULL UNIQUE,
    updated_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    CONSTRAINT serving_node_leases_node_id_check
        CHECK (char_length(btrim(node_id)) > 0),
    CONSTRAINT serving_node_leases_lease_id_canonical_check
        CHECK (lease_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT serving_node_leases_lifetime_check
        CHECK (expires_at > updated_at)
);

CREATE INDEX serving_node_leases_expires_at_node_id_idx
    ON serving_node_leases (expires_at, node_id);

CREATE TABLE cluster_discovery_nodes (
    node_id varchar(128) PRIMARY KEY,
    advertise_address varchar(512) NOT NULL,
    server_version varchar(128) NOT NULL,
    protocol_min integer NOT NULL,
    protocol_max integer NOT NULL,
    expires_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CONSTRAINT cluster_discovery_nodes_protocol_range_check
        CHECK (protocol_min > 0 AND protocol_max >= protocol_min),
    CONSTRAINT cluster_discovery_nodes_lifetime_check
        CHECK (expires_at > updated_at),
    CONSTRAINT cluster_discovery_nodes_advertise_address_check
        CHECK (char_length(btrim(advertise_address)) > 0)
);

CREATE INDEX cluster_discovery_nodes_expires_at_node_id_idx
    ON cluster_discovery_nodes (expires_at, node_id);

-- ---------------------------------------------------------------------------
-- Canonical entity identifiers
-- ---------------------------------------------------------------------------

-- PostgreSQL varchar(26) limits length but does not enforce Proctor's exact
-- 26-character z-base-32 representation. Keep that durable invariant in the
-- pre-release baseline alongside the relationships it protects.

ALTER TABLE institutions
    ADD CONSTRAINT institutions_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE invitations
    ADD CONSTRAINT invitations_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_class_id_canonical_check
    CHECK (class_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_academic_period_id_canonical_check
    CHECK (academic_period_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_academic_unit_id_canonical_check
    CHECK (academic_unit_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_role_id_canonical_check
    CHECK (role_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_inviter_user_id_canonical_check
    CHECK (inviter_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_scope_id_canonical_check
    CHECK (scope_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_accepted_user_id_canonical_check
    CHECK (accepted_user_id IS NULL OR accepted_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_accepted_affiliation_id_canonical_check
    CHECK (accepted_affiliation_id IS NULL OR accepted_affiliation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_accepted_class_member_id_canonical_check
    CHECK (accepted_class_member_id IS NULL OR accepted_class_member_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_accepted_academic_unit_member_id_canonical_check
    CHECK (accepted_academic_unit_member_id IS NULL OR accepted_academic_unit_member_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT invitations_accepted_role_binding_id_canonical_check
    CHECK (accepted_role_binding_id IS NULL OR accepted_role_binding_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE onboarding_imports
    ADD CONSTRAINT onboarding_imports_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_imports_scope_id_canonical_check
    CHECK (scope_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_imports_source_period_id_canonical_check
    CHECK (source_period_id IS NULL OR source_period_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_imports_source_class_id_canonical_check
    CHECK (source_class_id IS NULL OR source_class_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_imports_destination_period_id_canonical_check
    CHECK (destination_period_id IS NULL OR destination_period_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_imports_destination_class_id_canonical_check
    CHECK (destination_class_id IS NULL OR destination_class_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_imports_role_id_canonical_check
    CHECK (role_id IS NULL OR role_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_imports_actor_user_id_canonical_check
    CHECK (actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_imports_parse_job_id_canonical_check
    CHECK (parse_job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_imports_execution_job_id_canonical_check
    CHECK (execution_job_id IS NULL OR execution_job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE onboarding_import_rows
    ADD CONSTRAINT onboarding_import_rows_import_id_canonical_check
    CHECK (import_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_import_rows_scope_id_canonical_check
    CHECK (scope_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_import_rows_role_id_canonical_check
    CHECK (role_id IS NULL OR role_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_import_rows_user_id_canonical_check
    CHECK (user_id IS NULL OR user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_import_rows_relationship_ref_canonical_check
    CHECK (relationship_ref IS NULL OR relationship_ref ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_import_rows_destination_rel_3204ac11_canonical_check
    CHECK (destination_relationship_ref IS NULL OR destination_relationship_ref ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_import_rows_invitation_id_canonical_check
    CHECK (invitation_id IS NULL OR invitation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT onboarding_import_rows_result_ref_canonical_check
    CHECK (result_ref IS NULL OR result_ref ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE mail_occurrences
    ADD CONSTRAINT mail_occurrences_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT mail_occurrences_actor_user_id_canonical_check
    CHECK (actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE mail_deliveries
    ADD CONSTRAINT mail_deliveries_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT mail_deliveries_occurrence_id_canonical_check
    CHECK (occurrence_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT mail_deliveries_job_id_canonical_check
    CHECK (job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT mail_deliveries_target_user_id_canonical_check
    CHECK (target_user_id IS NULL OR target_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT mail_deliveries_target_invitation_id_canonical_check
    CHECK (target_invitation_id IS NULL OR target_invitation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE mail_fanout_bundles
    ADD CONSTRAINT mail_fanout_bundles_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_sitting_mail_fanouts
    ADD CONSTRAINT exam_sitting_mail_fanouts_occurrence_id_canonical_check
    CHECK (occurrence_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_mail_fanouts_bundle_id_canonical_check
    CHECK (bundle_id IS NULL OR bundle_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_mail_fanouts_exam_sitting_id_canonical_check
    CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_mail_fanouts_prior_class_id_canonical_check
    CHECK (prior_class_id IS NULL OR prior_class_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_sitting_mail_recipients
    ADD CONSTRAINT exam_sitting_mail_recipients_exam_sitting_id_canonical_check
    CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_mail_recipients_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_mail_recipients_desired_o_2c14ba34_canonical_check
    CHECK (desired_occurrence_id IS NULL OR desired_occurrence_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_mail_recipients_desired_d_204ec195_canonical_check
    CHECK (desired_delivery_id IS NULL OR desired_delivery_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_mail_recipients_communica_0a874c21_canonical_check
    CHECK (communicated_class_id IS NULL OR communicated_class_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE mail_key_state
    ADD CONSTRAINT mail_key_state_active_rekey_job_id_canonical_check
    CHECK (active_rekey_job_id IS NULL OR active_rekey_job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE mfa_key_state
    ADD CONSTRAINT mfa_key_state_active_rekey_job_id_canonical_check
    CHECK (active_rekey_job_id IS NULL OR active_rekey_job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE command_outcomes
    ADD CONSTRAINT command_outcomes_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT command_outcomes_original_audit_event_id_canonical_check
    CHECK (original_audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE academic_units
    ADD CONSTRAINT academic_units_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT academic_units_institution_id_canonical_check
    CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT academic_units_parent_id_canonical_check
    CHECK (parent_id IS NULL OR parent_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE programmes
    ADD CONSTRAINT programmes_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT programmes_academic_unit_id_canonical_check
    CHECK (academic_unit_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE programme_levels
    ADD CONSTRAINT programme_levels_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT programme_levels_programme_id_canonical_check
    CHECK (programme_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE academic_periods
    ADD CONSTRAINT academic_periods_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT academic_periods_institution_id_canonical_check
	CHECK (institution_id IS NULL OR institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT academic_periods_academic_unit_id_canonical_check
	CHECK (academic_unit_id IS NULL OR academic_unit_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exams
    ADD CONSTRAINT exams_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exams_academic_unit_id_canonical_check
    CHECK (academic_unit_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exams_creator_user_id_canonical_check
    CHECK (creator_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exams_owner_user_id_canonical_check
    CHECK (owner_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exams_default_revision_id_canonical_check
    CHECK (default_revision_id IS NULL OR default_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_drafts
    ADD CONSTRAINT exam_drafts_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_drafts_base_revision_id_canonical_check
    CHECK (base_revision_id IS NULL OR base_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_drafts_updated_by_user_id_canonical_check
    CHECK (updated_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_managers
    ADD CONSTRAINT exam_managers_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_managers_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_managers_granted_by_user_id_canonical_check
    CHECK (granted_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_resource_identities
    ADD CONSTRAINT exam_resource_identities_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_resource_identities_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_resource_identities_file_entry_id_canonical_check
    CHECK (file_entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_resources
    ADD CONSTRAINT exam_resources_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_resources_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_resources_file_entry_id_canonical_check
    CHECK (file_entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_resources_selected_file_revision_id_canonical_check
    CHECK (selected_file_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_starter_workspace_objects
    ADD CONSTRAINT exam_starter_workspace_objects_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_starter_workspace_objects_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_starter_workspace_objects_created_e2cda46c_canonical_check
    CHECK (created_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_starter_workspace_entries
    ADD CONSTRAINT exam_starter_workspace_entries_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_starter_workspace_entries_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_starter_workspace_entries_current_e5b95fd7_canonical_check
    CHECK (current_object_id IS NULL OR current_object_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_revisions
    ADD CONSTRAINT exam_revisions_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revisions_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revisions_published_by_user_id_canonical_check
    CHECK (published_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revisions_base_revision_id_canonical_check
    CHECK (base_revision_id IS NULL OR base_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_revision_resources
    ADD CONSTRAINT exam_revision_resources_exam_revision_id_canonical_check CHECK (exam_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revision_resources_exam_id_canonical_check CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revision_resources_resource_id_canonical_check CHECK (resource_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revision_resources_file_entry_id_canonical_check CHECK (file_entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revision_resources_file_revision_id_canonical_check CHECK (file_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revision_resources_rendition_id_canonical_check CHECK (rendition_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_revision_starter_workspace_entries
    ADD CONSTRAINT exam_revision_starter_workspace_entrie_d39de177_canonical_check CHECK (exam_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revision_starter_workspace_entries_exam_id_canonical_check CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revision_starter_workspace_entrie_639954d9_canonical_check CHECK (entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_revision_starter_workspace_entrie_feda0714_canonical_check CHECK (object_id IS NULL OR object_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempts
    ADD CONSTRAINT exam_attempts_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempts_exam_id_canonical_check CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempts_exam_sitting_id_canonical_check CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempts_candidate_user_id_canonical_check CHECK (candidate_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempts_admission_revision_id_canonical_check CHECK (admission_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_workspaces
    ADD CONSTRAINT exam_attempt_workspaces_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspaces_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspaces_admission_revision_id_canonical_check CHECK (admission_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_workspace_objects
    ADD CONSTRAINT exam_attempt_workspace_objects_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_objects_workspace_id_canonical_check CHECK (workspace_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_objects_admissi_cc7a4f53_canonical_check CHECK (admission_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_objects_source__1409b040_canonical_check CHECK (source_starter_entry_id IS NULL OR source_starter_entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_objects_starter_23182de7_canonical_check CHECK (starter_object_id IS NULL OR starter_object_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_objects_content_version_canonical_check CHECK (content_version IS NULL OR content_version ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_workspace_entries
    ADD CONSTRAINT exam_attempt_workspace_entries_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_entries_workspace_id_canonical_check CHECK (workspace_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_entries_admissi_91fbdf4d_canonical_check CHECK (admission_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_entries_source__3094bf20_canonical_check CHECK (source_starter_entry_id IS NULL OR source_starter_entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_entries_current_ed134e32_canonical_check CHECK (current_object_id IS NULL OR current_object_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_workspace_journal
    ADD CONSTRAINT exam_attempt_workspace_journal_workspace_id_canonical_check CHECK (workspace_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_journal_entry_id_canonical_check CHECK (entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_workspace_journal_content_version_canonical_check CHECK (content_version IS NULL OR content_version ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_participations
    ADD CONSTRAINT exam_attempt_participations_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_participations_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_participations_session_id_canonical_check CHECK (session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_connections
    ADD CONSTRAINT exam_attempt_connections_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_connections_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_connections_participation_id_canonical_check CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_connections_session_id_canonical_check CHECK (session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE integrity_flags
    ADD CONSTRAINT integrity_flags_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_flags_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE integrity_evidence
    ADD CONSTRAINT integrity_evidence_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_evidence_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_evidence_participation_id_canonical_check CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_evidence_integrity_flag_id_canonical_check CHECK (integrity_flag_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_evidence_focus_loss_signal_id_canonical_check CHECK (focus_loss_signal_id IS NULL OR focus_loss_signal_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_focus_loss_evaluations
    ADD CONSTRAINT exam_attempt_focus_loss_evaluations_ex_2e592912_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_focus_loss_evaluations_pa_e573a304_canonical_check CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_focus_loss_evaluations_la_69b16039_canonical_check CHECK (last_signal_id IS NULL OR last_signal_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_focus_loss_evaluations_la_e4053705_canonical_check CHECK (last_connection_id IS NULL OR last_connection_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_focus_loss_evaluations_in_fcd00bce_canonical_check CHECK (integrity_flag_id IS NULL OR integrity_flag_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_focus_loss_evaluations_la_5b07f6f4_canonical_check CHECK (last_suspension_id IS NULL OR last_suspension_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_focus_loss_pending
    ADD CONSTRAINT exam_attempt_focus_loss_pending_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_focus_loss_pending_partic_1d0eb929_canonical_check CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_focus_loss_pending_signal_id_canonical_check CHECK (signal_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_focus_loss_pending_evidence_id_canonical_check CHECK (evidence_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_suspensions
    ADD CONSTRAINT exam_attempt_suspensions_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_suspensions_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_suspensions_participation_id_canonical_check CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_suspensions_integrity_flag_id_canonical_check CHECK (integrity_flag_id IS NULL OR integrity_flag_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_suspensions_reallowed_by_user_id_canonical_check CHECK (reallowed_by_user_id IS NULL OR reallowed_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_suspensions_suspended_by_user_id_canonical_check CHECK (suspended_by_user_id IS NULL OR suspended_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_submissions
    ADD CONSTRAINT exam_submissions_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submissions_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submissions_exam_revision_id_canonical_check CHECK (exam_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submissions_workspace_id_canonical_check CHECK (workspace_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submissions_participation_id_canonical_check CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submissions_connection_id_canonical_check CHECK (connection_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE integrity_discrepancies
    ADD CONSTRAINT integrity_discrepancies_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_discrepancies_submission_id_canonical_check CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_discrepancies_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_discrepancies_participation_id_canonical_check CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_discrepancies_connection_id_canonical_check CHECK (connection_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_discrepancies_focus_loss_signal_id_canonical_check CHECK (focus_loss_signal_id IS NULL OR focus_loss_signal_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_discrepancies_correction_revision_id_canonical_check CHECK (correction_revision_id IS NULL OR correction_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_manager_end_actions
    ADD CONSTRAINT exam_attempt_manager_end_actions_submission_id_canonical_check CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_manager_end_actions_exam__e9c85f0f_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_manager_end_actions_actor_user_id_canonical_check CHECK (actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_manager_end_actions_audit_event_id_canonical_check CHECK (audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE browser_activity_sources
    ADD CONSTRAINT browser_activity_sources_exam_id_canonical_check CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_sources_exam_sitting_id_canonical_check CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_sources_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_sources_participation_id_canonical_check CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_sources_session_id_canonical_check CHECK (session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_sources_connection_id_canonical_check CHECK (connection_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE browser_activity_events
    ADD CONSTRAINT browser_activity_events_exam_id_canonical_check CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_events_exam_sitting_id_canonical_check CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_events_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_events_participation_id_canonical_check CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_events_policy_revision_id_canonical_check CHECK (policy_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_correction_acknowledgements
    ADD CONSTRAINT exam_attempt_correction_acknowledgemen_899c5167_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_correction_acknowledgemen_e2c2bde4_canonical_check CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_correction_acknowledgemen_b0f103df_canonical_check CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_correction_acknowledgemen_f8fe074f_canonical_check CHECK (correction_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_correction_acknowledgemen_d850fc78_canonical_check CHECK (current_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_correction_acknowledgemen_a869e41d_canonical_check CHECK (audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_submission_manifest_entries
    ADD CONSTRAINT exam_submission_manifest_entries_submission_id_canonical_check CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submission_manifest_entries_workspace_id_canonical_check CHECK (workspace_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submission_manifest_entries_entry_id_canonical_check CHECK (entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submission_manifest_entries_conte_c510aed6_canonical_check CHECK (content_version IS NULL OR content_version ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submission_manifest_entries_start_95c2de0d_canonical_check CHECK (starter_object_id IS NULL OR starter_object_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submission_manifest_entries_attem_41913a30_canonical_check CHECK (attempt_object_id IS NULL OR attempt_object_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_submission_manifest_entries_works_8eaa6bf0_canonical_check CHECK (workspace_object_id IS NULL OR workspace_object_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE submission_reviews
    ADD CONSTRAINT submission_reviews_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_reviews_submission_id_canonical_check CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_reviews_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_reviews_created_by_user_id_canonical_check CHECK (created_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_reviews_finalized_by_user_id_canonical_check CHECK (finalized_by_user_id IS NULL OR finalized_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_reviews_released_by_user_id_canonical_check CHECK (released_by_user_id IS NULL OR released_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE integrity_review_decisions
    ADD CONSTRAINT integrity_review_decisions_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_review_decisions_submission_review_id_canonical_check CHECK (submission_review_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_review_decisions_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_review_decisions_integrity_flag_id_canonical_check CHECK (integrity_flag_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT integrity_review_decisions_actor_user_id_canonical_check CHECK (actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE submission_review_inventory_flags
    ADD CONSTRAINT submission_review_inventory_flags_subm_8c5f034d_canonical_check CHECK (submission_review_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_inventory_flags_exam_36678cad_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_inventory_flags_inte_ddde5f0f_canonical_check CHECK (integrity_flag_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_inventory_flags_decision_id_canonical_check CHECK (decision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE submission_review_inventory_evidence
    ADD CONSTRAINT submission_review_inventory_evidence_s_721c4cb2_canonical_check CHECK (submission_review_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_inventory_evidence_e_dd7ecb18_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_inventory_evidence_i_8bd62b0d_canonical_check CHECK (integrity_flag_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_inventory_evidence_i_87c355e5_canonical_check CHECK (integrity_evidence_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE submission_review_inventory_discrepancies
    ADD CONSTRAINT submission_review_inventory_discrepanc_b1e191ad_canonical_check CHECK (submission_review_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_inventory_discrepanc_ccfcf796_canonical_check CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_inventory_discrepanc_f3df1f1d_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_inventory_discrepanc_a056df0a_canonical_check CHECK (integrity_discrepancy_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_sittings
    ADD CONSTRAINT exam_sittings_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sittings_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sittings_exam_revision_id_canonical_check
    CHECK (exam_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sittings_class_id_canonical_check
    CHECK (class_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sittings_mail_reconciliation_actor_user_id_canonical_check
    CHECK (mail_reconciliation_actor_user_id IS NULL OR mail_reconciliation_actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_correction_resource_stages
    ADD CONSTRAINT exam_correction_resource_stages_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_correction_resource_stages_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_correction_resource_stages_exam_sitting_id_canonical_check
    CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_correction_resource_stages_base_r_022bfcdc_canonical_check
    CHECK (base_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_correction_resource_stages_resource_id_canonical_check
    CHECK (resource_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_correction_resource_stages_file_entry_id_canonical_check
    CHECK (file_entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_correction_resource_stages_file_r_8972bc5b_canonical_check
    CHECK (file_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_correction_resource_stages_upload_lease_id_canonical_check
    CHECK (upload_lease_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_correction_resource_stages_rendition_id_canonical_check
    CHECK (rendition_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_correction_resource_stages_create_25e338c6_canonical_check
    CHECK (created_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_sitting_private_actions
    ADD CONSTRAINT exam_sitting_private_actions_audit_event_id_canonical_check
    CHECK (audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_private_actions_exam_sitting_id_canonical_check
    CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_private_actions_actor_user_id_canonical_check
    CHECK (actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_sitting_live_corrections
    ADD CONSTRAINT exam_sitting_live_corrections_audit_event_id_canonical_check
    CHECK (audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_live_corrections_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_live_corrections_exam_sitting_id_canonical_check
    CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_live_corrections_previous_6f2db4bf_canonical_check
    CHECK (previous_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_live_corrections_correcti_bf4e1e82_canonical_check
    CHECK (correction_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_live_corrections_actor_user_id_canonical_check
    CHECK (actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE classes
    ADD CONSTRAINT classes_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT classes_programme_level_id_canonical_check
    CHECK (programme_level_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT classes_academic_period_id_canonical_check
    CHECK (academic_period_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE jobs
    ADD CONSTRAINT jobs_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT jobs_created_by_user_id_canonical_check
    CHECK (created_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE job_permanent_occurrences
    ADD CONSTRAINT job_permanent_occurrences_job_id_canonical_check
    CHECK (job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE job_attempts
    ADD CONSTRAINT job_attempts_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT job_attempts_job_id_canonical_check
    CHECK (job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

-- Checksums, object keys, media metadata, and external claim-owner metadata
-- are not entity IDs and retain their distinct validation rules. Durable
-- purge_claim_id is a Proctor entity identifier and is constrained here.
ALTER TABLE file_entries
    ADD CONSTRAINT file_entries_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT file_entries_current_revision_id_canonical_check
    CHECK (current_revision_id IS NULL OR current_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE file_revisions
    ADD CONSTRAINT file_revisions_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT file_revisions_file_entry_id_canonical_check
    CHECK (file_entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT file_revisions_purge_claim_id_canonical_check
    CHECK (purge_claim_id IS NULL OR purge_claim_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE file_renditions
    ADD CONSTRAINT file_renditions_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT file_renditions_file_revision_id_canonical_check
    CHECK (file_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE users
    ADD CONSTRAINT users_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT users_default_profile_picture_file_id_canonical_check
    CHECK (default_profile_picture_file_id IS NULL OR default_profile_picture_file_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT users_custom_profile_picture_file_id_canonical_check
    CHECK (custom_profile_picture_file_id IS NULL OR custom_profile_picture_file_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT users_disabled_by_user_id_canonical_check
    CHECK (disabled_by_user_id IS NULL OR disabled_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE user_settings_documents
    ADD CONSTRAINT user_settings_documents_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT user_settings_documents_revision_canonical_check
    CHECK (revision ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE upload_leases
    ADD CONSTRAINT upload_leases_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT upload_leases_file_revision_id_canonical_check
    CHECK (file_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT upload_leases_created_by_user_id_canonical_check
    CHECK (created_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE file_legal_holds
    ADD CONSTRAINT file_legal_holds_file_entry_id_canonical_check
    CHECK (file_entry_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE external_identities
    ADD CONSTRAINT external_identities_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT external_identities_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE password_credentials
    ADD CONSTRAINT password_credentials_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT password_credentials_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE password_history_entries
    ADD CONSTRAINT password_history_entries_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT password_history_entries_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE affiliations
    ADD CONSTRAINT affiliations_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT affiliations_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE academic_unit_members
    ADD CONSTRAINT academic_unit_members_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT academic_unit_members_academic_unit_id_canonical_check
    CHECK (academic_unit_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT academic_unit_members_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE class_members
    ADD CONSTRAINT class_members_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT class_members_class_id_canonical_check
    CHECK (class_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT class_members_academic_period_id_canonical_check
    CHECK (academic_period_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT class_members_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE roles
    ADD CONSTRAINT roles_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT roles_updated_by_user_id_canonical_check
    CHECK (updated_by_user_id IS NULL OR updated_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE role_bindings
    ADD CONSTRAINT role_bindings_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT role_bindings_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT role_bindings_role_id_canonical_check
    CHECK (role_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT role_bindings_origin_invitation_id_canonical_check
    CHECK (origin_invitation_id IS NULL OR origin_invitation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT role_bindings_origin_academic_unit_member_id_canonical_check
    CHECK (origin_academic_unit_member_id IS NULL OR origin_academic_unit_member_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT role_bindings_scope_id_canonical_check
    CHECK (scope_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT role_bindings_granted_by_user_id_canonical_check
    CHECK (granted_by_user_id IS NULL OR granted_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE sessions
    ADD CONSTRAINT sessions_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT sessions_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT sessions_desktop_registration_id_canonical_check
	CHECK (desktop_registration_id IS NULL OR desktop_registration_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT sessions_external_identity_id_canonical_check
	CHECK (external_identity_id IS NULL OR external_identity_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE desktop_registrations
    ADD CONSTRAINT desktop_registrations_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT desktop_registrations_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT desktop_registrations_institution_id_canonical_check
    CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE session_credentials
    ADD CONSTRAINT session_credentials_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT session_credentials_session_id_canonical_check
    CHECK (session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT session_credentials_family_id_canonical_check
    CHECK (family_id IS NULL OR family_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT session_credentials_parent_id_canonical_check
    CHECK (parent_id IS NULL OR parent_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT session_credentials_replaced_by_id_canonical_check
    CHECK (replaced_by_id IS NULL OR replaced_by_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE personal_access_tokens
    ADD CONSTRAINT personal_access_tokens_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT personal_access_tokens_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT personal_access_tokens_academic_unit_id_canonical_check
    CHECK (academic_unit_id IS NULL OR academic_unit_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE personal_access_token_mutation_preparations
    ADD CONSTRAINT personal_access_token_mutation_preparations_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT personal_access_token_mutation_prepara_883e9425_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT personal_access_token_mutation_prepara_95e8efa6_canonical_check
    CHECK (token_id IS NULL OR token_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT personal_access_token_mutation_prepara_49c886ed_canonical_check
    CHECK (actor_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT personal_access_token_mutation_prepara_351d5985_canonical_check
    CHECK (session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT personal_access_token_mutation_prepara_72072941_canonical_check
    CHECK (resource_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT personal_access_token_mutation_prepara_51dbb614_canonical_check
    CHECK (scope_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE user_tokens
    ADD CONSTRAINT user_tokens_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT user_tokens_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE mfa_credentials
    ADD CONSTRAINT mfa_credentials_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT mfa_credentials_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE mfa_recovery_codes
    ADD CONSTRAINT mfa_recovery_codes_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT mfa_recovery_codes_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE external_login_states
    ADD CONSTRAINT external_login_states_id_canonical_check
	CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_login_states_target_user_id_canonical_check
	CHECK (target_user_id IS NULL OR target_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_login_states_invitation_id_canonical_check
	CHECK (invitation_id IS NULL OR invitation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_login_states_browser_authenti_7db4dbf9_canonical_check
	CHECK (browser_authentication_transaction_id IS NULL OR browser_authentication_transaction_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_login_states_audit_event_id_canonical_check
	CHECK (audit_event_id IS NULL OR audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE external_second_factor_states
	ADD CONSTRAINT external_second_factor_states_id_canonical_check
	CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_second_factor_states_user_id_canonical_check
	CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_second_factor_states_external_99bdc2b9_canonical_check
	CHECK (external_identity_id IS NULL OR external_identity_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_second_factor_states_browser__b808196e_canonical_check
	CHECK (browser_authentication_transaction_id IS NULL OR browser_authentication_transaction_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_second_factor_states_audit_event_id_canonical_check
	CHECK (audit_event_id IS NULL OR audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_second_factor_states_external_af342cfb_canonical_check
	CHECK (external_login_state_id IS NULL OR external_login_state_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT external_second_factor_states_password_ce8c35f7_canonical_check
	CHECK (password_credential_id IS NULL OR password_credential_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE browser_authentication_transactions
    ADD CONSTRAINT browser_authentication_transactions_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_authentication_transactions_in_c92808d4_canonical_check
    CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_authentication_transactions_user_id_canonical_check
    CHECK (user_id IS NULL OR user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT browser_authentication_transactions_in_a7a2fe1d_canonical_check
	CHECK (invitation_id IS NULL OR invitation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT browser_authentication_transactions_ex_ae8f9bc3_canonical_check
	CHECK (external_identity_id IS NULL OR external_identity_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT browser_authentication_transactions_session_id_canonical_check
	CHECK (session_id IS NULL OR session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
	ADD CONSTRAINT browser_authentication_transactions_de_9be65fe3_canonical_check
	CHECK (desktop_registration_id IS NULL OR desktop_registration_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE audit_events
    ADD CONSTRAINT audit_events_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_events_actor_id_canonical_check
    CHECK (actor_id IS NULL OR actor_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_events_session_id_canonical_check
    CHECK (session_id IS NULL OR session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_events_subject_user_id_canonical_check
    CHECK (subject_user_id IS NULL OR subject_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_events_resource_id_canonical_check
    CHECK (resource_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_events_scope_id_canonical_check
    CHECK (scope_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE access_policies
    ADD CONSTRAINT access_policies_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE installation_states
    ADD CONSTRAINT installation_states_institution_id_canonical_check
    CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT installation_states_administrator_user_id_canonical_check
    CHECK (administrator_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT installation_states_access_policy_id_canonical_check
    CHECK (access_policy_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

CREATE INDEX academic_unit_members_scope_page_idx
    ON academic_unit_members (academic_unit_id, user_id, id) WHERE archived_at IS NULL;
CREATE INDEX class_members_scope_page_idx
    ON class_members (class_id, user_id, id) WHERE archived_at IS NULL;
-- Membership pages order by start, in either direction, by default.
CREATE INDEX academic_unit_members_scope_start_idx
    ON academic_unit_members (academic_unit_id, start_at, id) WHERE archived_at IS NULL;
CREATE INDEX class_members_scope_start_idx
    ON class_members (class_id, start_at, id) WHERE archived_at IS NULL;

-- Explicit examination records completion and scoped manual preservation.
CREATE TABLE exam_sitting_records_completions (
    exam_sitting_id varchar(26) PRIMARY KEY REFERENCES exam_sittings(id),
    revision bigint NOT NULL CHECK (revision > 0),
    evidence_revision bigint NOT NULL DEFAULT 0 CHECK (evidence_revision >= 0),
    completed_evidence_revision bigint NOT NULL DEFAULT 0 CHECK (completed_evidence_revision >= 0 AND completed_evidence_revision <= evidence_revision),
    completed_at timestamptz,
    completed_by_user_id varchar(26) REFERENCES users(id),
    stale_at timestamptz,
    CONSTRAINT exam_sitting_records_completions_lifecycle_check CHECK (
        (completed_at IS NULL AND completed_by_user_id IS NULL AND stale_at IS NULL AND completed_evidence_revision = 0) OR
        (completed_at IS NOT NULL AND completed_by_user_id IS NOT NULL AND
          ((stale_at IS NULL AND completed_evidence_revision = evidence_revision) OR (stale_at IS NOT NULL AND stale_at >= completed_at)))
    )
);

CREATE TABLE submission_review_waivers (
    delivery_inventory_revision bigint NOT NULL DEFAULT 0 CHECK(delivery_inventory_revision>=0),
    inventory_invalidated boolean NOT NULL DEFAULT false,
    submission_id varchar(26) PRIMARY KEY REFERENCES exam_submissions(id),
    revision bigint NOT NULL CHECK (revision > 0),
    review_revision bigint NOT NULL CHECK (review_revision >= 0),
    discrepancy_count bigint NOT NULL CHECK (discrepancy_count >= 0),
    actor_user_id varchar(26) NOT NULL REFERENCES users(id),
    recorded_at timestamptz NOT NULL,
    reason_code varchar(64) NOT NULL CHECK (reason_code IN ('institution_request','integrity_review','records_review','review_not_required','case_closed','mistake','other')),
    private_reason text NOT NULL CHECK (private_reason = btrim(private_reason) AND char_length(private_reason) BETWEEN 1 AND 1000 AND octet_length(private_reason) <= 4000),
    audit_event_id varchar(26) NOT NULL REFERENCES audit_events(id)
);

CREATE TABLE retention_holds (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL REFERENCES exams(id),
    exam_sitting_id varchar(26),
    submission_id varchar(26) REFERENCES exam_submissions(id),
    revision bigint NOT NULL CHECK (revision > 0),
    work_retired_submission_count bigint NOT NULL DEFAULT 0 CHECK (work_retired_submission_count >= 0),
    integrity_retired_submission_count bigint NOT NULL DEFAULT 0 CHECK (integrity_retired_submission_count >= 0),
    created_at timestamptz NOT NULL,
    created_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    -- When the hold is due for review. It never releases the hold.
    until timestamptz CHECK (until IS NULL OR until > created_at),
    due_notified_at timestamptz CHECK (due_notified_at IS NULL OR (until IS NOT NULL AND due_notified_at >= until)),
    reason_code varchar(64) NOT NULL CHECK (reason_code IN ('institution_request','integrity_review','records_review','review_not_required','case_closed','mistake','other')),
    private_reason text NOT NULL CHECK (private_reason = btrim(private_reason) AND char_length(private_reason) BETWEEN 1 AND 1000 AND octet_length(private_reason) <= 4000),
    creation_audit_event_id varchar(26) NOT NULL REFERENCES audit_events(id),
    released_at timestamptz,
    released_by_user_id varchar(26) REFERENCES users(id),
    release_reason_code varchar(64),
    release_private_reason text,
    release_audit_event_id varchar(26) REFERENCES audit_events(id),
    FOREIGN KEY (exam_id, exam_sitting_id) REFERENCES exam_sittings(exam_id, id),
    CONSTRAINT retention_holds_scope_check CHECK (submission_id IS NULL OR exam_sitting_id IS NOT NULL),
    CONSTRAINT retention_holds_lifecycle_check CHECK (
        (released_at IS NULL AND released_by_user_id IS NULL AND release_reason_code IS NULL AND release_private_reason IS NULL AND release_audit_event_id IS NULL) OR
        (released_at IS NOT NULL AND released_at >= created_at AND released_by_user_id IS NOT NULL AND release_audit_event_id IS NOT NULL AND
         release_reason_code IS NOT NULL AND release_private_reason IS NOT NULL AND
         release_reason_code IN ('institution_request','integrity_review','records_review','review_not_required','case_closed','mistake','other') AND release_private_reason = btrim(release_private_reason) AND
         char_length(release_private_reason) BETWEEN 1 AND 1000 AND octet_length(release_private_reason) <= 4000)
    )
);
CREATE INDEX retention_holds_exam_id_id_idx ON retention_holds (exam_id, id);
-- The Institution-wide hold list pages by ID, mostly over unreleased holds.
CREATE INDEX retention_holds_unreleased_id_idx ON retention_holds (id) WHERE released_at IS NULL;
CREATE INDEX retention_holds_due_notification_idx ON retention_holds (until, id)
    WHERE until IS NOT NULL AND released_at IS NULL AND due_notified_at IS NULL;
CREATE INDEX retention_holds_active_scope_idx ON retention_holds (exam_id, exam_sitting_id, submission_id) WHERE released_at IS NULL;

-- Configuration and authorization of recurring retirement are independent.
CREATE TABLE retention_previews (
    id varchar(26) PRIMARY KEY,
    institution_id varchar(26) NOT NULL REFERENCES institutions(id),
    policy_revision bigint NOT NULL CHECK (policy_revision > 0),
    -- A proposed preview counted unsaved settings; it can never approve
    -- cleanup.
    proposed boolean NOT NULL DEFAULT false,
    created_by_user_id varchar(26) NOT NULL REFERENCES users(id),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > created_at AND expires_at <= created_at + interval '1 hour'),
    counts jsonb NOT NULL CHECK (jsonb_typeof(counts) = 'object' AND octet_length(counts::text) <= 4096)
);

CREATE TABLE retention_controls (
    institution_id varchar(26) PRIMARY KEY REFERENCES institutions(id),
    revision bigint NOT NULL CHECK (revision > 0),
    state varchar(16) NOT NULL CHECK (state IN ('disabled','enabled','paused')),
    approved_policy_revision bigint,
    approved_preview_id varchar(26) REFERENCES retention_previews(id),
    changed_by_user_id varchar(26) REFERENCES users(id),
    updated_at timestamptz NOT NULL,
    CONSTRAINT retention_controls_approval_check CHECK (
        (state = 'disabled' AND approved_policy_revision IS NULL AND approved_preview_id IS NULL) OR
        (state IN ('enabled','paused') AND approved_policy_revision IS NOT NULL AND approved_policy_revision > 0 AND
         approved_preview_id IS NOT NULL AND changed_by_user_id IS NOT NULL)
    )
);

ALTER TABLE retention_policies ADD COLUMN candidate_notices boolean NOT NULL DEFAULT false;
ALTER TABLE exam_submissions ADD COLUMN work_retired_at timestamptz;
ALTER TABLE exam_submissions ADD COLUMN integrity_retired_at timestamptz;
-- Apply after the existing work_retired_at / integrity_retired_at columns.
-- Root owns baseline guard integration and the exact one-time transition fence.
ALTER TABLE exam_submissions
    ALTER COLUMN workspace_cursor DROP NOT NULL,
    ALTER COLUMN manifest_digest DROP NOT NULL,
    ALTER COLUMN manifest_entry_count DROP NOT NULL,
    ALTER COLUMN manifest_total_file_bytes DROP NOT NULL,
    ALTER COLUMN final_focus_loss_sequence DROP NOT NULL,
    ALTER COLUMN unresolved_integrity_count DROP NOT NULL,
    DROP CONSTRAINT exam_submissions_integrity_state_check,
    DROP CONSTRAINT exam_submissions_integrity_check;

ALTER TABLE exam_submissions
    ADD CONSTRAINT exam_submissions_work_retirement_check CHECK (
        (work_retired_at IS NULL AND workspace_cursor IS NOT NULL AND
         manifest_digest IS NOT NULL AND manifest_entry_count IS NOT NULL AND
         manifest_total_file_bytes IS NOT NULL) OR
        (work_retired_at IS NOT NULL AND work_retired_at >= submitted_at AND
         workspace_cursor IS NULL AND manifest_digest IS NULL AND
         manifest_entry_count IS NULL AND manifest_total_file_bytes IS NULL AND
         integrity_retired_at IS NOT NULL)
    ),
    ADD CONSTRAINT exam_submissions_integrity_check CHECK (
        (integrity_retired_at IS NULL AND final_focus_loss_sequence IS NOT NULL AND
         unresolved_integrity_count IS NOT NULL AND
         ((integrity_state='settled' AND unresolved_integrity_count=0) OR
          (integrity_state='gapped' AND unresolved_integrity_count>0))) OR
        (integrity_retired_at IS NOT NULL AND integrity_retired_at >= submitted_at AND
         integrity_state='retired' AND final_focus_loss_sequence IS NULL AND
         unresolved_integrity_count IS NULL)
    );

CREATE TABLE retention_retirements (
    id varchar(26) PRIMARY KEY,
    institution_id varchar(26) NOT NULL REFERENCES institutions(id),
    exam_id varchar(26) NOT NULL REFERENCES exams(id),
    exam_sitting_id varchar(26) NOT NULL REFERENCES exam_sittings(id),
    submission_id varchar(26) NOT NULL REFERENCES exam_submissions(id),
    category varchar(24) NOT NULL CHECK (category IN ('work','integrity','browser_activity','security_operational')),
    state varchar(16) NOT NULL CHECK (state IN ('grace','canceled','retired')),
    policy_revision bigint NOT NULL CHECK (policy_revision > 0),
    control_revision bigint NOT NULL CHECK (control_revision > 0),
    completion_revision bigint NOT NULL CHECK (completion_revision > 0),
    scheduled_at timestamptz NOT NULL,
    retire_after timestamptz NOT NULL CHECK (retire_after > scheduled_at),
    retired_at timestamptz,
    canceled_at timestamptz,
    cancellation_reason varchar(64),
    CONSTRAINT retention_retirements_lifecycle_check CHECK (
        (state = 'grace' AND retired_at IS NULL AND canceled_at IS NULL AND cancellation_reason IS NULL) OR
        (state = 'canceled' AND retired_at IS NULL AND canceled_at IS NOT NULL AND canceled_at >= scheduled_at AND
         cancellation_reason IS NOT NULL AND cancellation_reason ~ '^[a-z][a-z0-9_]{0,63}$') OR
        (state = 'retired' AND retired_at IS NOT NULL AND retired_at >= retire_after AND canceled_at IS NULL AND cancellation_reason IS NULL)
    )
);
CREATE UNIQUE INDEX retention_retirements_active_record_idx
    ON retention_retirements (submission_id, category) WHERE state <> 'canceled';
CREATE INDEX retention_retirements_grace_idx ON retention_retirements (retire_after, id) WHERE state = 'grace';

-- Durable in-product notices precede optional mail delivery. Cancellation
-- supersedes the old date instead of leaving a misleading active notice.
-- Pending expiry is separate from permanent retirement markers and does not
-- reference the audit it will eventually remove.
CREATE TABLE retention_expiry_schedules (
    record_kind varchar(16) NOT NULL CHECK (record_kind IN ('audit','receipt')),
    record_id varchar(26) NOT NULL,
    policy_revision bigint NOT NULL CHECK (policy_revision > 0),
    control_revision bigint NOT NULL CHECK (control_revision > 0),
    scheduled_at timestamptz NOT NULL,
    expires_after timestamptz NOT NULL CHECK (expires_after > scheduled_at),
    PRIMARY KEY (record_kind, record_id)
);
CREATE INDEX retention_expiry_schedules_deadline_idx ON retention_expiry_schedules (expires_after,record_kind,record_id);

CREATE TABLE retention_notices (
    retirement_id varchar(26) NOT NULL REFERENCES retention_retirements(id) ON DELETE CASCADE,
    recipient_user_id varchar(26) NOT NULL REFERENCES users(id),
    created_at timestamptz NOT NULL,
    canceled_at timestamptz,
    delivery_state varchar(16) NOT NULL DEFAULT 'pending' CHECK (delivery_state IN ('pending','queued','sending','accepted','suppressed','failed','canceled')),
    delivery_error_code varchar(128) NOT NULL DEFAULT '',
    mail_delivery_id varchar(26) REFERENCES mail_deliveries(id) ON DELETE SET NULL,
    PRIMARY KEY (retirement_id, recipient_user_id)
);
CREATE INDEX retention_notices_recipient_idx ON retention_notices (recipient_user_id, retirement_id);

-- The export owner creates and releases bounded construction references.
-- These are independent of archive expiry after materialization succeeds.
CREATE TABLE retention_source_protections (
    export_id varchar(26) NOT NULL,
    submission_id varchar(26) NOT NULL REFERENCES exam_submissions(id),
    category varchar(24) NOT NULL CHECK (category IN ('work','integrity','browser_activity','security_operational')),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > created_at AND expires_at <= created_at + interval '24 hours'),
    PRIMARY KEY (export_id, submission_id, category)
);
CREATE INDEX retention_source_protections_submission_idx ON retention_source_protections (submission_id, category, expires_at);

-- Temporary, independently expiring archives. Frozen records and source
-- references exist only while construction is pending; Jobs contain IDs only.
CREATE TABLE exam_exports (
    id varchar(26) PRIMARY KEY,
    exam_id varchar(26) NOT NULL REFERENCES exams(id),
    exam_sitting_id varchar(26) NOT NULL REFERENCES exam_sittings(id),
    submission_id varchar(26) REFERENCES exam_submissions(id),
    requester_user_id varchar(26) NOT NULL REFERENCES users(id),
    categories text[] NOT NULL CHECK (categories IN (ARRAY['work'], ARRAY['integrity'], ARRAY['work','integrity'], ARRAY['browser_activity'])),
    state varchar(16) NOT NULL CHECK (state IN ('queued','ready','failed','expired')),
    policy_revision bigint NOT NULL CHECK (policy_revision > 0),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > created_at AND expires_at <= created_at + interval '168 hours'),
    source_expires_at timestamptz NOT NULL CHECK (source_expires_at > created_at AND source_expires_at <= created_at + interval '24 hours' AND source_expires_at <= expires_at),
    submission_count integer NOT NULL CHECK (submission_count BETWEEN 1 AND 200),
    file_count integer NOT NULL CHECK (file_count BETWEEN 0 AND 50000),
    source_bytes bigint NOT NULL CHECK (source_bytes BETWEEN 0 AND 8589934592),
    job_id varchar(26) NOT NULL UNIQUE,
    snapshot jsonb,
    archive_attempt_id varchar(26),
    archive_size_bytes bigint,
    archive_sha256 char(64),
    ready_at timestamptz,
    CHECK (snapshot IS NULL OR octet_length(snapshot::text) <= 67108864),
    CHECK ((state = 'queued' AND snapshot IS NOT NULL) OR (state <> 'queued' AND snapshot IS NULL)),
    CHECK ((state = 'ready' AND archive_attempt_id IS NOT NULL AND archive_size_bytes BETWEEN 1 AND 8724152320 AND archive_sha256 ~ '^[0-9a-f]{64}$' AND ready_at >= created_at AND ready_at < expires_at) OR
        (state <> 'ready' AND archive_attempt_id IS NULL AND archive_size_bytes IS NULL AND archive_sha256 IS NULL AND ready_at IS NULL))
);
CREATE INDEX exam_exports_cleanup_idx ON exam_exports (expires_at, id);
CREATE TABLE exam_export_submissions (
    export_id varchar(26) NOT NULL REFERENCES exam_exports(id) ON DELETE CASCADE,
    submission_id varchar(26) NOT NULL REFERENCES exam_submissions(id),
    PRIMARY KEY (export_id, submission_id)
);
CREATE TABLE exam_export_artifacts (
    export_id varchar(26) NOT NULL REFERENCES exam_exports(id),
    attempt_id varchar(26) NOT NULL,
    created_at timestamptz NOT NULL,
    writer_finished boolean NOT NULL DEFAULT false,
    observed_absent_at timestamptz,
    reconcile_after timestamptz NOT NULL,
    PRIMARY KEY (export_id, attempt_id)
);
CREATE INDEX exam_export_artifacts_cleanup_idx ON exam_export_artifacts (reconcile_after, export_id, attempt_id);
ALTER TABLE retention_source_protections ADD CONSTRAINT retention_source_protections_export_fkey FOREIGN KEY (export_id) REFERENCES exam_exports(id);

CREATE TABLE academic_topology_revision (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0)
);
INSERT INTO academic_topology_revision DEFAULT VALUES;

-- Subtree-scoped audit files are invalid after an ownership move. Taking
-- this fence in the same transaction as the move lets export creation and
-- publication see either topology, never an unfenced mixture.
CREATE FUNCTION bump_academic_topology_revision() RETURNS trigger AS $$
BEGIN
    UPDATE academic_topology_revision SET revision = revision + 1 WHERE singleton;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER academic_units_audit_topology_update
    AFTER UPDATE OF parent_id ON academic_units
    FOR EACH ROW WHEN (OLD.parent_id IS DISTINCT FROM NEW.parent_id)
    EXECUTE FUNCTION bump_academic_topology_revision();
CREATE TRIGGER programmes_audit_topology_update
    AFTER UPDATE OF academic_unit_id ON programmes
    FOR EACH ROW WHEN (OLD.academic_unit_id IS DISTINCT FROM NEW.academic_unit_id)
    EXECUTE FUNCTION bump_academic_topology_revision();
CREATE TRIGGER programme_levels_audit_topology_update
    AFTER UPDATE OF programme_id ON programme_levels
    FOR EACH ROW WHEN (OLD.programme_id IS DISTINCT FROM NEW.programme_id)
    EXECUTE FUNCTION bump_academic_topology_revision();
CREATE TRIGGER classes_audit_topology_update
    AFTER UPDATE OF programme_level_id ON classes
    FOR EACH ROW WHEN (OLD.programme_level_id IS DISTINCT FROM NEW.programme_level_id)
    EXECUTE FUNCTION bump_academic_topology_revision();

-- Temporary files of audit events. Visibility is the requester's audit
-- visibility, frozen at the request and checked again on every read. The
-- query holds the frozen filters and exists only while the file is pending.
-- Jobs contain IDs only.
CREATE TABLE audit_exports (
    id varchar(26) PRIMARY KEY,
    requester_user_id varchar(26) NOT NULL REFERENCES users(id),
    format varchar(8) NOT NULL CHECK (format IN ('csv','jsonl')),
    redacted boolean NOT NULL,
    state varchar(16) NOT NULL CHECK (state IN ('queued','ready','failed','expired')),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > created_at AND expires_at <= created_at + interval '168 hours'),
    event_count integer NOT NULL CHECK (event_count BETWEEN 0 AND 100000),
    job_id varchar(26) NOT NULL UNIQUE,
    visibility jsonb NOT NULL CHECK (octet_length(visibility::text) <= 65536),
    query jsonb,
    topology_revision bigint CHECK (topology_revision IS NULL OR (redacted AND topology_revision > 0)),
    archive_attempt_id varchar(26),
    archive_size_bytes bigint,
    archive_sha256 char(64),
    ready_at timestamptz,
    CHECK (query IS NULL OR octet_length(query::text) <= 65536),
    CHECK ((state = 'queued' AND query IS NOT NULL) OR (state <> 'queued' AND query IS NULL)),
    CHECK ((state = 'ready' AND archive_attempt_id IS NOT NULL AND archive_size_bytes BETWEEN 0 AND 536870912 AND archive_sha256 ~ '^[0-9a-f]{64}$' AND ready_at >= created_at AND ready_at < expires_at) OR
        (state <> 'ready' AND archive_attempt_id IS NULL AND archive_size_bytes IS NULL AND archive_sha256 IS NULL AND ready_at IS NULL))
);
CREATE INDEX audit_exports_requester_user_id_idx ON audit_exports (requester_user_id);
CREATE INDEX audit_exports_cleanup_idx ON audit_exports (expires_at, id);
CREATE TABLE audit_export_artifacts (
    export_id varchar(26) NOT NULL REFERENCES audit_exports(id),
    attempt_id varchar(26) NOT NULL,
    created_at timestamptz NOT NULL,
    writer_finished boolean NOT NULL DEFAULT false,
    observed_absent_at timestamptz,
    reconcile_after timestamptz NOT NULL,
    PRIMARY KEY (export_id, attempt_id)
);
CREATE INDEX audit_export_artifacts_cleanup_idx ON audit_export_artifacts (reconcile_after, export_id, attempt_id);

CREATE TABLE retention_purge_objects (
    retirement_id varchar(26) NOT NULL REFERENCES retention_retirements(id),
    object_id varchar(26) NOT NULL,
    absence_verified_at timestamptz,
    writer_finished boolean NOT NULL,
    last_absence_observed_at timestamptz,
    verify_after timestamptz NOT NULL DEFAULT '-infinity',
    CHECK (absence_verified_at IS NULL OR writer_finished),
    PRIMARY KEY (retirement_id, object_id)
);
CREATE INDEX retention_purge_objects_pending_idx ON retention_purge_objects (verify_after, retirement_id, object_id) WHERE absence_verified_at IS NULL;

-- The screen clips an integrity retirement removed, whose chunk keys File
-- Content purges and then observes absent.
CREATE TABLE retention_purge_screen_clips (
    retirement_id varchar(26) NOT NULL REFERENCES retention_retirements(id),
    screen_clip_id varchar(26) NOT NULL,
    CONSTRAINT retention_purge_screen_clips_retirement_id_canonical_check CHECK (retirement_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    CONSTRAINT retention_purge_screen_clips_screen_clip_id_canonical_check CHECK (screen_clip_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    chunk_count smallint NOT NULL CHECK (chunk_count BETWEEN 1 AND 384),
    absence_verified_at timestamptz,
    verify_after timestamptz NOT NULL DEFAULT '-infinity',
    PRIMARY KEY (retirement_id, screen_clip_id)
);
CREATE INDEX retention_purge_screen_clips_pending_idx ON retention_purge_screen_clips (verify_after, retirement_id, screen_clip_id)
    WHERE absence_verified_at IS NULL;

CREATE FUNCTION retention_allows_integrity_delete(attempt_id varchar) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT EXISTS(SELECT 1 FROM retention_retirements r JOIN exam_submissions sub ON sub.id=r.submission_id
        WHERE sub.exam_attempt_id=attempt_id AND r.category='integrity' AND r.state='retired');
$$;

-- The generation survives reenrollment: pre-reset proofs cannot regain
-- authority merely because the current restriction has been cleared.
CREATE TABLE user_mfa_recovery (
    user_id varchar(26) PRIMARY KEY REFERENCES users(id),
    generation bigint NOT NULL CHECK (generation > 0),
    reset_at timestamptz NOT NULL,
    reenrollment_required boolean NOT NULL,
    updated_at timestamptz NOT NULL CHECK (updated_at >= reset_at)
);

-- A reference introduced and removed between worker scans still invalidates
-- grace. The FK fences the concurrent delete; this trigger records the loss of
-- continuous eligibility without acquiring the Institution policy in reverse.
CREATE FUNCTION cancel_referenced_audit_expiry() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM retention_expiry_schedules
      WHERE record_kind='audit' AND record_id=to_jsonb(NEW)->>TG_ARGV[0];
    RETURN NEW;
END;
$$;
CREATE TRIGGER external_second_factor_states_cancel_audit_expiry AFTER INSERT ON external_second_factor_states FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('audit_event_id');
CREATE TRIGGER external_login_states_cancel_audit_expiry AFTER INSERT OR UPDATE OF audit_event_id ON external_login_states FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('audit_event_id');
CREATE TRIGGER exam_attempt_manager_end_actions_cancel_audit_expiry AFTER INSERT ON exam_attempt_manager_end_actions FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('audit_event_id');
CREATE TRIGGER exam_sitting_private_actions_cancel_audit_expiry AFTER INSERT ON exam_sitting_private_actions FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('audit_event_id');
CREATE TRIGGER exam_sitting_live_corrections_cancel_audit_expiry AFTER INSERT ON exam_sitting_live_corrections FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('audit_event_id');
CREATE TRIGGER exam_attempt_correction_acknowledgements_cancel_audit_expiry AFTER INSERT ON exam_attempt_correction_acknowledgements FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('audit_event_id');
CREATE TRIGGER command_outcomes_cancel_audit_expiry AFTER INSERT OR UPDATE OF original_audit_event_id ON command_outcomes FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('original_audit_event_id');
CREATE TRIGGER exam_starter_workspace_objects_cancel_audit_expiry AFTER INSERT OR UPDATE OF retired_by_audit_event_id ON exam_starter_workspace_objects FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('retired_by_audit_event_id');
CREATE TRIGGER exam_attempt_workspace_objects_cancel_audit_expiry AFTER INSERT OR UPDATE OF retired_by_audit_event_id ON exam_attempt_workspace_objects FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('retired_by_audit_event_id');
CREATE TRIGGER administrator_recovery_records_cancel_audit_expiry AFTER INSERT OR UPDATE OF audit_event_id ON administrator_recovery_records FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('audit_event_id');
CREATE TRIGGER submission_review_waivers_cancel_audit_expiry AFTER INSERT OR UPDATE OF audit_event_id ON submission_review_waivers FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('audit_event_id');
CREATE TRIGGER retention_holds_creation_cancel_audit_expiry AFTER INSERT OR UPDATE OF creation_audit_event_id ON retention_holds FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('creation_audit_event_id');
CREATE TRIGGER retention_holds_release_cancel_audit_expiry AFTER INSERT OR UPDATE OF release_audit_event_id ON retention_holds FOR EACH ROW EXECUTE FUNCTION cancel_referenced_audit_expiry('release_audit_event_id');

-- Canonical identifiers for examination records, retention, exports, and recovery.

ALTER TABLE audit_export_artifacts
    ADD CONSTRAINT audit_export_artifacts_attempt_id_canonical_check
    CHECK (attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_export_artifacts_export_id_canonical_check
    CHECK (export_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE audit_exports
    ADD CONSTRAINT audit_exports_archive_attempt_id_canonical_check
    CHECK (archive_attempt_id IS NULL OR archive_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_exports_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_exports_job_id_canonical_check
    CHECK (job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT audit_exports_requester_user_id_canonical_check
    CHECK (requester_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_export_artifacts
    ADD CONSTRAINT exam_export_artifacts_attempt_id_canonical_check
    CHECK (attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_export_artifacts_export_id_canonical_check
    CHECK (export_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_export_submissions
    ADD CONSTRAINT exam_export_submissions_export_id_canonical_check
    CHECK (export_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_export_submissions_submission_id_canonical_check
    CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_exports
    ADD CONSTRAINT exam_exports_archive_attempt_id_canonical_check
    CHECK (archive_attempt_id IS NULL OR archive_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_exports_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_exports_exam_sitting_id_canonical_check
    CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_exports_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_exports_job_id_canonical_check
    CHECK (job_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_exports_requester_user_id_canonical_check
    CHECK (requester_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_exports_submission_id_canonical_check
    CHECK (submission_id IS NULL OR submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_sitting_records_completions
    ADD CONSTRAINT exam_sitting_records_completions_compl_085be38d_canonical_check
    CHECK (completed_by_user_id IS NULL OR completed_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_sitting_records_completions_exam__eeeff162_canonical_check
    CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE external_login_states
    ADD CONSTRAINT external_login_states_external_identity_id_canonical_check
    CHECK (external_identity_id IS NULL OR external_identity_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT external_login_states_session_credential_id_canonical_check
    CHECK (session_credential_id IS NULL OR session_credential_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT external_login_states_session_id_canonical_check
    CHECK (session_id IS NULL OR session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE retention_controls
    ADD CONSTRAINT retention_controls_approved_preview_id_canonical_check
    CHECK (approved_preview_id IS NULL OR approved_preview_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_controls_changed_by_user_id_canonical_check
    CHECK (changed_by_user_id IS NULL OR changed_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_controls_institution_id_canonical_check
    CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE retention_expiry_schedules
    ADD CONSTRAINT retention_expiry_schedules_record_id_canonical_check
    CHECK (record_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE retention_holds
    ADD CONSTRAINT retention_holds_created_by_user_id_canonical_check
    CHECK (created_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_holds_creation_audit_event_id_canonical_check
    CHECK (creation_audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_holds_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_holds_exam_sitting_id_canonical_check
    CHECK (exam_sitting_id IS NULL OR exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_holds_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_holds_release_audit_event_id_canonical_check
    CHECK (release_audit_event_id IS NULL OR release_audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_holds_released_by_user_id_canonical_check
    CHECK (released_by_user_id IS NULL OR released_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_holds_submission_id_canonical_check
    CHECK (submission_id IS NULL OR submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE retention_notices
    ADD CONSTRAINT retention_notices_mail_delivery_id_canonical_check
    CHECK (mail_delivery_id IS NULL OR mail_delivery_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_notices_recipient_user_id_canonical_check
    CHECK (recipient_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_notices_retirement_id_canonical_check
    CHECK (retirement_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE retention_previews
    ADD CONSTRAINT retention_previews_created_by_user_id_canonical_check
    CHECK (created_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_previews_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_previews_institution_id_canonical_check
    CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE retention_purge_objects
    ADD CONSTRAINT retention_purge_objects_object_id_canonical_check
    CHECK (object_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_purge_objects_retirement_id_canonical_check
    CHECK (retirement_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE retention_retirements
    ADD CONSTRAINT retention_retirements_exam_id_canonical_check
    CHECK (exam_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_retirements_exam_sitting_id_canonical_check
    CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_retirements_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_retirements_institution_id_canonical_check
    CHECK (institution_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_retirements_submission_id_canonical_check
    CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE retention_source_protections
    ADD CONSTRAINT retention_source_protections_export_id_canonical_check
    CHECK (export_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT retention_source_protections_submission_id_canonical_check
    CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE submission_review_waivers
    ADD CONSTRAINT submission_review_waivers_actor_user_id_canonical_check
    CHECK (actor_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_waivers_audit_event_id_canonical_check
    CHECK (audit_event_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_waivers_submission_id_canonical_check
    CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE user_mfa_recovery
    ADD CONSTRAINT user_mfa_recovery_user_id_canonical_check
    CHECK (user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

-- One bounded pending transaction per authenticated Desktop Session and Sitting.
-- Supersession overwrites this short-lived state; idempotency outcomes preserve
-- bounded command identity without creating an Attempt or locking the account.
CREATE TABLE exam_security_preflights (
    session_id varchar(26) NOT NULL REFERENCES sessions(id),
    sitting_id varchar(26) NOT NULL REFERENCES exam_sittings(id),
    candidate_user_id varchar(26) NOT NULL REFERENCES users(id),
    preflight_id varchar(128) NOT NULL UNIQUE CHECK (preflight_id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$'),
    registration_id varchar(26) NOT NULL REFERENCES desktop_registrations(id),
    key_thumbprint varchar(43) NOT NULL,
    build_id varchar(128) NOT NULL,
    exam_revision_id varchar(26) NOT NULL REFERENCES exam_revisions(id),
    attempt_id varchar(26) REFERENCES exam_attempts(id),
    prepared_canonical bytea NOT NULL CHECK (octet_length(prepared_canonical) BETWEEN 1 AND 262144),
    report_canonical bytea CHECK (octet_length(report_canonical) BETWEEN 1 AND 65536),
    result_canonical bytea CHECK (octet_length(result_canonical) BETWEEN 1 AND 16384),
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    reported_at timestamptz,
    consumed_at timestamptz,
    PRIMARY KEY (session_id,sitting_id),
    CHECK (expires_at = issued_at + interval '120 seconds'),
    CHECK ((report_canonical IS NULL) = (result_canonical IS NULL)),
    CHECK ((report_canonical IS NULL) = (reported_at IS NULL))
);
CREATE INDEX exam_security_preflights_expiry_idx ON exam_security_preflights(expires_at);

-- Lifetime delivery metadata is shared across all Participation generations.
-- Reserved owner capacity is never refunded, including on detail retirement.
CREATE TABLE exam_attempt_delivery_budgets (
 native_condition_records bigint NOT NULL DEFAULT 0 CHECK(native_condition_records BETWEEN 0 AND 200000),
 native_condition_digest varchar(71) NOT NULL DEFAULT 'sha256:b29f78624e0ba2ee6710a9b4e892d0ed2b66077bcc9ba397eb22d3302cfdcbb5' CHECK(native_condition_digest ~ '^sha256:[0-9a-f]{64}$'),
 browser_flag_groups bigint NOT NULL DEFAULT 0 CHECK(browser_flag_groups BETWEEN 0 AND 256),
 browser_evidence_records bigint NOT NULL DEFAULT 0 CHECK(browser_evidence_records BETWEEN 0 AND 10000),
 browser_evidence_bytes bigint NOT NULL DEFAULT 0 CHECK(browser_evidence_bytes BETWEEN 0 AND 8388608),
 browser_retired_at timestamptz,
 security_retired_at timestamptz,
 browser_state varchar(16) NOT NULL DEFAULT 'not_applicable' CHECK(browser_state IN ('not_applicable','settled','pending','incomplete')),
 review_inventory_revision bigint NOT NULL DEFAULT 0 CHECK(review_inventory_revision>=0),
 browser_inventory_revision bigint NOT NULL DEFAULT 1 CHECK(browser_inventory_revision BETWEEN 1 AND 9007199254740991),
 browser_source_count bigint NOT NULL DEFAULT 0 CHECK(browser_source_count>=0),
 browser_pending_count bigint NOT NULL DEFAULT 0 CHECK(browser_pending_count BETWEEN 0 AND browser_source_count),
 browser_incomplete_count bigint NOT NULL DEFAULT 0 CHECK(browser_incomplete_count BETWEEN 0 AND browser_source_count),
 exam_attempt_id varchar(26) PRIMARY KEY REFERENCES exam_attempts(id),
 control_metadata_bytes bigint NOT NULL CHECK(control_metadata_bytes BETWEEN 0 AND 2097152),
 native_allocated_positions bigint NOT NULL DEFAULT 0 CHECK(native_allocated_positions BETWEEN 0 AND 80000),
 browser_allocated_positions bigint NOT NULL DEFAULT 0 CHECK(browser_allocated_positions BETWEEN 0 AND 200000),
 browser_retained_records bigint NOT NULL DEFAULT 0 CHECK(browser_retained_records BETWEEN 0 AND 200000),
 browser_retained_bytes bigint NOT NULL DEFAULT 0 CHECK(browser_retained_bytes BETWEEN 0 AND 134217728),
 browser_pending_bytes bigint NOT NULL DEFAULT 0 CHECK(browser_pending_bytes BETWEEN 0 AND 2097152),
 browser_rate_tokens integer NOT NULL DEFAULT 8000 CHECK(browser_rate_tokens BETWEEN 0 AND 8000),
 browser_rate_at timestamptz,
 native_summary_only boolean NOT NULL DEFAULT false,
    explicit_missing_intervals bigint NOT NULL DEFAULT 0 CHECK (explicit_missing_intervals BETWEEN 0 AND 4096),
    native_stop_reason varchar(40) CHECK (native_stop_reason IN ('records','bytes','positions','metadata','local_loss_inventory_exhausted')),
    browser_summary_only boolean NOT NULL DEFAULT false,
    browser_stop_reason varchar(40) CHECK (browser_stop_reason IN ('records','bytes','positions','metadata','local_loss_inventory_exhausted')),
 native_retained_records bigint NOT NULL DEFAULT 0 CHECK(native_retained_records BETWEEN 0 AND 200000),
 native_retained_bytes bigint NOT NULL DEFAULT 0 CHECK(native_retained_bytes BETWEEN 0 AND 268435456),
 native_rate_tokens integer NOT NULL DEFAULT 8000 CHECK(native_rate_tokens BETWEEN 0 AND 8000),
    native_rate_at timestamptz,
    native_pending_bytes bigint NOT NULL DEFAULT 0 CHECK(native_pending_bytes BETWEEN 0 AND 2097152)
);
CREATE TABLE exam_attempt_security_owners (
 upload_expires_at timestamptz,
 upload_expired boolean NOT NULL DEFAULT false,
 participation_id varchar(26) PRIMARY KEY REFERENCES exam_attempt_participations(id),
 exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
 delivery_stream_id text NOT NULL UNIQUE,
 security_session_id text NOT NULL,
 session_id varchar(26) NOT NULL REFERENCES sessions(id),
 registration_id varchar(26) NOT NULL REFERENCES desktop_registrations(id),
 key_thumbprint text NOT NULL,
 binding_canonical bytea NOT NULL CHECK(octet_length(binding_canonical) <= 131072),
 control_ledger_canonical bytea NOT NULL CHECK(octet_length(control_ledger_canonical)<=262656),
 control_body_canonical bytea CHECK(octet_length(control_body_canonical)<=65536),
 browser_correction_starts integer NOT NULL DEFAULT 0 CHECK(browser_correction_starts BETWEEN 0 AND 32),
 browser_runtime_reset_starts integer NOT NULL DEFAULT 0 CHECK(browser_runtime_reset_starts BETWEEN 0 AND 16),
 browser_initial_started boolean NOT NULL DEFAULT false,
 browser_source_unavailable boolean NOT NULL DEFAULT false,
 browser_summary_only boolean NOT NULL DEFAULT false,
 browser_stop_reason varchar(40) CHECK(browser_stop_reason IN ('records','bytes','positions','metadata','local_loss_inventory_exhausted')),
 browser_allocated_positions bigint NOT NULL DEFAULT 0 CHECK(browser_allocated_positions BETWEEN 0 AND 50000),
 browser_retained_records bigint NOT NULL DEFAULT 0 CHECK(browser_retained_records BETWEEN 0 AND 50000),
 browser_retained_bytes bigint NOT NULL DEFAULT 0 CHECK(browser_retained_bytes BETWEEN 0 AND 33554432),
 security_interaction_allowed boolean NOT NULL DEFAULT true,
 allocated_through_sequence bigint NOT NULL DEFAULT 0 CHECK(allocated_through_sequence BETWEEN 0 AND 20000),
 acknowledged_through_sequence bigint NOT NULL DEFAULT 0 CHECK(acknowledged_through_sequence BETWEEN 0 AND allocated_through_sequence),
 summary_only boolean NOT NULL DEFAULT false,
 terminal_missing_through_sequence bigint NOT NULL DEFAULT 0 CHECK(terminal_missing_through_sequence BETWEEN 0 AND allocated_through_sequence),
 reserved_bytes bigint NOT NULL CHECK(reserved_bytes > 0 AND reserved_bytes <= 2097152),
 created_at timestamptz NOT NULL,
    closure_canonical bytea CHECK (octet_length(closure_canonical) <= 2048),
    declaration_revision bigint NOT NULL DEFAULT 0 CHECK (declaration_revision BETWEEN 0 AND 9007199254740991),
    summary_canonical bytea CHECK (octet_length(summary_canonical) <= 2048),
    summary_received_at timestamptz,
    summary_final boolean NOT NULL DEFAULT false,
    stop_reason varchar(40) CHECK (stop_reason IN ('records','bytes','positions','metadata','local_loss_inventory_exhausted')),
 retained_records bigint NOT NULL DEFAULT 0 CHECK(retained_records BETWEEN 0 AND 50000),
 retained_bytes bigint NOT NULL DEFAULT 0 CHECK(retained_bytes BETWEEN 0 AND 67108864),
 interpreted_through_sequence bigint NOT NULL DEFAULT 0 CHECK(interpreted_through_sequence BETWEEN 0 AND 20000),
 -- The server's evaluation of the native rules: each capability's latest
 -- facts and each rule's tracker. NULL once retired.
 native_interpretation_canonical bytea CHECK(octet_length(native_interpretation_canonical) <= 262144)
);
CREATE INDEX exam_attempt_security_owners_attempt ON exam_attempt_security_owners(exam_attempt_id);

CREATE TABLE exam_native_delivery_declarations (
    participation_id varchar(26) NOT NULL REFERENCES exam_attempt_security_owners(participation_id),
    declaration_id varchar(128) NOT NULL,
    kind varchar(8) NOT NULL CHECK (kind IN ('gaps','final')),
    canonical bytea NOT NULL CHECK (octet_length(canonical) <= 16384),
    PRIMARY KEY (participation_id, declaration_id)
);

CREATE TABLE exam_native_delivery_batches (
    participation_id varchar(26) NOT NULL REFERENCES exam_attempt_security_owners(participation_id),
    batch_sequence bigint NOT NULL CHECK (batch_sequence BETWEEN 1 AND 20000),
    request_digest varchar(71) NOT NULL CHECK (request_digest ~ '^sha256:[0-9a-f]{64}$'),
    received_at timestamptz NOT NULL,
    receipt_canonical bytea NOT NULL CHECK (octet_length(receipt_canonical) <= 2048),
    envelope_canonical bytea NOT NULL CHECK (octet_length(envelope_canonical) <= 2048),
    counted_bytes bigint NOT NULL CHECK(counted_bytes BETWEEN 1 AND 327680),
    processed boolean NOT NULL DEFAULT false,
    PRIMARY KEY (participation_id, batch_sequence)
);

CREATE TABLE exam_native_delivery_records (
 participation_id varchar(26) NOT NULL,
 batch_sequence bigint NOT NULL,
 record_index smallint NOT NULL CHECK(record_index BETWEEN 0 AND 63),
 kind varchar(24) NOT NULL CHECK(kind IN ('capability_fact','participation_confirmed','rule_status','source_reset','source_gap')),
 record_canonical bytea NOT NULL CHECK(octet_length(record_canonical) <= 262144),
 metadata_canonical bytea NOT NULL CHECK(octet_length(metadata_canonical) <= 65536),
 PRIMARY KEY(participation_id,batch_sequence,record_index),
 FOREIGN KEY(participation_id,batch_sequence) REFERENCES exam_native_delivery_batches(participation_id,batch_sequence)
);

CREATE TABLE browser_delivery_retired_sources (
 start_ordinal integer NOT NULL CHECK(start_ordinal BETWEEN 1 AND 49),
 UNIQUE(participation_id,start_ordinal),
 source_session_id uuid PRIMARY KEY,
 exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
 participation_id varchar(26) NOT NULL REFERENCES exam_attempt_security_owners(participation_id),
 candidate_user_id varchar(26) NOT NULL REFERENCES users(id),
 registration_id varchar(26) NOT NULL REFERENCES desktop_registrations(id),
 key_thumbprint text NOT NULL
);
CREATE INDEX browser_delivery_retired_sources_attempt ON browser_delivery_retired_sources(exam_attempt_id);

CREATE FUNCTION guard_delivery_retirement_marker() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.browser_retired_at IS NOT NULL AND NEW.browser_retired_at IS DISTINCT FROM OLD.browser_retired_at OR
    OLD.security_retired_at IS NOT NULL AND NEW.security_retired_at IS DISTINCT FROM OLD.security_retired_at THEN
   RAISE EXCEPTION 'delivery retirement is permanent';
 END IF;
 IF OLD.browser_retired_at IS NULL AND NEW.browser_retired_at IS NOT NULL AND NOT EXISTS (
 SELECT 1 FROM retention_retirements r JOIN exam_submissions sub ON sub.id=r.submission_id
 WHERE sub.exam_attempt_id=OLD.exam_attempt_id AND r.category='browser_activity' AND r.state='retired' AND r.retired_at=NEW.browser_retired_at) THEN
 RAISE EXCEPTION 'browser retirement requires its committed receipt'; END IF;
 IF OLD.security_retired_at IS NULL AND NEW.security_retired_at IS NOT NULL AND NOT EXISTS (
 SELECT 1 FROM retention_retirements r JOIN exam_submissions sub ON sub.id=r.submission_id
 WHERE sub.exam_attempt_id=OLD.exam_attempt_id AND r.category='security_operational' AND r.state='retired' AND r.retired_at=NEW.security_retired_at) THEN
 RAISE EXCEPTION 'security retirement requires its committed receipt'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER delivery_retirement_marker_guard BEFORE UPDATE ON exam_attempt_delivery_budgets FOR EACH ROW EXECUTE FUNCTION guard_delivery_retirement_marker();

CREATE INDEX browser_activity_upload_expiry ON browser_activity_sources(upload_expires_at,id) WHERE NOT upload_expired;
CREATE INDEX native_delivery_upload_expiry ON exam_attempt_security_owners(upload_expires_at,delivery_stream_id) WHERE NOT upload_expired;

-- Browser Flag groups own copies, with no dependency on ordinary history rows.
CREATE TABLE browser_integrity_groups (
    integrity_flag_id varchar(26) PRIMARY KEY REFERENCES integrity_flags(id),
    exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
    participation_id varchar(26) NOT NULL REFERENCES exam_attempt_participations(id),
    policy_revision_id varchar(26) NOT NULL REFERENCES exam_revisions(id),
    rule_id varchar(64) NOT NULL,
    retained_details integer NOT NULL DEFAULT 0 CHECK(retained_details BETWEEN 0 AND 100),
    overflow_count bigint NOT NULL DEFAULT 0 CHECK(overflow_count BETWEEN 0 AND 9007199254740991),
    overflow_first_received_at timestamptz,
    overflow_last_received_at timestamptz,
    UNIQUE(exam_attempt_id,participation_id,policy_revision_id,rule_id),
    CHECK ((overflow_count=0 AND overflow_first_received_at IS NULL AND overflow_last_received_at IS NULL) OR
           (overflow_count>0 AND overflow_first_received_at IS NOT NULL AND overflow_last_received_at>=overflow_first_received_at))
);
CREATE TABLE browser_integrity_overflow (
    exam_attempt_id varchar(26) PRIMARY KEY REFERENCES exam_attempts(id),
    validated_event_count bigint NOT NULL CHECK(validated_event_count BETWEEN 1 AND 9007199254740991),
    first_received_at timestamptz NOT NULL,
    last_received_at timestamptz NOT NULL CHECK(last_received_at>=first_received_at),
    reason varchar(32) NOT NULL CHECK(reason='group_capacity')
);

-- Previous finalizations remain private integrity records when late accepted
-- delivery invalidates the current revision. Inventories retain revision keys.
CREATE TABLE submission_review_finalizations (
    submission_review_id varchar(26) NOT NULL REFERENCES submission_reviews(id),
    finalization_revision bigint NOT NULL CHECK(finalization_revision>0),
    exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
    snapshot_canonical bytea NOT NULL CHECK(octet_length(snapshot_canonical) BETWEEN 1 AND 2097152),
    PRIMARY KEY(submission_review_id,finalization_revision)
);
CREATE TRIGGER submission_review_finalizations_immutable BEFORE UPDATE OR DELETE ON submission_review_finalizations
    FOR EACH ROW EXECUTE FUNCTION reject_submission_review_inventory_mutation();

-- Independent integrity material: no foreign key to disposable native delivery.
CREATE TABLE native_condition_evidence (
 id varchar(26) PRIMARY KEY,
 exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
 participation_id varchar(26) NOT NULL REFERENCES exam_attempt_participations(id),
 -- Batch 0 is the state Desktop reported at Start.
 batch_sequence bigint NOT NULL CHECK(batch_sequence BETWEEN 0 AND 20000),
 record_index smallint NOT NULL CHECK(record_index BETWEEN 0 AND 63),
 transition_index smallint NOT NULL CHECK(transition_index BETWEEN 0 AND 127),
 canonical bytea NOT NULL CHECK(octet_length(canonical) BETWEEN 1 AND 264192),
 UNIQUE(participation_id,batch_sequence,record_index,transition_index)
);
CREATE INDEX native_condition_evidence_attempt ON native_condition_evidence(exam_attempt_id,id);
CREATE FUNCTION guard_native_condition_evidence() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='UPDATE' THEN RAISE EXCEPTION 'native condition evidence is immutable'; END IF;
 IF TG_OP='DELETE' AND NOT EXISTS(SELECT 1 FROM retention_retirements r JOIN exam_submissions sub ON sub.id=r.submission_id WHERE sub.exam_attempt_id=OLD.exam_attempt_id AND r.category='integrity' AND r.state='retired') THEN
 RAISE EXCEPTION 'native condition deletion requires integrity retirement'; END IF;
 IF TG_OP='DELETE' THEN RETURN OLD; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER native_condition_evidence_guard BEFORE UPDATE OR DELETE ON native_condition_evidence FOR EACH ROW EXECUTE FUNCTION guard_native_condition_evidence();

-- Attempt evidence is the core's append-only record of what happened in an
-- Attempt's execution environment: bounded canonical records of one closed
-- kind, never a Flag. A gap record marks missing coverage. A record belongs
-- to the Attempt, not to a Participation, and names the author that produced
-- it. The kind, author and sequence identify a record, so a repeated append
-- finds the stored one. Records are accepted only before the Attempt's
-- Submission exists and leave only with integrity retirement.
CREATE TABLE exam_attempt_evidence (
    id varchar(26) PRIMARY KEY,
    exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id),
    kind varchar(32) NOT NULL CHECK (kind IN (
        'execution.process', 'execution.input', 'execution.gap', 'execution.overwritten', 'execution.refused'
    )),
    author_kind varchar(16) NOT NULL CHECK (author_kind IN ('candidate', 'environment', 'assistant')),
    author_ref varchar(96) NOT NULL CHECK (octet_length(author_ref) BETWEEN 1 AND 96),
    sequence bigint NOT NULL CHECK (sequence BETWEEN 1 AND 9007199254740991),
    canonical bytea NOT NULL CHECK (octet_length(canonical) BETWEEN 1 AND 67584),
    recorded_at timestamptz NOT NULL,
    UNIQUE (exam_attempt_id, kind, author_kind, author_ref, sequence),
    CONSTRAINT exam_attempt_evidence_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$')
);
CREATE INDEX exam_attempt_evidence_attempt_idx ON exam_attempt_evidence (exam_attempt_id, id);

-- The running inventory of an Attempt's evidence: counts, bytes, gaps,
-- refused appends and a digest chained over the kept records. The Submission
-- seal fixes it: inserting the Submission binds the inventory to it, creating
-- an empty one when the Attempt has none, and from then on it never changes.
-- It leaves only with integrity retirement.
CREATE TABLE exam_attempt_evidence_inventories (
    exam_attempt_id varchar(26) PRIMARY KEY REFERENCES exam_attempts(id),
    records bigint NOT NULL CHECK (records BETWEEN 0 AND 4096),
    bytes bigint NOT NULL CHECK (bytes BETWEEN 0 AND 8388608),
    gaps bigint NOT NULL CHECK (gaps BETWEEN 0 AND records),
    overflow bigint NOT NULL CHECK (overflow BETWEEN 0 AND 9007199254740991),
    digest varchar(71) NOT NULL CHECK (digest ~ '^sha256:[0-9a-f]{64}$'),
    submission_id varchar(26) UNIQUE REFERENCES exam_submissions(id)
);

CREATE FUNCTION attempt_evidence_retired(attempt_id varchar) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT EXISTS (
        SELECT 1
          FROM retention_retirements r
          JOIN exam_submissions sub ON sub.id = r.submission_id
         WHERE sub.exam_attempt_id = attempt_id AND r.category = 'integrity' AND r.state = 'retired'
    )
$$;

CREATE FUNCTION guard_attempt_evidence() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF EXISTS (SELECT 1 FROM exam_submissions WHERE exam_attempt_id = NEW.exam_attempt_id) THEN
            RAISE EXCEPTION 'Attempt evidence is sealed with the Submission' USING ERRCODE = '55000';
        END IF;
        RETURN NEW;
    END IF;
    IF TG_OP = 'DELETE' AND attempt_evidence_retired(OLD.exam_attempt_id) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'Attempt evidence is immutable' USING ERRCODE = '55000';
END;
$$;
CREATE TRIGGER exam_attempt_evidence_guard BEFORE INSERT OR UPDATE OR DELETE ON exam_attempt_evidence
    FOR EACH ROW EXECUTE FUNCTION guard_attempt_evidence();

CREATE FUNCTION guard_attempt_evidence_inventory() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF attempt_evidence_retired(OLD.exam_attempt_id) THEN
            RETURN OLD;
        END IF;
    ELSIF OLD.submission_id IS NULL AND
          (NEW.submission_id IS NULL OR
           ROW(NEW.records, NEW.bytes, NEW.gaps, NEW.overflow, NEW.digest) =
           ROW(OLD.records, OLD.bytes, OLD.gaps, OLD.overflow, OLD.digest)) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'sealed Attempt evidence inventory is immutable' USING ERRCODE = '55000';
END;
$$;
CREATE TRIGGER exam_attempt_evidence_inventories_guard
    BEFORE UPDATE OR DELETE ON exam_attempt_evidence_inventories
    FOR EACH ROW EXECUTE FUNCTION guard_attempt_evidence_inventory();

-- Every seal path (voluntary, manager end, automatic) inserts the Submission;
-- this binds the Attempt's evidence inventory to it in the same transaction.
-- The empty digest is model.NewAttemptEvidenceInventory's.
CREATE FUNCTION seal_attempt_evidence_inventory() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO exam_attempt_evidence_inventories (
        exam_attempt_id, records, bytes, gaps, overflow, digest, submission_id
    ) VALUES (
        NEW.exam_attempt_id, 0, 0, 0, 0,
        'sha256:' || encode(sha256(convert_to('proctor.attempt_evidence', 'UTF8')), 'hex'), NEW.id
    )
    ON CONFLICT (exam_attempt_id) DO UPDATE SET submission_id = EXCLUDED.submission_id;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_submissions_seal_attempt_evidence
    AFTER INSERT ON exam_submissions
    FOR EACH ROW EXECUTE FUNCTION seal_attempt_evidence_inventory();

-- One execution environment per Attempt whose Revision enables execution,
-- created at the first admission. The profile it was created from is copied
-- in. Desired follows Attempt facts and only moves forward to ended; State is
-- what the owner made of it. Revision fences the owner's writes, which also
-- require the owner's current runtime lease.
CREATE TABLE exam_attempt_environments (
    exam_attempt_id varchar(26) PRIMARY KEY REFERENCES exam_attempts(id),
    exam_sitting_id varchar(26) NOT NULL REFERENCES exam_sittings(id),
    environment_profile_id varchar(26) NOT NULL REFERENCES environment_profiles(id),
    image varchar(64) NOT NULL CHECK (image ~ '^[A-Za-z0-9._:-]{1,64}$'),
    cpu_millis bigint NOT NULL CHECK (cpu_millis BETWEEN 100 AND 64000),
    memory_bytes bigint NOT NULL CHECK (memory_bytes BETWEEN 134217728 AND 68719476736),
    disk_bytes bigint NOT NULL CHECK (disk_bytes BETWEEN 67108864 AND 274877906944),
    network varchar(16) NOT NULL CHECK (network IN ('none', 'allowlist')),
    idle_window_seconds integer NOT NULL CHECK (idle_window_seconds BETWEEN 60 AND 86400),
    terminals smallint NOT NULL CHECK (terminals BETWEEN 1 AND 8),
    record_input boolean NOT NULL,
    preview_policy jsonb NOT NULL CHECK (jsonb_typeof(preview_policy) = 'object'),
    desired varchar(16) NOT NULL CHECK (desired IN ('running', 'frozen', 'ended')),
    state varchar(24) NOT NULL CHECK (state IN (
        'pending', 'creating', 'running', 'frozen', 'suspended', 'waiting_capacity', 'lost', 'ended'
    )),
    generation bigint NOT NULL CHECK (generation > 0),
    incarnation bigint NOT NULL CHECK (incarnation >= 0),
    host varchar(63),
    grant_id varchar(128),
    epoch varchar(128),
    control_fence bigint NOT NULL CHECK (control_fence >= 0),
    projection_cursor bigint NOT NULL CHECK (projection_cursor >= 0),
    observation_cursor bigint NOT NULL CHECK (observation_cursor >= 0),
    process_cursor bigint NOT NULL CHECK (process_cursor >= 0),
    -- The content version of each file the machine holds at
    -- projection_cursor, as {entry ID: version}.
    projected_versions jsonb NOT NULL CHECK (jsonb_typeof(projected_versions) = 'object'),
    evidence_sequence bigint NOT NULL CHECK (evidence_sequence >= 0),
    waiting_since timestamptz,
    -- Settles asked before a seal, and the last one finished or given up.
    settle_requested bigint NOT NULL DEFAULT 0 CHECK (settle_requested >= 0),
    settle_completed bigint NOT NULL DEFAULT 0
        CHECK (settle_completed >= 0 AND settle_completed <= settle_requested),
    -- When the last settle was asked; its budget counts from then.
    settle_requested_at timestamptz,
    -- The latest sync status of guest paths the owner did not store, oldest
    -- first: [{"path", "status", "reason"}]. Derived state, never audited.
    sync_paths jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(sync_paths) = 'array'),
    -- A manager's replacement: the owner replaces the machine until its
    -- incarnation reaches this one.
    replace_before bigint NOT NULL DEFAULT 0
        CHECK (replace_before >= 0 AND replace_before <= incarnation + 1),
    revision bigint NOT NULL CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL CHECK (updated_at >= created_at),
    CONSTRAINT exam_attempt_environments_grant_check CHECK (
        (host IS NULL) = (grant_id IS NULL) AND (grant_id IS NULL) = (epoch IS NULL)
    ),
    CONSTRAINT exam_attempt_environments_ended_check CHECK (state <> 'ended' OR desired = 'ended'),
    CONSTRAINT exam_attempt_environments_settle_asked_check CHECK (
        (settle_requested = 0) = (settle_requested_at IS NULL)
    )
);
CREATE INDEX exam_attempt_environments_sitting_idx ON exam_attempt_environments (exam_sitting_id);
CREATE INDEX exam_attempt_environments_profile_idx ON exam_attempt_environments (environment_profile_id);
CREATE INDEX exam_attempt_environments_live_idx ON exam_attempt_environments (exam_attempt_id)
    WHERE NOT (desired = 'ended' AND state = 'ended');

-- Fences for attempt_runtime_leases. One sequence for every Attempt keeps
-- an Attempt's fences growing after its lease is released and deleted.
CREATE SEQUENCE attempt_runtime_fences AS bigint;

-- One node's fenced, PostgreSQL-clocked claim to own one Attempt's runtime,
-- such as its execution environment. Disposable: an expired row is free to
-- claim, and the claim takes the next fence.
CREATE TABLE attempt_runtime_leases (
    exam_attempt_id varchar(26) PRIMARY KEY REFERENCES exam_attempts(id),
    node_id varchar(128) NOT NULL CHECK (char_length(node_id) > 0),
    fence bigint NOT NULL CHECK (fence > 0),
    acquired_at timestamptz NOT NULL,
    renewed_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    CONSTRAINT attempt_runtime_leases_lifetime_check
        CHECK (renewed_at >= acquired_at AND expires_at > renewed_at)
);

-- Canonical domain identifiers remain constrained independently of foreign keys.
-- Execution environments, runtime leases, profiles and Attempt evidence.
ALTER TABLE attempt_runtime_leases
    ADD CONSTRAINT attempt_runtime_leases_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE environment_profiles
    ADD CONSTRAINT environment_profiles_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT environment_profiles_created_by_user_id_canonical_check
    CHECK (created_by_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_environments
    ADD CONSTRAINT exam_attempt_environments_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_environments_exam_sitting_id_canonical_check
    CHECK (exam_sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_environments_environment__88f165ae_canonical_check
    CHECK (environment_profile_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_evidence
    ADD CONSTRAINT exam_attempt_evidence_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_evidence_inventories
    ADD CONSTRAINT exam_attempt_evidence_inventories_exam_1af13dd9_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_evidence_inventories_submission_id_canonical_check
    CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_security_preflights
    ADD CONSTRAINT exam_security_preflights_session_id_canonical_check
    CHECK (session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_security_preflights_sitting_id_canonical_check
    CHECK (sitting_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_security_preflights_candidate_user_id_canonical_check
    CHECK (candidate_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_security_preflights_registration_id_canonical_check
    CHECK (registration_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_security_preflights_exam_revision_id_canonical_check
    CHECK (exam_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_security_preflights_attempt_id_canonical_check
    CHECK (attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_delivery_budgets
    ADD CONSTRAINT exam_attempt_delivery_budgets_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_attempt_security_owners
    ADD CONSTRAINT exam_attempt_security_owners_participation_id_canonical_check
    CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_security_owners_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_security_owners_session_id_canonical_check
    CHECK (session_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT exam_attempt_security_owners_registration_id_canonical_check
    CHECK (registration_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_native_delivery_declarations
    ADD CONSTRAINT exam_native_delivery_declarations_part_45578e73_canonical_check
    CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_native_delivery_batches
    ADD CONSTRAINT exam_native_delivery_batches_participation_id_canonical_check
    CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE exam_native_delivery_records
    ADD CONSTRAINT exam_native_delivery_records_participation_id_canonical_check
    CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE browser_delivery_retired_sources
    ADD CONSTRAINT browser_delivery_retired_sources_exam__81bd8df3_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_delivery_retired_sources_parti_803b3df4_canonical_check
    CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_delivery_retired_sources_candi_409f5e2b_canonical_check
    CHECK (candidate_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_delivery_retired_sources_regis_74321570_canonical_check
    CHECK (registration_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE browser_integrity_groups
    ADD CONSTRAINT browser_integrity_groups_integrity_flag_id_canonical_check
    CHECK (integrity_flag_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_integrity_groups_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_integrity_groups_participation_id_canonical_check
    CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_integrity_groups_policy_revision_id_canonical_check
    CHECK (policy_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE browser_integrity_overflow
    ADD CONSTRAINT browser_integrity_overflow_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE submission_review_finalizations
    ADD CONSTRAINT submission_review_finalizations_submis_563ad917_canonical_check
    CHECK (submission_review_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT submission_review_finalizations_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE native_condition_evidence
    ADD CONSTRAINT native_condition_evidence_id_canonical_check
    CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT native_condition_evidence_exam_attempt_id_canonical_check
    CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT native_condition_evidence_participation_id_canonical_check
    CHECK (participation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

ALTER TABLE browser_activity_sources
    ADD CONSTRAINT browser_activity_sources_candidate_user_id_canonical_check
    CHECK (candidate_user_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_sources_policy_revision_id_canonical_check
    CHECK (policy_revision_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    ADD CONSTRAINT browser_activity_sources_registration_id_canonical_check
    CHECK (registration_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$');

-- Referencing-side indexes. A foreign key whose referenced rows are deleted
-- needs a leading index on the referencing columns, or every parent delete
-- scans the child table; lookups by these columns need the same index.
-- Foreign keys left without one have no such delete or lookup path.

-- File purge removes revisions, renditions, and resource identities.
CREATE INDEX file_revisions_file_entry_id_idx ON file_revisions (file_entry_id);
CREATE INDEX exam_revision_resources_resource_idx
    ON exam_revision_resources (exam_id, resource_id, file_entry_id);
CREATE INDEX exam_revision_resources_file_revision_idx
    ON exam_revision_resources (file_revision_id, file_entry_id);
CREATE INDEX exam_revision_resources_rendition_idx
    ON exam_revision_resources (rendition_id, file_revision_id);
CREATE INDEX exam_correction_resource_stages_identity_idx
    ON exam_correction_resource_stages (exam_id, resource_id, file_entry_id);

-- Starter and Attempt Workspace objects and entries are removed by workspace
-- mutation, reclamation, and Record Retirement.
CREATE INDEX exam_revision_starter_workspace_entries_object_idx
    ON exam_revision_starter_workspace_entries (exam_id, object_id) WHERE object_id IS NOT NULL;
CREATE INDEX exam_submission_manifest_entries_workspace_entry_idx
    ON exam_submission_manifest_entries (workspace_id, entry_id, workspace_object_id);
CREATE INDEX exam_submission_manifest_entries_starter_object_idx
    ON exam_submission_manifest_entries (starter_object_id) WHERE starter_object_id IS NOT NULL;

-- Audit expiry probes every hard audit reference and deletes the event.
CREATE INDEX external_login_states_audit_event_id_idx
    ON external_login_states (audit_event_id) WHERE audit_event_id IS NOT NULL;
CREATE INDEX exam_starter_workspace_objects_retired_by_audit_event_id_idx
    ON exam_starter_workspace_objects (retired_by_audit_event_id) WHERE retired_by_audit_event_id IS NOT NULL;
CREATE INDEX exam_attempt_workspace_objects_retired_by_audit_event_id_idx
    ON exam_attempt_workspace_objects (retired_by_audit_event_id) WHERE retired_by_audit_event_id IS NOT NULL;
CREATE INDEX submission_review_waivers_audit_event_id_idx ON submission_review_waivers (audit_event_id);
CREATE INDEX retention_holds_creation_audit_event_id_idx ON retention_holds (creation_audit_event_id);
CREATE INDEX retention_holds_release_audit_event_id_idx
    ON retention_holds (release_audit_event_id) WHERE release_audit_event_id IS NOT NULL;

-- Invitation and browser-authentication maintenance purge parents in bulk.
CREATE INDEX browser_authentication_transactions_invitation_id_idx
    ON browser_authentication_transactions (invitation_id) WHERE invitation_id IS NOT NULL;
CREATE INDEX browser_authentication_transactions_session_id_idx
    ON browser_authentication_transactions (session_id) WHERE session_id IS NOT NULL;
CREATE INDEX browser_authentication_transactions_desktop_registration_id_idx
    ON browser_authentication_transactions (desktop_registration_id) WHERE desktop_registration_id IS NOT NULL;
CREATE INDEX external_login_states_invitation_id_idx
    ON external_login_states (invitation_id) WHERE invitation_id IS NOT NULL;
CREATE INDEX external_login_states_browser_authentication_transaction_id_idx
    ON external_login_states (browser_authentication_transaction_id)
    WHERE browser_authentication_transaction_id IS NOT NULL;
CREATE INDEX onboarding_import_rows_invitation_id_idx
    ON onboarding_import_rows (invitation_id) WHERE invitation_id IS NOT NULL;

-- Delivery and integrity Record Retirement remove sources, Flags, evidence,
-- and discrepancies; inventory staleness is marked by Flag.
CREATE INDEX browser_activity_sources_predecessor_id_idx
    ON browser_activity_sources (predecessor_id) WHERE predecessor_id IS NOT NULL;
CREATE INDEX integrity_discrepancies_browser_activity_source_session_id_idx
    ON integrity_discrepancies (browser_activity_source_session_id)
    WHERE browser_activity_source_session_id IS NOT NULL;
CREATE INDEX integrity_review_decisions_integrity_flag_id_idx
    ON integrity_review_decisions (integrity_flag_id, exam_attempt_id);
CREATE INDEX submission_review_inventory_flags_flag_idx
    ON submission_review_inventory_flags (integrity_flag_id, exam_attempt_id);
CREATE INDEX submission_review_inventory_evidence_evidence_idx
    ON submission_review_inventory_evidence (integrity_evidence_id, integrity_flag_id, exam_attempt_id);
CREATE INDEX submission_review_inventory_discrepancies_discrepancy_idx
    ON submission_review_inventory_discrepancies (integrity_discrepancy_id, submission_id, exam_attempt_id);
CREATE INDEX submission_review_release_preparations_submission_id_idx
    ON submission_review_release_preparations (submission_id);

-- Mail maintenance deletes deliveries and occurrences; projections address them.
CREATE INDEX exam_sitting_mail_recipients_desired_delivery_id_idx
    ON exam_sitting_mail_recipients (desired_delivery_id) WHERE desired_delivery_id IS NOT NULL;
CREATE INDEX exam_sitting_mail_recipients_desired_occurrence_id_idx
    ON exam_sitting_mail_recipients (desired_occurrence_id) WHERE desired_occurrence_id IS NOT NULL;
CREATE INDEX retention_notices_mail_delivery_id_idx
    ON retention_notices (mail_delivery_id) WHERE mail_delivery_id IS NOT NULL;

-- Lookups by an otherwise unindexed referencing column.
CREATE INDEX external_identities_user_id_provider_idx
    ON external_identities (user_id, provider) WHERE archived_at IS NULL;
CREATE INDEX class_members_user_id_academic_period_id_idx
    ON class_members (user_id, academic_period_id) WHERE archived_at IS NULL;
-- A Role's holders, newest first; the predicate is the time-independent part
-- of a current binding, which start_at and end_at narrow at read time.
CREATE INDEX role_bindings_role_id_created_at_idx
    ON role_bindings (role_id, created_at DESC, id DESC) WHERE archived_at IS NULL;
-- The holders of roles bound at one scope, such as a Class's teachers or an
-- Academic Unit's administrators.
CREATE INDEX role_bindings_scope_type_scope_id_idx
    ON role_bindings (scope_type, scope_id) WHERE archived_at IS NULL;
CREATE INDEX role_bindings_origin_academic_unit_member_id_idx
    ON role_bindings (origin_academic_unit_member_id) WHERE origin_academic_unit_member_id IS NOT NULL;
CREATE INDEX exam_sittings_class_id_idx ON exam_sittings (class_id);
CREATE INDEX retention_retirements_sitting_grace_idx
    ON retention_retirements (exam_sitting_id) WHERE state = 'grace';

-- Session retention purge walks retired Sessions and credentials in retirement
-- order and deletes them, so every column that references either is indexed.
CREATE INDEX sessions_retired_at_idx
    ON sessions ((LEAST(expires_at, idle_expires_at, COALESCE(revoked_at, 'infinity'::timestamptz))), id);
CREATE INDEX session_credentials_retired_at_idx
    ON session_credentials ((LEAST(expires_at, COALESCE(revoked_at, 'infinity'::timestamptz))), id);
CREATE INDEX session_credentials_parent_id_idx
    ON session_credentials (parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX session_credentials_replaced_by_id_idx
    ON session_credentials (replaced_by_id) WHERE replaced_by_id IS NOT NULL;
CREATE INDEX audit_events_session_id_idx ON audit_events (session_id) WHERE session_id IS NOT NULL;
CREATE INDEX exam_attempt_connections_session_id_idx ON exam_attempt_connections (session_id);
CREATE INDEX browser_activity_sources_session_id_idx ON browser_activity_sources (session_id);
CREATE INDEX personal_access_token_mutation_preparations_session_id_idx
    ON personal_access_token_mutation_preparations (session_id);
CREATE INDEX external_login_states_session_id_idx
    ON external_login_states (session_id) WHERE session_id IS NOT NULL;
CREATE INDEX external_login_states_session_credential_id_idx
    ON external_login_states (session_credential_id) WHERE session_credential_id IS NOT NULL;
CREATE INDEX exam_attempt_security_owners_session_id_idx ON exam_attempt_security_owners (session_id);

-- The referential probe of a parent update or delete filters on the referencing
-- columns alone, so it cannot use an index whose predicate names other
-- columns (such as archived_at IS NULL). These keys serve that probe.
CREATE INDEX academic_periods_academic_unit_id_fkey_idx
    ON academic_periods (academic_unit_id) WHERE academic_unit_id IS NOT NULL;
CREATE INDEX academic_periods_institution_id_fkey_idx
    ON academic_periods (institution_id) WHERE institution_id IS NOT NULL;
CREATE INDEX academic_unit_members_academic_unit_id_fkey_idx
    ON academic_unit_members (academic_unit_id);
CREATE INDEX academic_unit_members_user_id_fkey_idx
    ON academic_unit_members (user_id);
CREATE INDEX academic_units_institution_id_fkey_idx
    ON academic_units (institution_id);
CREATE INDEX academic_units_parent_id_fkey_idx
    ON academic_units (parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX affiliations_user_id_fkey_idx
    ON affiliations (user_id);
CREATE INDEX class_members_user_id_fkey_idx
    ON class_members (user_id);
CREATE INDEX classes_academic_period_id_fkey_idx
    ON classes (academic_period_id);
CREATE INDEX classes_programme_level_id_fkey_idx
    ON classes (programme_level_id);
CREATE INDEX exam_attempt_participations_session_id_fkey_idx
    ON exam_attempt_participations (session_id);
CREATE INDEX external_identities_user_id_fkey_idx
    ON external_identities (user_id);
CREATE INDEX mail_deliveries_occurrence_id_fkey_idx
    ON mail_deliveries (occurrence_id);
CREATE INDEX mfa_credentials_user_id_fkey_idx
    ON mfa_credentials (user_id);
CREATE INDEX mfa_recovery_codes_user_id_fkey_idx
    ON mfa_recovery_codes (user_id);
CREATE INDEX onboarding_imports_source_class_id_fkey_idx
    ON onboarding_imports (source_class_id) WHERE source_class_id IS NOT NULL;
CREATE INDEX password_credentials_user_id_fkey_idx
    ON password_credentials (user_id);
CREATE INDEX personal_access_tokens_user_id_fkey_idx
    ON personal_access_tokens (user_id);
CREATE INDEX programme_levels_programme_id_fkey_idx
    ON programme_levels (programme_id);
CREATE INDEX programmes_academic_unit_id_fkey_idx
    ON programmes (academic_unit_id);
CREATE INDEX retention_holds_exam_id_exam_sitting_id_fkey_idx
    ON retention_holds (exam_id, exam_sitting_id) WHERE exam_sitting_id IS NOT NULL;
CREATE INDEX retention_retirements_exam_sitting_id_fkey_idx
    ON retention_retirements (exam_sitting_id);
CREATE INDEX retention_retirements_submission_id_fkey_idx
    ON retention_retirements (submission_id);
CREATE INDEX role_bindings_role_id_fkey_idx
    ON role_bindings (role_id);
CREATE INDEX role_bindings_user_id_fkey_idx
    ON role_bindings (user_id);
CREATE INDEX sessions_external_identity_id_fkey_idx
    ON sessions (external_identity_id) WHERE external_identity_id IS NOT NULL;
CREATE INDEX sessions_user_id_fkey_idx
    ON sessions (user_id);
CREATE INDEX user_tokens_user_id_fkey_idx
    ON user_tokens (user_id);
CREATE INDEX exam_attempt_suspensions_exam_attempt_id_fkey_idx
    ON exam_attempt_suspensions (exam_attempt_id);
CREATE INDEX exam_revision_starter_workspace_entries_exam_id_fkey_idx
    ON exam_revision_starter_workspace_entries (exam_id);
CREATE INDEX integrity_evidence_exam_attempt_id_fkey_idx
    ON integrity_evidence (exam_attempt_id);


-- Immutable assistant settings admitted with the Attempt, independent of later drafts.
CREATE TABLE exam_attempt_assistants (
 id varchar(26) PRIMARY KEY REFERENCES exam_attempts(id)
 CONSTRAINT exam_attempt_assistants_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 policy jsonb NOT NULL CHECK (jsonb_typeof(policy)='object' AND octet_length(policy::text)<=65536),
 provider varchar(63) NOT NULL,
 model varchar(256) NOT NULL,
 display_name varchar(160) NOT NULL,
 pseudonymize boolean NOT NULL,
 created_at timestamptz NOT NULL
);
CREATE INDEX exam_attempt_assistants_profile_idx ON exam_attempt_assistants((policy->>'profile_id'));
CREATE FUNCTION guard_attempt_assistant_recipe() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION 'admitted assistant recipes are immutable' USING ERRCODE='55000';
END;
$$;
CREATE TRIGGER exam_attempt_assistants_guard BEFORE UPDATE OR DELETE ON exam_attempt_assistants
 FOR EACH ROW EXECUTE FUNCTION guard_attempt_assistant_recipe();


-- Assistant history has its own inventory; execution evidence has separate limits.
CREATE TABLE exam_attempt_assistant_inventories (
 id varchar(26) PRIMARY KEY REFERENCES exam_attempts(id)
 CONSTRAINT exam_attempt_assistant_inventories_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 records bigint NOT NULL DEFAULT 0 CHECK (records BETWEEN 0 AND 20000),
 bytes bigint NOT NULL DEFAULT 0 CHECK (bytes BETWEEN 0 AND 33554432),
 gaps bigint NOT NULL DEFAULT 0 CHECK (gaps BETWEEN 0 AND records),
 digest varchar(71) NOT NULL CHECK (digest ~ '^sha256:[0-9a-f]{64}$'),
 submission_id varchar(26) UNIQUE REFERENCES exam_submissions(id)
 CONSTRAINT exam_attempt_assistant_inventories_sub_a98d035b_canonical_check CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 turns bigint NOT NULL DEFAULT 0 CHECK (turns >= 0),
 input_tokens bigint NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
 output_tokens bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
 tool_calls bigint NOT NULL DEFAULT 0 CHECK (tool_calls >= 0),
 commands bigint NOT NULL DEFAULT 0 CHECK (commands >= 0),
 sessions bigint NOT NULL DEFAULT 0 CHECK (sessions >= 0),
 session_inputs bigint NOT NULL DEFAULT 0 CHECK (session_inputs >= 0),
 command_milliseconds bigint NOT NULL DEFAULT 0 CHECK (command_milliseconds >= 0)
);
CREATE TABLE exam_attempt_assistant_turns (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id)
 CONSTRAINT exam_attempt_assistant_turns_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 sequence bigint NOT NULL CHECK (sequence > 0),
 turn_id varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_turns_turn_id_canonical_check CHECK (turn_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 canonical bytea NOT NULL CHECK (octet_length(canonical) BETWEEN 1 AND 1048576),
 created_at timestamptz NOT NULL,
 UNIQUE(exam_attempt_id,sequence)
);
CREATE INDEX assistant_turns_turn_id_idx ON exam_attempt_assistant_turns(turn_id);
CREATE TABLE exam_attempt_assistant_calls (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id)
 CONSTRAINT exam_attempt_assistant_calls_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 sequence bigint NOT NULL CHECK (sequence > 0),
 turn_id varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_calls_turn_id_canonical_check CHECK (turn_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 call_id varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_calls_call_id_canonical_check CHECK (call_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 tool varchar(32) NOT NULL,
 phase varchar(16) NOT NULL CHECK (phase IN ('requested','decision','reserved','completed','applied','session_ended')),
 canonical bytea NOT NULL CHECK (octet_length(canonical) BETWEEN 1 AND 1048576),
 created_at timestamptz NOT NULL,
 UNIQUE(exam_attempt_id,sequence),UNIQUE(exam_attempt_id,call_id,phase)
);
CREATE INDEX assistant_calls_turn_id_idx ON exam_attempt_assistant_calls(turn_id);
CREATE INDEX assistant_calls_tool_phase_idx ON exam_attempt_assistant_calls(exam_attempt_id,tool,phase,sequence);

CREATE TABLE exam_attempt_assistant_proposals (
 exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id)
 CONSTRAINT exam_attempt_assistant_proposals_exam__7730b96a_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 call_id varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_proposals_call_id_canonical_check CHECK (call_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 sequence bigint NOT NULL,
 conversation_id varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_proposals_conve_c9909ee9_canonical_check CHECK (conversation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 duration_milliseconds bigint NOT NULL CHECK (duration_milliseconds BETWEEN 0 AND 86400000),
 path text NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 1024),
 base_content_version varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_proposals_base__db24d87b_canonical_check
 CHECK (base_content_version = '' OR base_content_version ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 sha256 varchar(64) NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
 size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
 PRIMARY KEY (exam_attempt_id,call_id),
 UNIQUE (exam_attempt_id,sequence),
 FOREIGN KEY (exam_attempt_id,sequence) REFERENCES exam_attempt_assistant_calls(exam_attempt_id,sequence) ON DELETE CASCADE
);
CREATE INDEX assistant_proposals_match_idx ON exam_attempt_assistant_proposals
 (exam_attempt_id,path,base_content_version,sha256,size_bytes,sequence DESC);
-- Mutable ownership and reservations are deliberately separate from immutable history.
CREATE TABLE exam_attempt_assistant_runs (
 id varchar(26) PRIMARY KEY REFERENCES exam_attempts(id)
 CONSTRAINT exam_attempt_assistant_runs_id_canonical_check CHECK (id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 conversation_id varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_runs_conversation_id_canonical_check CHECK (conversation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 turn_id varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_runs_turn_id_canonical_check CHECK (turn_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 owner_hash varchar(64) NOT NULL,
 active boolean NOT NULL,
 lease_expires_at timestamptz NOT NULL,
 reserved_input bigint NOT NULL DEFAULT 0 CHECK (reserved_input>=0),
 reserved_output bigint NOT NULL DEFAULT 0 CHECK (reserved_output>=0),
 usage_input bigint NOT NULL DEFAULT 0 CHECK (usage_input>=0),
 usage_cache_read bigint NOT NULL DEFAULT 0 CHECK (usage_cache_read>=0),
 usage_cache_write bigint NOT NULL DEFAULT 0 CHECK (usage_cache_write>=0),
 usage_output bigint NOT NULL DEFAULT 0 CHECK (usage_output>=0),
 usage_estimated boolean NOT NULL DEFAULT false,
 reserved_command_milliseconds bigint NOT NULL DEFAULT 0 CHECK (reserved_command_milliseconds BETWEEN 0 AND 600000),
 command_sequence bigint NOT NULL DEFAULT 0 CHECK (command_sequence>=0)
);
CREATE TABLE exam_attempt_assistant_sessions (
 exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id)
 CONSTRAINT exam_attempt_assistant_sessions_exam_attempt_id_canonical_check CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 tag varchar(64) NOT NULL CHECK (tag LIKE 'assistant:%'),
 call_id varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_sessions_call_id_canonical_check CHECK (call_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 conversation_id varchar(26) NOT NULL
 CONSTRAINT exam_attempt_assistant_sessions_conversation_id_canonical_check CHECK (conversation_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 connection_id varchar(26) NOT NULL REFERENCES exam_attempt_connections(id)
 CONSTRAINT exam_attempt_assistant_sessions_connection_id_canonical_check CHECK (connection_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
 reserved_milliseconds bigint NOT NULL CHECK (reserved_milliseconds >= 0),
 read_offset bigint NOT NULL DEFAULT 0 CHECK (read_offset >= 0),
 state varchar(8) NOT NULL CHECK (state IN ('running','ended')),
 started_at timestamptz NOT NULL,
 ended_at timestamptz,
 PRIMARY KEY (exam_attempt_id,tag),
 UNIQUE (exam_attempt_id,call_id),
 CHECK ((state='running' AND ended_at IS NULL) OR (state='ended' AND ended_at>=started_at AND ended_at IS NOT NULL))
);
CREATE INDEX exam_attempt_assistant_sessions_connection_id_idx ON exam_attempt_assistant_sessions(connection_id);
CREATE FUNCTION guard_assistant_history() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' AND NOT EXISTS(SELECT 1 FROM exam_submissions WHERE exam_attempt_id=NEW.exam_attempt_id) THEN
  RETURN NEW;
 END IF;
 -- The transcript is integrity evidence, so it leaves with integrity retirement.
 IF TG_OP='DELETE' AND attempt_evidence_retired(OLD.exam_attempt_id) THEN
  RETURN OLD;
 END IF;
 RAISE EXCEPTION 'assistant history is immutable and sealed with the Submission' USING ERRCODE='55000';
END;
$$;
CREATE TRIGGER assistant_turns_guard BEFORE INSERT OR UPDATE OR DELETE ON exam_attempt_assistant_turns
 FOR EACH ROW EXECUTE FUNCTION guard_assistant_history();
CREATE TRIGGER assistant_calls_guard BEFORE INSERT OR UPDATE OR DELETE ON exam_attempt_assistant_calls
 FOR EACH ROW EXECUTE FUNCTION guard_assistant_history();
CREATE FUNCTION guard_assistant_inventory() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' AND attempt_evidence_retired(OLD.id) THEN
  RETURN OLD;
 END IF;
 IF TG_OP='UPDATE' AND OLD.submission_id IS NULL AND
  (NEW.submission_id IS NULL OR ROW(NEW.records,NEW.bytes,NEW.gaps,NEW.digest,NEW.turns,NEW.input_tokens,NEW.output_tokens,NEW.tool_calls,NEW.commands,NEW.command_milliseconds,NEW.sessions,NEW.session_inputs)
  IS NOT DISTINCT FROM ROW(OLD.records,OLD.bytes,OLD.gaps,OLD.digest,OLD.turns,OLD.input_tokens,OLD.output_tokens,OLD.tool_calls,OLD.commands,OLD.command_milliseconds,OLD.sessions,OLD.session_inputs)) THEN RETURN NEW; END IF;
 RAISE EXCEPTION 'sealed assistant inventory is immutable' USING ERRCODE='55000';
END;
$$;
CREATE TRIGGER assistant_inventory_guard BEFORE UPDATE OR DELETE ON exam_attempt_assistant_inventories
 FOR EACH ROW EXECUTE FUNCTION guard_assistant_inventory();
CREATE FUNCTION seal_assistant_inventory() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO exam_attempt_assistant_inventories(id,digest,submission_id)
 VALUES(NEW.exam_attempt_id,'sha256:'||encode(sha256(convert_to('proctor.assistant_transcript','UTF8')),'hex'),NEW.id)
 ON CONFLICT(id) DO UPDATE SET submission_id=EXCLUDED.submission_id;
 RETURN NEW;
END;
$$;
CREATE TRIGGER exam_submissions_seal_assistant AFTER INSERT ON exam_submissions
 FOR EACH ROW EXECUTE FUNCTION seal_assistant_inventory();

-- Usage holds only byte counts and timestamps. The Submission binds these
-- rows in its own transaction so a review sees a fixed inventory.
CREATE TABLE exam_attempt_preview_usage (
    exam_attempt_id varchar(26) NOT NULL REFERENCES exam_attempts(id)
        CONSTRAINT exam_attempt_preview_usage_exam_attempt_id_canonical_check
        CHECK (exam_attempt_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    port integer NOT NULL CHECK (port BETWEEN 1024 AND 65535),
    connections bigint NOT NULL CHECK (connections > 0),
    bytes_in bigint NOT NULL CHECK (bytes_in >= 0),
    bytes_out bigint NOT NULL CHECK (bytes_out >= 0),
    first_used_at timestamptz NOT NULL,
    last_used_at timestamptz NOT NULL CHECK (last_used_at >= first_used_at),
    submission_id varchar(26) REFERENCES exam_submissions(id)
        CONSTRAINT exam_attempt_preview_usage_submission_id_canonical_check
        CHECK (submission_id ~ '^[ybndrfg8ejkmcpqxot1uwisza345h769]{26}$'),
    PRIMARY KEY (exam_attempt_id, port)
);
CREATE INDEX exam_attempt_preview_usage_submission_idx ON exam_attempt_preview_usage (submission_id, port);

CREATE FUNCTION guard_preview_usage() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.submission_id IS NULL AND NOT EXISTS (
            SELECT 1 FROM exam_submissions WHERE exam_attempt_id = NEW.exam_attempt_id
        ) THEN
            RETURN NEW;
        END IF;
    ELSIF TG_OP = 'DELETE' THEN
        IF OLD.submission_id IS NULL OR attempt_evidence_retired(OLD.exam_attempt_id) THEN
            RETURN OLD;
        END IF;
    ELSIF OLD.submission_id IS NULL AND
          ROW(NEW.exam_attempt_id, NEW.port) IS NOT DISTINCT FROM ROW(OLD.exam_attempt_id, OLD.port) THEN
        IF NEW.submission_id IS NULL OR (
            ROW(NEW.connections, NEW.bytes_in, NEW.bytes_out, NEW.first_used_at, NEW.last_used_at)
                IS NOT DISTINCT FROM
            ROW(OLD.connections, OLD.bytes_in, OLD.bytes_out, OLD.first_used_at, OLD.last_used_at)
            AND EXISTS (
                SELECT 1 FROM exam_submissions
                WHERE id = NEW.submission_id AND exam_attempt_id = NEW.exam_attempt_id
            )
        ) THEN
            RETURN NEW;
        END IF;
    END IF;
    RAISE EXCEPTION 'sealed preview usage is immutable' USING ERRCODE = '55000';
END;
$$;
CREATE TRIGGER exam_attempt_preview_usage_guard BEFORE INSERT OR UPDATE OR DELETE ON exam_attempt_preview_usage
    FOR EACH ROW EXECUTE FUNCTION guard_preview_usage();

CREATE FUNCTION seal_preview_usage() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE exam_attempt_preview_usage
    SET submission_id = NEW.id
    WHERE exam_attempt_id = NEW.exam_attempt_id;
    RETURN NEW;
END;
$$;
CREATE TRIGGER exam_submissions_seal_preview_usage AFTER INSERT ON exam_submissions
    FOR EACH ROW EXECUTE FUNCTION seal_preview_usage();
