-- Vault cannot check that an account owns the email address it signed up
-- with, so an invitation accepted through an email match joins as 'pending'
-- and grants nothing until the team's owner, an admin or the inviter approves
-- it. Existing memberships are active.
ALTER TABLE team_members
    ADD COLUMN IF NOT EXISTS status VARCHAR(20) NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'pending')),
    ADD COLUMN IF NOT EXISTS invitation_id UUID REFERENCES team_invitations(id) ON DELETE SET NULL;
