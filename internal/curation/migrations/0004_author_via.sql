-- Authors in the module: the agent a person acted through, and the person's display name.
ALTER TABLE revisions ADD COLUMN author_via text NOT NULL DEFAULT '';
ALTER TABLE revisions ADD COLUMN author_display text NOT NULL DEFAULT '';
ALTER TABLE state_changes ADD COLUMN author_via text NOT NULL DEFAULT '';
ALTER TABLE state_changes ADD COLUMN author_display text NOT NULL DEFAULT '';
ALTER TABLE proposals ADD COLUMN author_via text NOT NULL DEFAULT '';
ALTER TABLE proposals ADD COLUMN author_display text NOT NULL DEFAULT '';
