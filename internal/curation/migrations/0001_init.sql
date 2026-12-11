-- The curation store on Postgres, in schema tune (the t10 module's). It matches the SQLite
-- store after its migration 8: every row carries tenant_id and project_id, and every key and
-- reference includes them. Times are RFC 3339 text, as in SQLite, so both sort the same.
CREATE TABLE records (
	tenant_id    text NOT NULL,
	project_id   text NOT NULL,
	id           text NOT NULL,
	state        text NOT NULL,
	category     text NOT NULL DEFAULT '',
	provenance   text NOT NULL,
	current_rev  bigint NOT NULL DEFAULT 0,
	duplicate_of text NOT NULL DEFAULT '',
	tool_set     text NOT NULL DEFAULT '',
	created_at   text NOT NULL,
	updated_at   text NOT NULL,
	PRIMARY KEY (tenant_id, project_id, id)
);
CREATE INDEX records_scope ON records (tenant_id, project_id, state);

CREATE TABLE revisions (
	tenant_id   text NOT NULL,
	project_id  text NOT NULL,
	id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	record_id   text NOT NULL,
	parent_id   bigint NOT NULL DEFAULT 0,
	messages    text NOT NULL,
	author      text NOT NULL,
	author_kind text NOT NULL,
	accepted_by text NOT NULL DEFAULT '',
	reason      text NOT NULL DEFAULT '',
	created_at  text NOT NULL,
	FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id)
);
CREATE INDEX revisions_record ON revisions (tenant_id, project_id, record_id);

CREATE TABLE state_changes (
	tenant_id         text NOT NULL,
	project_id        text NOT NULL,
	id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	record_id         text NOT NULL,
	from_state        text NOT NULL,
	to_state          text NOT NULL,
	author            text NOT NULL,
	author_kind       text NOT NULL,
	reason            text NOT NULL DEFAULT '',
	guideline_version integer NOT NULL DEFAULT 0,
	created_at        text NOT NULL,
	FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id)
);
CREATE INDEX state_changes_record ON state_changes (tenant_id, project_id, record_id);

CREATE TABLE proposals (
	tenant_id   text NOT NULL,
	project_id  text NOT NULL,
	id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	record_id   text NOT NULL,
	base_rev    bigint NOT NULL,
	messages    text NOT NULL,
	explanation text NOT NULL DEFAULT '',
	author      text NOT NULL,
	author_kind text NOT NULL,
	batch_id    text NOT NULL DEFAULT '',
	model       text NOT NULL DEFAULT '',
	cost_usd    double precision NOT NULL DEFAULT 0,
	status      text NOT NULL,
	decided_by  text NOT NULL DEFAULT '',
	created_at  text NOT NULL,
	FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id)
);
CREATE INDEX proposals_record ON proposals (tenant_id, project_id, record_id);
CREATE INDEX proposals_batch ON proposals (tenant_id, project_id, batch_id);

CREATE TABLE signals (
	tenant_id  text NOT NULL,
	project_id text NOT NULL,
	record_id  text NOT NULL,
	kind       text NOT NULL,
	name       text NOT NULL,
	value      double precision NOT NULL DEFAULT 0,
	detail     text NOT NULL DEFAULT '',
	restored   integer NOT NULL DEFAULT 0,
	created_at text NOT NULL,
	PRIMARY KEY (tenant_id, project_id, record_id, kind, name),
	FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id)
);

CREATE TABLE guidelines (
	tenant_id   text NOT NULL,
	project_id  text NOT NULL,
	kind        text NOT NULL,
	version     integer NOT NULL,
	body        text NOT NULL,
	author      text NOT NULL,
	author_kind text NOT NULL,
	created_at  text NOT NULL,
	PRIMARY KEY (tenant_id, project_id, kind, version)
);

CREATE TABLE llm_calls (
	tenant_id      text NOT NULL,
	project_id     text NOT NULL,
	id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	purpose        text NOT NULL,
	model          text NOT NULL,
	prompt_version text NOT NULL DEFAULT '',
	cost_usd       double precision NOT NULL DEFAULT 0,
	created_at     text NOT NULL
);
CREATE INDEX llm_calls_scope ON llm_calls (tenant_id, project_id, purpose);

CREATE TABLE batches (
	tenant_id   text NOT NULL,
	project_id  text NOT NULL,
	id          text NOT NULL,
	instruction text NOT NULL,
	record_ids  text NOT NULL,
	model       text NOT NULL DEFAULT '',
	done_ids    text NOT NULL DEFAULT '[]',
	created_by  text NOT NULL,
	created_at  text NOT NULL,
	PRIMARY KEY (tenant_id, project_id, id)
);

CREATE TABLE guideline_suggestions (
	tenant_id  text NOT NULL,
	project_id text NOT NULL,
	id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	kind       text NOT NULL,
	addition   text NOT NULL,
	evidence   text NOT NULL DEFAULT '',
	author     text NOT NULL,
	status     text NOT NULL,
	decided_by text NOT NULL DEFAULT '',
	created_at text NOT NULL
);
CREATE INDEX guideline_suggestions_scope ON guideline_suggestions (tenant_id, project_id, status);

CREATE TABLE tool_sets (
	tenant_id   text NOT NULL,
	project_id  text NOT NULL,
	seq         bigint GENERATED ALWAYS AS IDENTITY,
	hash        text NOT NULL,
	harness     text NOT NULL DEFAULT '',
	label       text NOT NULL DEFAULT '',
	definitions text NOT NULL,
	created_by  text NOT NULL,
	created_at  text NOT NULL,
	PRIMARY KEY (tenant_id, project_id, hash)
);
CREATE INDEX tool_sets_harness ON tool_sets (tenant_id, project_id, harness);

CREATE TABLE rounds (
	tenant_id        text NOT NULL,
	project_id       text NOT NULL,
	seq              bigint GENERATED ALWAYS AS IDENTITY,
	id               text NOT NULL,
	model            text NOT NULL,
	task_set         text NOT NULL,
	attempts         integer NOT NULL,
	spend_usd        double precision NOT NULL DEFAULT 0,
	status           text NOT NULL,
	created_by       text NOT NULL,
	created_at       text NOT NULL,
	audit_share      double precision NOT NULL DEFAULT 0.2,
	audit_min        integer NOT NULL DEFAULT 5,
	max_audit_reject double precision NOT NULL DEFAULT 0.2,
	note             text NOT NULL DEFAULT '',
	PRIMARY KEY (tenant_id, project_id, id)
);

CREATE TABLE pack_versions (
	tenant_id  text NOT NULL,
	project_id text NOT NULL,
	pack       text NOT NULL,
	version    integer NOT NULL,
	hash       text NOT NULL,
	created_at text NOT NULL,
	PRIMARY KEY (tenant_id, project_id, pack, version)
);
