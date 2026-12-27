-- schema.sql — applied by sqlite.Open on every call (idempotent via
-- CREATE ... IF NOT EXISTS). Kept as a single file per the pitch's
-- no-migration-library stance: if the schema ever changes before v1.0,
-- users re-run `sense scan` and the index rebuilds from source.

CREATE TABLE IF NOT EXISTS sense_files (
    id          INTEGER PRIMARY KEY,
    path        TEXT    NOT NULL UNIQUE,
    language    TEXT    NOT NULL,
    hash        TEXT    NOT NULL,
    symbols     INTEGER NOT NULL DEFAULT 0,
    indexed_at  TEXT    NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sense_files_path     ON sense_files (path);
CREATE INDEX IF NOT EXISTS idx_sense_files_language ON sense_files (language);

CREATE TABLE IF NOT EXISTS sense_symbols (
    id          INTEGER PRIMARY KEY,
    file_id     INTEGER NOT NULL REFERENCES sense_files(id) ON DELETE CASCADE,
    name        TEXT    NOT NULL,
    qualified   TEXT    NOT NULL,
    kind        TEXT    NOT NULL,
    visibility  TEXT    DEFAULT 'public',
    -- receiver records a method's dispatch kind for languages that
    -- distinguish them: 'instance' (Ruby Class#m) or 'singleton'
    -- (Ruby Class.m / def self.m). Used by the resolver to keep an
    -- instance call from binding to a same-named singleton method (and
    -- vice-versa) in the unqualified-name fallback. For Go it records
    -- the receiver IDENTIFIER instead ('c' in `func (c *Context)`) —
    -- feed for a per-type receiver-consistency population; the resolver
    -- filter only acts on the two kind constants. Empty for non-methods
    -- and languages that carry neither.
    receiver    TEXT    NOT NULL DEFAULT '',
    parent_id   INTEGER REFERENCES sense_symbols(id),
    line_start  INTEGER NOT NULL,
    line_end    INTEGER NOT NULL,
    docstring   TEXT,
    complexity  INTEGER,
    snippet     TEXT,
    name_parts  TEXT,
    -- (file_id, qualified) is the Index contract's natural key for Symbol
    -- upserts. Not in the definition doc but required for ON CONFLICT.
    UNIQUE (file_id, qualified)
);

CREATE INDEX IF NOT EXISTS idx_sense_symbols_name      ON sense_symbols (name);
CREATE INDEX IF NOT EXISTS idx_sense_symbols_qualified ON sense_symbols (qualified);
CREATE INDEX IF NOT EXISTS idx_sense_symbols_kind      ON sense_symbols (kind);
CREATE INDEX IF NOT EXISTS idx_sense_symbols_file_id   ON sense_symbols (file_id);
CREATE INDEX IF NOT EXISTS idx_sense_symbols_parent_id ON sense_symbols (parent_id);

CREATE TABLE IF NOT EXISTS sense_edges (
    id          INTEGER PRIMARY KEY,
    source_id   INTEGER REFERENCES sense_symbols(id) ON DELETE CASCADE,
    target_id   INTEGER NOT NULL REFERENCES sense_symbols(id) ON DELETE CASCADE,
    kind        TEXT    NOT NULL,
    file_id     INTEGER NOT NULL REFERENCES sense_files(id) ON DELETE CASCADE,
    line        INTEGER,
    confidence  REAL    DEFAULT 1.0
);

CREATE INDEX        IF NOT EXISTS idx_sense_edges_source ON sense_edges (source_id, kind);

-- idx_sense_edges_target is the reverse-edge index the blast BFS
-- reads against: "given these target_ids, find source_ids for
-- kind='calls'." Including source_id makes the index COVERING for
-- that exact query shape so BFS walks with zero row fetches per
-- hop — `EXPLAIN QUERY PLAN` reports `USING COVERING INDEX` and
-- `internal/sqlite/plan_test.go` pins that guarantee.
CREATE INDEX        IF NOT EXISTS idx_sense_edges_target ON sense_edges (target_id, kind, source_id);

CREATE UNIQUE INDEX IF NOT EXISTS idx_sense_edges_unique ON sense_edges (source_id, target_id, kind, file_id);

-- sense_call_types holds the types a call was made on, when its method comes
-- from above them: dashboards.delete() calls EntityService.delete on a
-- DashboardService. A call with no row may be on any type. See CallTypes.
CREATE TABLE IF NOT EXISTS sense_call_types (
    edge_id     INTEGER NOT NULL REFERENCES sense_edges(id) ON DELETE CASCADE,
    type_id     INTEGER NOT NULL REFERENCES sense_symbols(id) ON DELETE CASCADE,
    PRIMARY KEY (edge_id, type_id)
) WITHOUT ROWID;

-- For the cascade from a type, and FilesLinkedTo.
CREATE INDEX IF NOT EXISTS idx_sense_call_types_type ON sense_call_types (type_id);

CREATE TABLE IF NOT EXISTS sense_metrics (
    key   TEXT PRIMARY KEY,
    value INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sense_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- sense_embeddings is created empty now. Cycle 2's embedding pitch will
-- populate it; having the table upfront means that pitch needs no schema
-- change, just inserts.
CREATE TABLE IF NOT EXISTS sense_embeddings (
    symbol_id   INTEGER PRIMARY KEY REFERENCES sense_symbols(id) ON DELETE CASCADE,
    vector      BLOB    NOT NULL
);
-- Counts the rows without reading past the vectors; see EmbeddingDebtCount.
CREATE INDEX IF NOT EXISTS idx_sense_embeddings_symbol_id ON sense_embeddings(symbol_id);

-- sense_embedding_texts records what each embedding was made from, so that an
-- update embeds again only the symbols whose text changed. An embedding written
-- by an older version has no row here. hash is that of the embedded text.
-- outside sums up the links in that text that other files decide on; see
-- Adapter.OutsideLinks.
CREATE TABLE IF NOT EXISTS sense_embedding_texts (
    symbol_id   INTEGER PRIMARY KEY REFERENCES sense_symbols(id) ON DELETE CASCADE,
    hash        TEXT    NOT NULL,
    outside     INTEGER NOT NULL
);

-- sense_file_refs holds the references written in each file, as extracted, for an
-- update to link the file again without parsing it (scan/stored_refs.go). hash is
-- that of the file they were read from; one indexed by an older version has no
-- row until an update reads it.
CREATE TABLE IF NOT EXISTS sense_file_refs (
    file_id     INTEGER PRIMARY KEY REFERENCES sense_files(id) ON DELETE CASCADE,
    hash        TEXT    NOT NULL,
    data        BLOB    NOT NULL
);

-- sense_tree_state holds one row: what the working tree looked like when the
-- index last caught up with it. See tree_state.go.
CREATE TABLE IF NOT EXISTS sense_tree_state (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    version     INTEGER NOT NULL,
    state       BLOB    NOT NULL
);
