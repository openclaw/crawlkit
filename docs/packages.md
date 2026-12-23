# Package guide

`crawlkit` keeps reusable archive mechanics in small Go packages. Downstream apps compose these packages while retaining provider APIs, schemas, authentication, privacy policy, and CLI compatibility.

## Local data

- `config` provides TOML loading, standard config paths, opt-in platform-native runtime directories, legacy-path fallback, and token diagnostics.
- `store` provides SQLite open, read-only, transaction, query, schema-version, FTS5 term, and optimization helpers.
- `state` provides generic crawler cursors and freshness records, including mapped adapters for existing app table layouts.
- `cache` provides read-only local cache files and staged SQLite database, WAL, and SHM captures. `SnapshotFile` and the SQLite capture need a quiescent source or an application-owned coherent snapshot; copying files from a live writer does not provide a transactional snapshot. For a file or small file set that a live desktop app rewrites in place, `cache.CopyStable` and `cache.CopyStableFiles` take a private copy and accept it only when each source's size, modification time, and file identity are unchanged across the copy, retrying and then returning `*cache.SourceBusyError`.

Home expansion in `config` preserves path traversal: in `~/link/../config.toml`,
the filesystem resolves `link` before `..`. Config reads and writes therefore
follow the selected path even when `link` is a symlink.

`store.Open` and `store.OpenReadOnly` preserve literal filesystem paths,
including whitespace. On Windows, plain filesystem path components ending in
spaces or dots are rejected before access. Explicit `file:` SQLite URIs retain
their caller-provided parameters. Opening `:memory:` read-only creates an
empty, private in-memory database.
New ordinary databases use mode `0600` on POSIX and inherit directory ACLs on
Windows. Publication preserves an existing file. Creation requires exclusive rename or
hard-link support in the database directory.

`cache.SnapshotFile` accepts a single filename in `Name`, preserving its literal
text, including whitespace. An empty name uses the source basename. Paths and
parent-directory components are rejected before copying so captures stay inside
`CacheDir`. Captures never replace an existing file. A timestamp/name collision
returns an error matching `os.ErrExist`, preserving the earlier capture. Atomic
publication requires a cache filesystem that supports hard links.

`cache.SnapshotSQLite` preserves literal `SourcePath` and `DestinationDir` paths,
including whitespace. On Windows, path components ending in spaces or dots are
rejected before access because Win32 can alias them to neighboring paths.

`cache.SQLiteModifiedAfter` checks the literal database path and its WAL/SHM
sidecars for modification times strictly after the cutoff. Empty paths, a zero
cutoff and ambiguous Windows path components return false.

`cache.CopyStableFiles` copies files in the caller's order into a private directory (0700 on Unix; a protected, current-user-only ACL on Windows) and returns the copies plus an idempotent cleanup that also runs on error and context cancel. Close open copies before final cleanup; if the OS blocks deletion, call cleanup again after releasing the handles. `StableOptions` sets the attempt count (default 5), settle and retry waits, a size bound, a free-space check, `AllowMissing` for stores that delete files mid-copy, and a `Verify` callback. File order and store-specific validation stay with the caller. A stat check cannot see a write that changes neither size nor modification time, so use `Settle` and `Verify` where the store needs them.

A positive `MaxFileBytes` bounds each captured source file, including SQLite
sidecars. Nonpositive limits leave file size unbounded.

## Portable archives

- `snapshot` exports and imports manifest-based JSONL/Gzip table packs, fingerprints files, plans exact incremental imports or merge refreshes with explicit replacement fallbacks, and synchronizes managed sidecar trees.
- `backup` writes age-encrypted JSONL/Gzip shards and manifests, manages recipients and identities, lists Git-backed history, and verifies historical restores.
- Backup encryption stays classic format 1 by default. The explicit `CryptoProfileHybrid` capability writes format 2 with age's ML-KEM-768/X25519 profile, a matching local recovery identity, and a separate initial archive root. See [Backup encryption profiles](backup-profiles.md) for the reader, recovery, and publication contract.
- `mirror` clones, initializes, pulls, commits, and pushes Git-backed archives. It also provides non-mutating fetches, immutable snapshot tags, Git-object reads, and history inspection.

`mirror.Options.RepoPath` preserves surrounding whitespace in filesystem paths.
Repository initialization rejects empty or whitespace-only paths.

`mirror.CommitPaths` selects files and directories literally, preserving whitespace
and validating repository-relative paths. Git glob patterns and
pathspec magic are not expanded. Use `.` to commit the whole archive.

`mirror.CleanSQLiteSidecars` preserves whitespace in the selected root path;
it rejects an empty or whitespace-only root instead of selecting another tree.

`mirror.ListTreeFiles` lists Git blob entries, including symlinks. Submodule
gitlinks reference commits in another repository and are omitted.

`mirror.CreateImmutableTag` never overwrites an existing tag, including one
pointing to a non-commit object. Reusing a tag already pointing to the current
commit succeeds without changing it.

Mirror branch and snapshot pushes rebase and retry only when Git reports
non-fast-forward or fetch-first divergence. Other rejections, including server
hooks and authentication failures, return without a sync attempt.

Managed sidecar trees reject overlapping source and destination roots, including
mixed relative and absolute paths. Configured root symlinks remain supported;
symlink directories inside a destination copy path are rejected so copying and
pruning agree on the files retained. Destination writes and pruning stay rooted
in the selected target directory. Source, snapshot-root, and target directory
names retain literal leading and trailing whitespace, just like shard paths.
On Windows, directory components with trailing spaces or dots are rejected
before copying or pruning because Win32 can alias them to other names.

Snapshot exports use `tables/.generations/<32 lowercase hex>/<table>/<ordinal>.jsonl.gz`,
where the ordinal has at least six digits. Manifest fields are unchanged;
planners match these paths to legacy `tables/<table>/<ordinal>.jsonl.gz` IDs.
Unchanged physical shards are reused only after comparing actual bytes.
Old literal readers can consume the paths; old planners may request replacement.
Strict downstream publication validators must explicitly admit this form.

Export holds `.crawlkit-snapshot.lock`, stages closed/synced shards, and publishes
the manifest last. Failures before promotion retain the prior pack. Cleanup
deletes exact prior managed files only; unlisted files and directories are not
recursively owned, and empty generation directories may remain. Post-promotion
cleanup errors return the committed manifest. Readers must coordinate with
pruning; this is not a read lease or a power-loss durability guarantee.

All table reads use one transaction. `ReadTx` optionally borrows a caller's
transaction without ending it, even on error. `FilterTx` runs after the legacy
filter for admitted rows, using that same transaction; it must only read and
must not commit or roll back. Legacy filter closures retain their own database
bindings. The driver's `ReadOnly` option is not an authorization boundary for
trusted callbacks.

Import uses literal table names for both deletion and insertion, including surrounding
whitespace. Full imports also pass those exact names to `DeleteTable` callbacks;
blank entries in `DeleteTables` remain ignored.

Snapshot rows remain v1 JSON objects; no new wire format is enabled. Import
planning compares unique column names independently of their order, so a
snapshot from an equivalent schema does not require replacement just because
its columns were created in a different order. Comparisons with added, removed,
renamed, or duplicate columns still require replacement; shard and fingerprint
checks are unchanged. Original manifest column order is preserved.

Import callbacks still receive ordinary numbers as `float64`. Exact integral tokens
outside +/- (2^53-1), including decimal/exponent spellings, become `int64` when
they fit; no `json.Number` escapes to callers. Integers outside signed 64-bit
range, oversized fractional magnitudes, overflow, nonzero underflow, numeric
tokens over 4096 bytes and invalid Unicode fail transactionally. Ordinary
fractional values retain float64 rounding.

V1 export refuses admitted BLOBs and integers outside +/- (2^53-1), including
integral-looking REALs, before publishing the manifest. It also refuses invalid
UTF-8 and numbers the reader cannot represent. Excluded rows do not fail.
Filters retain the legacy BLOB-as-string input and may remove unsupported cells
or replace them with an explicit supported representation, such as prefixed
base64 text; an unchanged implicit BLOB string is not sufficient. Explicit
custom JSON/text encoders own their transformation. The prior pack survives a
refusal. This prevents silent loss, not full BLOB export support or recovery of
binary/text distinctions already lost by old writers.

Generic incremental deletes and `INSERT OR REPLACE` refuse inbound cascading,
`SET NULL` or `SET DEFAULT` foreign keys and triggers on affected tables before
`BeforeImport` runs. Otherwise skipped/unlisted tables can lose local history.
The generic guard supports unshadowed main-schema tables and includes temporary
triggers. Restrictive foreign keys keep normal transactional failure behavior.
Dependency-aware custom `DeleteTable` and `ImportRow` callbacks retain their
contract and own the safety of their writes; hooks must not invalidate the
checked schema. Full import behavior is unchanged.

Encrypted backup writers hold `.crawlkit-backup.lock` through publication and
cleanup. This persistent local marker is not manifest-owned; never unlink it
to release a writer. Publish only exact current/prior manifest paths when an
app stages a backup for Git. Generic `mirror.Commit` remains unchanged.

Encrypted file restore limits temporary-file writes to the plaintext size in
the verified file index. Oversized payloads fail after a one-byte probe, while
exact-size payloads still require authenticated EOF and a matching hash before
publication. A verification failure preserves its existing destination.

Encrypted backup reuse decrypts and authenticates the stored object, then checks
its plaintext size and hash against the current source. Unverifiable or damaged
objects are replaced with fresh ciphertext during refresh. Reuse reads existing
ciphertext in addition to the source; without a usable identity, recipient-only
writers still work but encrypt fresh objects instead of reusing them.

New encrypted shards and file indexes use unique physical names; legacy
logical names and manifest fields remain readable. The manifest is published
last. A failure before publication preserves the prior pack. A cleanup error
after publication returns the committed manifest and an explicit cleanup
error. Cleanup removes only exact prior manifest-owned objects, not unrelated
files. Callers must coordinate readers with pruning; this is not a concurrent
reader lease or a power-loss durability guarantee.

## Search

- `embed` provides OpenAI-compatible, Ollama, and llama.cpp embedding clients plus probe diagnostics.
- `vector` encodes float32 vectors, validates dimensions, runs exact cosine or optional turbovec-backed search, selects top-k results, and performs reciprocal-rank fusion.

Embedding request timeouts also apply to custom HTTP clients. Providers copy
the client settings while sharing its transport, redirects, and cookie jar;
shorter client or context deadlines still take precedence.

## App contracts

- `control` defines crawler metadata, command manifests, status payloads, contact exports, and database inventories for launchers and automation.
- `output` writes text, JSON, and log-oriented command output. `EscapeLine` keeps labels on one line and shows control characters as codes such as `\u001b`. `EscapeText` does the same for message bodies and formatted JSON but keeps tabs and line breaks.
- `progress` provides progress logging that stays readable in terminals and CI logs.

## Remote archives

- `remote` provides a provider-neutral HTTP client, configuration, query, ingest, authentication, status, SQLite bundle, and protocol-contract types for Worker-fronted archives.

Remote query results decode numeric values in `Rows` and `Values` as
`json.Number`, including nested values, to preserve integer and decimal precision.
Use its `Int64` or `Float64` methods when arithmetic is needed; typed query
statistics retain their declared Go types.

The service boundary is defined in [Remote Contract](remote-contract.md). The Cloudflare Worker and D1 deployment remain outside this module.

## Background processing

- `worker` runs generic batched handlers over app-owned durable queues with revision fencing, expiring leases, priority, retries, cancellation, and status. See [Background workers](background-workers.md).

## User surfaces

- `scheduler` discovers crawl apps, expands job config, prevents concurrent runs, records JSONL history, and renders or installs native schedules.
- `tui` provides the shared terminal archive explorer: responsive panes, entity and member lists, details, sorting, filtering, mouse actions, and local or remote source status.
- `releasecheck` checks GitHub Releases, caches results, suppresses notices for scripted output, and formats update messages for downstream CLIs.

## Command

- `cmd/crawlctl` is the controller CLI built on `scheduler`. It discovers installed crawl apps through `metadata --json`, runs configured jobs, reports status and logs, and manages periodic schedules.

Browse the exported APIs in the [Go package reference](https://pkg.go.dev/github.com/openclaw/crawlkit).
