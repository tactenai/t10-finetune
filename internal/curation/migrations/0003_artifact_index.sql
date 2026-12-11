-- The index of a project's files (dataset versions, runs, evaluations, registered models):
-- what search and the ontology read. The files stay the source of truth; `reindex` rebuilds
-- this from them.
CREATE TABLE artifact_index (
	tenant_id  text NOT NULL,
	project_id text NOT NULL,
	kind       text NOT NULL,
	key        text NOT NULL,
	created_at text NOT NULL,
	summary    text NOT NULL DEFAULT '{}',
	PRIMARY KEY (tenant_id, project_id, kind, key)
);
