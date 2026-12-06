-- What may be decided about a project's work from a chat (none, safe, all); empty means safe.
ALTER TABLE work_projects ADD COLUMN IF NOT EXISTS remote_approvals text NOT NULL DEFAULT '';
