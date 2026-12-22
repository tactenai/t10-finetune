-- The job a follow-up was queued after, such as the import that led to a quality check.
ALTER TABLE jobs ADD COLUMN after_job text NOT NULL DEFAULT '';
