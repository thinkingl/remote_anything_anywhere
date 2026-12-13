package store

// migrations is an ordered list of schema versions. Each entry runs in its own
// transaction; the recorded version is the number of entries applied.
//
// Rules: never edit a released migration, always append. The audit table is
// append-only at the engine level, not just by convention.
var migrations = []string{
	// v1: identity, cluster events, peers, relationship keys, resources,
	// grants, blocklist, audit, usage.
	`
CREATE TABLE identity (
	id         INTEGER PRIMARY KEY CHECK (id = 1),
	node_id    TEXT    NOT NULL,
	public_key BLOB    NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE TABLE cluster_events (
	cluster_id     TEXT    NOT NULL,
	seq            INTEGER NOT NULL,
	type           TEXT    NOT NULL,           -- genesis | add | remove | block | unblock
	subject_id     TEXT    NOT NULL,
	subject_key    BLOB    NOT NULL,
	by_id          TEXT    NOT NULL,
	by_key         BLOB    NOT NULL,
	sig            BLOB    NOT NULL,
	ts             INTEGER NOT NULL,
	PRIMARY KEY (cluster_id, seq)
);
CREATE INDEX cluster_events_subject ON cluster_events (subject_id);

CREATE TABLE peers (
	node_id    TEXT PRIMARY KEY,
	public_key BLOB    NOT NULL,
	cluster_id TEXT,
	alias      TEXT    NOT NULL DEFAULT '',
	relation   TEXT    NOT NULL,               -- friend | cluster
	last_addr  TEXT    NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE relationship_keys (
	peer_id    TEXT    PRIMARY KEY REFERENCES peers (node_id) ON DELETE CASCADE,
	rk_public  BLOB    NOT NULL,
	epoch      INTEGER NOT NULL,
	cert_sig   BLOB    NOT NULL,
	rotated_at INTEGER NOT NULL
);

CREATE TABLE resources (
	id         TEXT    PRIMARY KEY,
	kind       TEXT    NOT NULL,
	params     TEXT    NOT NULL DEFAULT '{}',
	visibility TEXT    NOT NULL DEFAULT 'peers', -- public | peers | hidden
	enabled    INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL
);

CREATE TABLE grants (
	peer_id     TEXT    NOT NULL REFERENCES peers (node_id) ON DELETE CASCADE,
	resource_id TEXT    NOT NULL REFERENCES resources (id) ON DELETE CASCADE,
	expires_at  INTEGER NOT NULL DEFAULT 0,     -- 0 means no expiry
	quota       TEXT    NOT NULL DEFAULT '{}',
	created_by  TEXT    NOT NULL,
	created_at  INTEGER NOT NULL,
	PRIMARY KEY (peer_id, resource_id)
);

CREATE TABLE blocklist (
	cluster_id TEXT    NOT NULL,
	node_id    TEXT    NOT NULL,
	reason     TEXT    NOT NULL DEFAULT '',
	ts         INTEGER NOT NULL,
	PRIMARY KEY (cluster_id, node_id)
);

CREATE TABLE audit (
	id     INTEGER PRIMARY KEY AUTOINCREMENT,
	ts     INTEGER NOT NULL,
	actor  TEXT    NOT NULL,
	target TEXT    NOT NULL,
	action TEXT    NOT NULL,
	result TEXT    NOT NULL,
	detail TEXT    NOT NULL DEFAULT '{}'
);
CREATE INDEX audit_ts ON audit (ts);

-- The audit log is a record of fact. Nothing may rewrite it, not even a bug.
CREATE TRIGGER audit_no_update BEFORE UPDATE ON audit
BEGIN
	SELECT RAISE(ABORT, 'audit is append-only');
END;
CREATE TRIGGER audit_no_delete BEFORE DELETE ON audit
BEGIN
	SELECT RAISE(ABORT, 'audit is append-only');
END;

CREATE TABLE usage (
	peer_id     TEXT    NOT NULL,
	resource_id TEXT    NOT NULL,
	day         TEXT    NOT NULL,              -- YYYY-MM-DD (UTC)
	bytes       INTEGER NOT NULL DEFAULT 0,
	calls       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (peer_id, resource_id, day)
);
`,

	// v2: a place for node-wide facts that are not per-peer, such as which
	// cluster this node currently belongs to (a node can join another's
	// cluster, so its id is no longer always derived from its own key).
	`
CREATE TABLE node_state (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`,

	// v3: durable jobs. A task is written here before it runs, so a process
	// that dies (including one that restarts itself during an upgrade) can
	// pick the work up again instead of losing it.
	`
CREATE TABLE jobs (
	id         TEXT PRIMARY KEY,
	kind       TEXT NOT NULL,                  -- cluster_upgrade
	state      TEXT NOT NULL,                  -- pending | running | done | failed | canceled
	spec       TEXT NOT NULL,                  -- JSON: inputs, kept with the job
	error      TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX jobs_state ON jobs (state, created_at);

CREATE TABLE job_steps (
	job_id     TEXT    NOT NULL REFERENCES jobs (id) ON DELETE CASCADE,
	idx        INTEGER NOT NULL,
	node_id    TEXT    NOT NULL,
	kind       TEXT    NOT NULL,               -- peer | self
	state      TEXT    NOT NULL,               -- pending | running | done | skipped | failed
	attempts   INTEGER NOT NULL DEFAULT 0,
	detail     TEXT    NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (job_id, idx)
);
`,
}
