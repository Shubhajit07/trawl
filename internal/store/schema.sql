-- trawl schema.
--
-- Two ideas drive the whole design:
--
--  1. A volume has an identity of its own, independent of where it is mounted.
--     We generate a UUID for it and (when possible) write that UUID into a
--     marker file at the share root. That means the same NAS share is
--     recognised whether it is at /Volumes/media on a Mac, /mnt/media on
--     Linux, or \\nas\media on Windows.
--
--  2. File paths are stored RELATIVE to the volume root, always using '/' as
--     the separator. Absolute paths are reconstructed at display time by
--     joining the volume's current mount path. This is what lets a share stay
--     searchable after it is unmounted, and lets one index be shared between
--     machines that mount it at different places.

CREATE TABLE IF NOT EXISTS volumes (
    id       TEXT PRIMARY KEY, -- UUID we generate, never the OS's device id
    label    TEXT NOT NULL UNIQUE, -- short human name, e.g. "media"
    kind     TEXT NOT NULL, -- local | nfs | smb | other, for defaults and display
    -- Generation counter. Every scan gets a number; rows carry the generation
    -- that last saw them, which is how deletions are detected. See files.scan_gen.
    scan_gen INTEGER NOT NULL DEFAULT 0,
    -- Set only when a scan finishes without error. A scan that dies partway
    -- (NAS went offline) leaves this alone, which is what stops us from
    -- garbage-collecting rows we simply failed to reach.
    last_clean_scan_at TEXT
);

-- Where a volume is mounted, per machine. One volume can have a row per
-- host so a shared/merged index knows how to build absolute paths locally.
CREATE TABLE IF NOT EXISTS mounts (
    volume_id  TEXT NOT NULL REFERENCES volumes (id) ON DELETE CASCADE,
    host       TEXT NOT NULL, -- os.Hostname()
    os         TEXT NOT NULL, -- runtime.GOOS
    mount_path TEXT NOT NULL, -- native absolute path, e.g. /Volumes/media or \\nas\media
    seen_at    TEXT NOT NULL,
    PRIMARY KEY (volume_id, host, os)
);

CREATE TABLE IF NOT EXISTS files (
    id         INTEGER PRIMARY KEY, -- rowid; files_fts rows use the same value
    volume_id  TEXT NOT NULL REFERENCES volumes (id) ON DELETE CASCADE,
    -- '/'-separated, no leading slash. The volume root itself is "".
    rel_path   TEXT NOT NULL,
    -- rel_path of the containing directory. Denormalised on purpose: listing a
    -- directory's children is the single hottest query in the scanner, and an
    -- indexed equality check is much easier to read than prefix matching.
    parent_rel TEXT NOT NULL,
    name       TEXT NOT NULL,
    is_dir     INTEGER NOT NULL,
    size       INTEGER NOT NULL, -- bytes; 0 for directories
    mtime      INTEGER NOT NULL, -- unix seconds
    -- The generation of the scan that last saw this row. After a complete
    -- scan, rows still carrying an older generation no longer exist on disk.
    scan_gen   INTEGER NOT NULL,
    -- Directories only: the generation in which this directory's children were
    -- fully enumerated and written. Set *after* the children are committed, so
    -- an interrupted scan can resume by skipping directories already at the
    -- current generation.
    done_gen   INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS files_by_path
    ON files (volume_id, rel_path);

CREATE INDEX IF NOT EXISTS files_by_parent
    ON files (volume_id, parent_rel);

-- Duplicate detection groups files by size before hashing anything.
CREATE INDEX IF NOT EXISTS files_by_size
    ON files (size) WHERE is_dir = 0;

-- Name search index.
--
-- The trigram tokenizer is what makes substring matching work: MATCH 'ort_fin'
-- finds "Report_Final_v3.pdf". It is case-insensitive for ASCII by default.
-- Queries shorter than 3 characters cannot use it, so search falls back to a
-- LIKE prefix scan for those.
--
-- Deliberately NOT an external-content table and deliberately no triggers.
-- Rows here are written and deleted by the same Go functions that write and
-- delete `files` rows, so the whole lifecycle is visible in ordinary code
-- instead of hidden in the schema.
CREATE VIRTUAL TABLE IF NOT EXISTS files_fts USING fts5 (
    name,
    tokenize = 'trigram'
);

-- Records scans so an interrupted one can be resumed with the same generation
-- number instead of starting a fresh one (which would re-stamp every row).
CREATE TABLE IF NOT EXISTS scans (
    volume_id    TEXT NOT NULL REFERENCES volumes (id) ON DELETE CASCADE,
    gen          INTEGER NOT NULL,
    started_at   TEXT NOT NULL,
    completed_at TEXT, -- NULL means this scan never finished
    PRIMARY KEY (volume_id, gen)
);
