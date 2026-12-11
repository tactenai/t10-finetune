-- Which of the module's notifications each person has read (Workbench's bell).
CREATE TABLE notification_reads (
	tenant_id text NOT NULL,
	user_id   text NOT NULL,
	id        text NOT NULL,
	read_at   text NOT NULL,
	PRIMARY KEY (tenant_id, user_id, id)
);
