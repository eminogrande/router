BEGIN;

-- Serves the session-pin usage guard that refuses a stamped usage report once
-- a newer forced decision's turn has already been served: the guard looks up
-- route_decisions rows for one (session_key, pin_role) pair with a decided_at
-- inside an interval. Without it that lookup is a scan of every unexpired
-- decision.
CREATE INDEX route_decisions_session_decided_idx
  ON router.route_decisions (session_key, pin_role, decided_at);

COMMIT;
