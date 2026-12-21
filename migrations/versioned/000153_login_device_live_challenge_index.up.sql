-- At most one redeemable challenge per (account, device). Added separately
-- from 000152 so databases that already applied that version still get the
-- constraint.
UPDATE login_verification_challenges
SET consumed_at = CURRENT_TIMESTAMP
WHERE consumed_at IS NULL
  AND EXISTS (
    SELECT 1 FROM login_verification_challenges newer
    WHERE newer.user_id = login_verification_challenges.user_id
      AND newer.device_hash = login_verification_challenges.device_hash
      AND newer.consumed_at IS NULL
      AND (newer.created_at > login_verification_challenges.created_at
           OR (newer.created_at = login_verification_challenges.created_at
               AND newer.id > login_verification_challenges.id))
  );

CREATE UNIQUE INDEX IF NOT EXISTS uq_login_verification_challenges_live
    ON login_verification_challenges (user_id, device_hash) WHERE consumed_at IS NULL;
