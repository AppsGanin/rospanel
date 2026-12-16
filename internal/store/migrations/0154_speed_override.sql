-- Preserve manual caps, including the cap hidden by a temporary throttle.
-- A tariff's own value is inherited unless the saved cap differs.
ALTER TABLE users ADD COLUMN speed_override INTEGER NOT NULL DEFAULT 0;
UPDATE users SET speed_override = CASE WHEN abuse_action = 'throttle' THEN abuse_prev_speed ELSE speed_limit END
WHERE (CASE WHEN abuse_action = 'throttle' THEN abuse_prev_speed ELSE speed_limit END) > 0
  AND (plan_id = 0 OR (CASE WHEN abuse_action = 'throttle' THEN abuse_prev_speed ELSE speed_limit END)
      <> (SELECT speed_limit FROM tariff_plans WHERE id = users.plan_id));
