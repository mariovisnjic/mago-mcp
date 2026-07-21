-- 0014_dashboard_session: the shared channel that authenticates the dashboard
-- port-holder. The health marker used to be a public constant ("mago-dash
-- ok"), so after mago adopted a peer and that peer died, any local process
-- that won the race to bind the freed port could serve the constant and mago
-- would re-hand-out the attacker's dashboard URL (task 7's HIGH finding). Now
-- the process that binds the port claims an unforgeable per-process nonce
-- here, and /healthz PROVES possession of it (HMAC over the adopter's random
-- challenge) rather than serving it — so a local process that polls /healthz
-- learns nothing it could replay. The store is the one channel every mago
-- instance (embedded + standalone) already opens, so no cross-binary file
-- protocol is needed. The nonce is cleared when the holder's listener dies.
-- Single row (id = 1); the newest binder's claim wins.

CREATE TABLE dashboard_session (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    nonce      TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);
