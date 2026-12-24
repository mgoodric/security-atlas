-- security-atlas: an admin's removal of a membership outlasts the identity
-- provider.
--
-- "Remove membership" set only users.status='disabled', which a later SCIM
-- active=true set back to 'active'. membership_removed_at records the removal.
-- While it is set SCIM leaves status 'disabled'; an admin's assign clears it.

ALTER TABLE users ADD COLUMN IF NOT EXISTS membership_removed_at TIMESTAMPTZ NULL;

-- Backfill. SCIM writes status and active together, so disabled-but-active is
-- an admin removal. A removed account that SCIM has since deactivated cannot
-- be told from a plain deprovision and gets no mark.
UPDATE users
   SET membership_removed_at = updated_at
 WHERE status = 'disabled' AND active AND membership_removed_at IS NULL;
