-- Rolling back makes every pending membership a full one.
ALTER TABLE team_members DROP COLUMN IF EXISTS invitation_id;
ALTER TABLE team_members DROP COLUMN IF EXISTS status;
