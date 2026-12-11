-- Jobs: long or paid operations the worker runs (quality passes, generation, dataset builds,
-- fine-tuning runs, evaluations), one row each, with a log and a heartbeat.
CREATE TABLE jobs (
	tenant_id        text NOT NULL,
	project_id       text NOT NULL,
	id               text PRIMARY KEY,
	kind             text NOT NULL,
	lock_key         text NOT NULL,
	inputs           text NOT NULL DEFAULT '{}',
	estimate         text NOT NULL DEFAULT '{}',
	started_by       text NOT NULL,
	state            text NOT NULL,
	progress         text NOT NULL DEFAULT '',
	cost_usd         double precision NOT NULL DEFAULT 0,
	log              text NOT NULL DEFAULT '',
	result           text NOT NULL DEFAULT '{}',
	error            text NOT NULL DEFAULT '',
	cancel_requested integer NOT NULL DEFAULT 0,
	worker           text NOT NULL DEFAULT '',
	heartbeat_at     text NOT NULL DEFAULT '',
	created_at       text NOT NULL,
	started_at       text NOT NULL DEFAULT '',
	finished_at      text NOT NULL DEFAULT '',
	notified         integer NOT NULL DEFAULT 0
);
-- One queued or running job per project and lock (such as one dataset build at a time).
CREATE UNIQUE INDEX jobs_one_active ON jobs (tenant_id, project_id, lock_key) WHERE state IN ('queued', 'running');
CREATE INDEX jobs_queue ON jobs (state, created_at);
