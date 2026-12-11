-- Fine-tune projects in the module: rows in a tenant, not folders. Settings are the YAML an
-- ft.yaml holds without the reviewer and operator lists, which are user IDs here.
CREATE TABLE projects (
	tenant_id   text NOT NULL,
	name        text NOT NULL,
	template    text NOT NULL DEFAULT '',
	settings    text NOT NULL DEFAULT '',
	reviewers   text NOT NULL DEFAULT '[]',
	operators   text NOT NULL DEFAULT '[]',
	created_by  text NOT NULL,
	created_at  text NOT NULL,
	archived_at text NOT NULL DEFAULT '',
	PRIMARY KEY (tenant_id, name)
);
