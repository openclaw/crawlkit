# Changelog

## Unreleased

## 0.20.2 - 2026-12-29

**Reading files from Git now uses less memory.** The archive browser sorts dates faster and shows control characters as codes.

- Allocate less memory when reading archived files from Git history.

- Speed up date sorting in the archive browser, including rows whose dates are in subtitles.

- Fix a terminal browser shutdown hang and a race closing the input reader when the browser receives an interrupt or termination signal.

- Reduce allocations when importing snapshot files with repeated column names.

- Update the TruffleHog action and the secret scanner it runs to 3.100.2. Thanks @dependabot.

- Add `output.EscapeLine` and `output.EscapeText` to show control characters in names and messages as codes and keep labels on one line.

- Show remaining control characters in terminal browser rows and details as codes.

## 0.20.1 - 2026-12-22

**Highlights:** `crawlctl` keeps logs, locks and history with the selected config and shows help for each subcommand. Reading large backups uses less memory. The CodeQL update fixes token redaction in debug artifacts.

- Keep `crawlctl` logs readable across working directories, including earlier relative log entries. On POSIX, keep locks, history and logs beside the config when its path traverses a symlink followed by `..`. Stop old runners using these paths before upgrading.

- Show command usage for `crawlctl <command> --help` and `-h`.

- Reduce memory use when reading large backup shards by skipping unused row counts for classic backups and counting hybrid rows without allocating a line index.

- Update the ANSI and Go cryptography dependencies while retaining the Go 1.27.0 minimum.

- Use CodeQL Action 4.39.7 for the upstream fix to token redaction in debug artifacts.

- Development: use the tiny AWS Crabbox class and automatic root disk sizing for routine checks.

## 0.20.0 - 2026-12-21

**Highlights:** Opt in to hybrid encryption for new backups and apply SQLite schema migrations atomically. Go 1.27.5 fixes four reachable standard library vulnerabilities.

- Add opt-in hybrid backup encryption with `backup.CryptoProfileHybrid` for new archives. Classic backups remain the default, and existing archives keep their original recovery keys. Thanks @joshavant (#298).

- Add `store.Store.Migrate` to commit SQLite schema changes and their version together. Concurrent migrators recheck the version after reserving the writer.

- Build and validate with Go 1.27.5 to resolve four reachable standard-library vulnerabilities; refresh supporting Go dependencies while retaining the Go 1.27.0 minimum and SQLite's libc version. Thanks @dependabot.

### Backups and restores

- Stop a backup restore when the destination filesystem resolves a requested name to a differently named entry, preserving files that would otherwise be overwritten. Restore also rejects ambiguous Win32 path components before creating them.

- Report how many files an interrupted local or historical backup restore already replaced.

- Reuse distinct healthy ciphertexts when backup records share a logical path. Refresh preserves unchanged classic and hybrid backups, including archives with both legacy and generated shard names. Each candidate ciphertext is checked once per expected digest and length during a locked refresh.

- Keep published backup ciphertext readable when a refresh reuses it through another filesystem spelling. Manual pruning also preserves retained shards and the reserved attachments directory through filesystem aliases, including when it resolves to the data root. Obsolete ciphertext names that have become directories survive cleanup. Pruning preserves the links and payload needed to read retained records and published attachments and unlinks unrelated stale links, including cycles. Repeated hints that resolve to one directory entry fill a single shard slot. Distinct hard-link names remain eligible independently.

- Create and reopen backup identities in the selected POSIX directory when absolute or home-relative paths include a symlink before a parent component. If the selected key is missing and a key file exists at the earlier home-relative location, the error identifies its path. If both files exist, the selected key wins. Configure the previous key’s explicit path to recover archives encrypted to its recipient.

- Refresh row counts and table names when a backup reuses a verified encrypted shard.

- Reject backup names and manifest fields that JSON would change during encoding, preserving existing archives on invalid UTF-8 input.

- Reject backup file names containing invalid UTF-8 or NUL before publishing an index that cannot restore the original path.

- Reject shard paths containing NUL during backup preflight, before any earlier attachment is restored.

- Reject a nonregular backup manifest before reading it during refresh or manual pruning.

- Restore attachments whose destination name occupies the filesystem’s full component length.

- Check the current spelling of existing Windows restore destinations after a case-only rename and permit restores into newly created children when listing the parent is denied.

- Restore through an exactly named existing macOS directory when its parent allows named access but denies directory listing.

- Restore backup files into the selected POSIX destination when its path contains a symlink followed by a parent component.

- Use the selected POSIX archive directory consistently for backup manifests, writer locks, encrypted objects and stale-shard cleanup.

- Collect backup files from the selected POSIX source directory when a symlink precedes a parent component.

- Refuse to create a relative backup identity when the working directory has been removed and its former path is missing or points to a replacement.

- Keep newly generated backup identities readable by their owner under restrictive umasks.

- Keep newly published backup shards readable by their owner when the process umask masks owner permissions.

- Preserve the retained Windows backup entry when an obsolete hard link points to the same ciphertext under another name, including in long archive paths.

- Preserve the record directory when the reserved attachment directory links to one of its ancestors. Pruning beside an ordinary attachment directory also works from a working directory whose parent denies traversal.

- Prune obsolete shards beside linked attachment directories when the working directory is accessible but its parent denies traversal, including when the attachment directory itself denies search.

- Prune obsolete hard links to symlinks independently when an APFS backup uses an alternate spelling for the retained link.

### Archive browser and scheduled jobs

- Keep the selected row on unchanged TUI refreshes and report changes to row details, tags and fields.

- Keep the archive browser status and keyboard controls visible when the terminal gets shorter or the title or status spans multiple lines. Floating menus stay within the resized content area, and clicks select the item on the displayed row. Mouse events on those lines leave the active pane and selection unchanged.

- Choose consistent archive browser field values when multiple source keys clean to the same display name. Prefer an exact key before alternate spellings.

- Preserve complete Unicode characters when shortening long machine identifiers in archive browser titles.

- Recognize legacy crawler executables with case-insensitive Windows `.exe` suffixes during discovery. Thanks @SebTardif.

- Run each distinct repository once per scheduled job, preserving its first configured position.

- Select the latest job status by finish time across fractional seconds and UTC offsets in both text and JSON output.

- Record a job failure for an invalid automatic interval before executing its command. Explicit named runs still bypass scheduling. Text output and log lookup show the recorded diagnostic when a job fails before opening its log, including failures recorded by older versions.

- Preserve scheduler finish-time precision so automatic jobs wait their full interval. Use elapsed time for reported durations when the system clock changes.

- Create the cron log directory on the first scheduled run so a fresh configuration starts successfully.

- Report launchd paths that cannot be represented in a plist before installing the schedule.

- Refuse scheduler plans whose executable, configuration or emitted log path contains a NUL byte.

### Search and embeddings

- Reduce sorting and memory use when exact vector search returns a short list from a large candidate set. Equal scores keep their previous ordering.

- Preserve unit cosine scores for proportional embeddings so exact vector search includes positive rescalings at a cutoff of one.

- Keep finite cosine scores in range and return an exact unit score when searching for the query vector itself.

- Place NaN scores after ordered scores in top-k and reciprocal-rank fusion results, preserving tie order.

- Reject incomplete TurboVec bridge responses and repeated result arrays before a missing index or score can select the wrong candidate.

- Reject null embedding coordinates from compatible and Ollama responses before they can become zero-valued vector entries.

- Reject repeated model, vector, and index fields in embedding responses before values from separate entries can be combined.

- Reject extra documents and malformed trailing data in embedding responses, preserve response-body read failures, and scan trailing whitespace in one pass.

- Report an embedding conversion error when a finite response coordinate overflows the binary32 vector representation.

- Allow NUL separators in quoted SQLite FTS5 search phrases and terms.

- Preserve non-UTF-8 literal bytes when escaping SQLite LIKE patterns.

### SQLite stores and sync state

- Keep concurrent schema version updates from overwriting a newer version with an older one.

- Read and update the schema version in the main SQLite database, including existing migration tables with mixed-case names. A same-named temporary table can no longer hide the persistent version.

- Check the stored schema version before applying an older schema even when applications override the SQLite NOCASE collation.

- Open read-only `:memory:` stores as anonymous SQLite databases without looking for a file on disk.

- Open relative database paths against the physical working directory selected at open, including later pooled and read-only connections. Reject directory-only spellings before creating filesystem entries.

- Create SQLite parent directories at their filesystem-resolved location when a symlink precedes `..` in the requested path.

- Create SQLite databases on Darwin and Linux when the requested path fits but the temporary filename exceeds the path limit.

- Reject literal NUL bytes in SQLite paths and URIs before opening a truncated database filename.

- Bind relative SQLite database paths to the physical Windows directory when the working directory is a junction. Reject resolved targets whose trailing spaces or dots would redirect SQLite to a neighboring file.

- On POSIX, refuse SQLite opens through ordinary relative filesystem paths after the working directory has been removed. Explicit `file:` URIs keep SQLite’s own path resolution.

- Preserve the previous sync cursor when its replacement timestamp falls outside the RFC3339 range after conversion to UTC.

- Expire sync cursors past the maximum representable duration while keeping the exact age boundary fresh.

- Report missing columns in mapped sync-state reads instead of returning a column name as the cursor.

- Require mapped sync-state fields to name distinct, explicitly declared columns. Use the declared INTEGER PRIMARY KEY name for a rowid-backed key. Explicit columns named rowid, oid, or _rowid_ continue to work.

- Create sync state indexes in the persistent SQLite database when a connection has a temporary table with the same name.

### Snapshot imports, exports and sidecars

- Preserve the previous snapshot when manifest text contains invalid UTF-8 that would change a name, path, or map key during JSON encoding.

- Reject malformed Unicode in snapshot manifests before import can select a different table or shard.

- Reject snapshot manifests that give one SQLite table multiple logical names before a generic import can replace its rows.

- Reject snapshot rows that supply multiple values for one SQLite column through differently cased keys.

- Reject repeated JSON fields in snapshot rows before callbacks receive values with earlier fields silently discarded.

- Reject repeated SQLite tables in snapshot export requests before writing a pack.

- Return errors for unsupported SQLite identifiers in snapshot exports and imports, allowing failed imports to roll back normally.

- Stop full and incremental snapshot imports when a row filter cancels the context, before passing that row to a writer.

- Stop snapshot export before the next filter or row encoder when a filter cancels its context.

- Allow incremental snapshot imports when an application table or view uses SQLite’s foreign-key metadata function name.

- Match SQLite snapshot import targets and dependencies by SQLite identifier rules when applications customize text collations.

- Plan snapshot imports in the declared shard read order when fingerprint entries arrive in a different order.

- Report the first removed table in previous manifest order when a snapshot import needs a full refresh.

- Preserve the caller’s table-name slice when a full snapshot import uses the default deletion list.

- Detect overlapping sidecar trees when the filesystem accepts different spellings of the same directory.

- Honor cancellation during sidecar selection before replacing or pruning the selected file.

- Refuse to sync snapshot sidecars from a removed POSIX working directory when its former name points at another tree. Existing packed sidecars survive the refusal.

- Sync sidecars whose filenames occupy the filesystem’s full component length.

- Preserve the directories selected by sidecar SourceDir and RootDir when an absolute or relative path traverses a symlink before a parent component.

- Use the selected POSIX pack directory for snapshot manifests, shards and the persistent writer lock when a symlink precedes a parent component.

- Preserve owner access to snapshot manifests, table shards, and managed sidecars published under restrictive umasks.

### Git mirrors and history

- Preserve local commits when Git branch lookup fails during mirror pull.

- Report cancellation and Git lookup failures during write sync before an archive branch can be mistaken for a local-only branch.

- Preserve archive bytes and commit IDs when Git writes trace output or warnings during a successful mirror read.

- Sync the checked-out archive branch when a local tag has the same name.

- Preserve complete Git tag names containing Unicode whitespace when listing archive history and retargeting local tags after a rebase.

- Resolve mirror history and write tags in the requested repository when a calling Git hook supplies its own repository and index paths.

- Treat the requested root as a literal path when listing files in a historical mirror.

- Reject tree and commit objects when reading a historical file, including directories and submodule commits.

- Report errors reading the selected branch's tracking configuration during mirror pull and preserve exact remote names.

- Keep mirrors local-only when a differently named remote contains the word origin after a Unicode space.

- Report filesystem errors when checking mirror repository metadata before starting a clone or initializing a repository.

- Open and create POSIX mirrors in the selected directory when a symlink precedes a parent path component.

- Remove SQLite sidecars from the selected mirror directory when the path traverses a symlink followed by a parent component.

### Cache copies and SQLite capture

- Refuse SQLite captures whose main filename is the other bundle’s WAL or SHM name in the same directory. Protect source entries reached through file links or alternate spellings, including WAL and SHM names that do not yet exist.

- Preserve SQLite data when a long spelling prevents checking for an existing WAL on a normalizing or case-folding filesystem. Retain an ambiguous lookup error when the filesystem cannot establish its component limit.

- Support long file and SQLite capture names, including main-only SQLite captures at the filesystem’s filename limit.

- Capture SQLite bundles whose member names fit the filesystem but leave no room for a staging suffix.

- Capture a Windows SQLite main file at the filename limit when its optional WAL and SHM names exceed the volume’s component limit, including in directories that permit named access only.

- Capture main-only SQLite databases on APFS, HFS and supported local Linux filesystems when the spelling and component limit rule out an optional sidecar.

- On other POSIX systems, capture a main-only SQLite bundle when a complete directory listing accounts for every entry, including the capture’s own staging directory.

- Restore the original directory-entry spelling when a SQLite bundle replacement rolls back on a case-insensitive or normalizing filesystem. With an unreadable destination directory, use the stored name on macOS and report any unavailable spelling during recovery.

- Use the native Windows entry spelling during SQLite capture rollback when the destination directory cannot be listed. Report when the previous spelling could not be recovered.

- Restore SQLite sidecar links under their requested names when an unlistable directory cannot identify the old spelling.

- Stage SQLite copies through the selected directory spelling and return paths that can reopen every captured bundle member and the previous files retained after a failed rollback.

- Clean up SQLite capture staging in a write/search-only destination after publication or a failed copy. Report the stage path when failed-capture cleanup also fails.

- Distinguish folded spellings of independent SQLite directory links on APFS.

- Preserve directory links used by SQLite captures when the linked directory restricts metadata access.

- Preserve later links in the source path when a SQLite capture encounters independent hard links.

- Allow SQLite captures through a separate hard link to a directory symlink being replaced.

- Keep file captures, stable copies and SQLite bundles in the selected directory when its POSIX path traverses a symlink before a parent component.

- Keep stable copies and cleanup reachable after changing the working directory or retargeting the input directory alias when the physical stage path is available.

- Identify the last file that changed when a stable multi-file cache copy exhausts its retries.

- Enforce stable cache copy size and free-space limits when several source files exceed the signed or unsigned byte-count range.

- Keep stable cache copies readable when the source reports the maximum signed 64-bit file size.

- Keep a short, usable path for stable cache copies when resolving the staging directory would exceed a filesystem path limit or require additional metadata access.

- Keep cache directories usable when a parent permits traversal but restricts metadata lookups.

- Preserve owner access to stable cache copies when the process umask masks owner permissions.

### Preservation, SQLite bundles and background workers

- Reject Unix FIFOs supplied as preservation sources without waiting for a writer during planning or upload.

- Preserve transport and cancellation errors encountered while verifying the end of a preservation chunk.

- Keep acknowledged preservation manifest receipts independent of later changes to the caller’s upload plan.

- Return an error instead of panicking when validating a chunk or completion against a nil GitHub or Slack seed plan.

- Report errors closing the compressed SQLite bundle before hashing or returning staged parts.

- Keep SQLite bundle parts and cleanup anchored to the selected work directory after a working directory change, including when started from a symlinked working directory.

- Keep staged SQLite bundles and their parts readable by the owner under restrictive process umasks.

- Preserve the counts in built SQLite bundle manifests when callers reuse or edit their build options.

- Encode a zero-value Go JSON number as `0` in SQLite bundle metadata.

- Accept finite SQLite bundle metadata arrays built from overlapping Go slices.

- Keep exhausted worker claims terminal when the persisted attempt count reaches the largest supported integer and preserve that count during the terminal write.

- Preserve queue context values while releasing worker claims after persistence failures or cancellation. A cancellation during release shares the cleanup deadline with the remaining claims.

- Retry a typed-nil worker failure as an unclassified handler error and preserve non-nil classifications in joined errors.

### Configuration, output and update checks

- Preserve existing TOML configuration when its replacement exceeds the Unix process file-size limit.

- Keep the preferred archive or configuration path when it is inaccessible or is a dangling symlink. Legacy fallback applies only to missing entries.

- Resolve explicit configuration flags and environment overrides without a home directory when the supplied path does not require home expansion.

- Apply runtime directory and database defaults to whitespace-only paths on the first configuration load.

- Preserve the selected POSIX directory when deriving config, database, cache, log and share paths from a base containing a symlink followed by `..`.

- Create the selected database parent when its path traverses a symlink followed by `..`.

- Reject config writes to named pipes without waiting for a reader or changing the pipe permissions.

- Leave a missing config directory untouched when its TOML values cannot be encoded.

- Recognize wrapped and joined pointer forms of output usage errors.

- Saturate progress counters at their total or the largest representable count when a positive increment would overflow.

- Preserve caller-owned logging attributes when a progress tracker reports a failure.

- Compare numeric release components of any length and order numeric prerelease identifiers before identifiers containing hyphens or letters.

- Refresh release metadata when the API or repository changes, including the first check after upgrading a cache record without source information.

- Publish complete release-cache records by rename under the selected cache directory. Preserve literal POSIX directory spelling, skip ambiguous trailing spaces or dots in Windows directory components, and leave existing readers on their previous record.

- Skip the release-check disk cache when the app or fallback repository name does not form a local filename.

- Give routine Go module and GitHub Actions updates a seven-day Dependabot cooldown.

## 0.19.1 - 2026-12-05

**Highlights:** Reduce memory use for verified preservation uploads and refresh SQLite, Go dependencies, and security tooling.

- Stream verified preservation chunk ranges without allocating an entire chunk in the uploader.

- Refresh SQLite, terminal UI, encryption, and supporting Go dependencies, plus deadcode, govulncheck, and CodeQL; retain Go 1.27.4, the Go 1.27.0 minimum, and SQLite's required libc 1.80.1 runtime. Thanks @dependabot.

- Update SQLite to 1.63.0 while retaining its required libc 1.80.1 dependency.

- Run TruffleHog 3.100.1 with its matching action version while retaining the existing secret-scan ranges and verification flags.

- Use the shared Crabbox skill for maintainer proof instead of a vendored workflow copy; document installation and preserve repository approval rules.

## 0.19.0 - 2026-11-26

**Highlights:** Add inspect, verify and resumable private backup transfers, retain exact snapshot seed identities, and harden archive paths, scheduling and snapshot publication.

- Remove empty snapshot generation directories after unchanged, failed, or replacement exports while preserving unlisted files.

- Reuse the copy buffer across files in each stable cache capture attempt to reduce allocation overhead for multi-file archives.

- Report output failures from `crawlctl logs` instead of returning success after truncated output.

- Avoid rescanning scheduler history for each job when showing text status.

- Keep scheduler history recovery efficient for long interrupted records.

- Update the ANSI terminal library to 0.11.10 and setup-go to 7.1.0 across CI, downstream checks, and release preflight while retaining Go 1.27.4 and SQLite's required libc version.

- Publish snapshot manifests through a synced temporary file so replacements do not truncate the version being read.

- Add `crawlctl preservation upload --resume` to verify and reuse stored chunks without retransmitting their contents.

- Keep mirror file listings working in repositories with submodules by skipping gitlinks that have no blob size or content.

- Preserve exact JSON numbers in remote query and batch-read results instead of rounding large integers and precise decimals through float64.

- Add an explicit retained GitHub snapshot seed profile bound to the original
  file hash, source scope and full-row inventory. Retained snapshots do not
  claim a live change journal or complete upstream acquisition.

- Keep worker retry jitter within the configured maximum without overflowing large retry durations into negative delays.

- Preserve literal SQLite snapshot names so surrounding whitespace does not redirect replacement to a neighboring database bundle; reject ambiguous destination names on Windows.

- Preserve whitespace in FTS table names during optimization so a similarly named table is not modified instead.

- Keep SQLite sidecar cleanup in the selected mirror root when its path contains surrounding whitespace, rather than deleting sidecars from a neighboring directory.

- Keep scoped mirror commits limited to literal file and directory selections, so bracketed filenames do not include matching neighboring files.

- Preserve whitespace in selected mirror commit paths so a similarly named file is not committed instead.

- Add `crawlctl preservation verify` to check all remote backup content without retaining a second local copy.

- Add `crawlctl preservation inspect` to verify a pinned remote backup manifest without downloading chunks or writing files.

- Preserve literal table names during full snapshot imports so names with surrounding whitespace do not clear a different table or retain stale rows.

- Preserve existing file-cache snapshots when timestamps and names collide, including concurrent captures; report the collision instead of overwriting data.

- Let `crawlctl logs -- JOB` display logs for jobs whose names look like command-line flags.

- Keep CLI-installed schedules tied to the selected config and log directory when `--config` is relative.

- Honor `--` when extracting crawlctl global flags so flag-like job names remain literal selections instead of changing CLI behavior.

- Report a failed job when all configured `{repo}` values are blank instead of silently succeeding without running anything.

- Reject Windows Task Scheduler intervals above 1439 minutes during planning instead of producing unsupported minute-mode commands.

- Avoid rebasing and retrying mirror pushes rejected by server policy or authentication; retry only explicit branch-divergence failures.

- Preserve surrounding whitespace in mirror repository paths so initialization and commits do not target a similarly named neighboring repository.

- Preserve symlink traversal when expanding home-relative config paths so reads and writes use the selected file instead of a lexical neighbor.

- Preserve existing immutable mirror tags that point to non-commit objects or appear concurrently during tag creation.

- Verify stored encrypted backup contents before reuse so refreshing unchanged data repairs corrupted or incorrect objects instead of reporting success with an unreadable backup.

- Bound encrypted file restores by their declared plaintext size before writing oversized payloads to disk, while retaining authenticated EOF and hash checks.

## 0.18.0 - 2026-11-15

**Highlights:** Add verified private backup transfers and shared seed APIs, fix scheduler and archive-path handling, and include the Go security fix for GO-2026-6859.

- Add an opt-in private native backup client and `crawlctl preservation` upload
  and download commands. Reuse existing opaque backup bytes, verify immutable
  chunk and complete-file identities, and restore only into a new directory.
  Byte verification does not claim native database restore qualification.

- Add exact file-section inputs to private preservation uploads. Large closed
  files can be transferred in separately pinned volumes without temporary
  copies; section receipts do not claim whole-file restore qualification.

- Use Go 1.27.4 for development and downstream qualification to pick up the standard-library fix for GO-2026-6859.

- Reject malformed `crawlctl logs --tail` counts instead of silently accepting an integer prefix.

- Save discovered executables as absolute paths so relative app selections work from another runner directory.

- Preserve each job's latest text status when history keys collide or runs finish in the same second.

- Keep scheduler due checks scoped to the exact job and repository when colon-containing names share a legacy history key.

- Keep scheduler status scoped to the exact job name when another job or repository history key shares its prefix.

- Allow native independent review in either Codex or OpenClaw while preserving pinned, isolated, read-only review and existing validation gates.

- Recognize supported legacy crawl apps selected by executable path while retaining the selected path in their default jobs.

- Report discovery errors for malformed app metadata or missing manifest IDs while preserving supported legacy fallbacks.

- Reject fractional-second launchd and systemd intervals instead of silently shortening the requested schedules.

- Preserve literal SQLite database paths in control metadata so trailing whitespace does not select a different file for size and modification stats.

- Reject cron paths containing line feeds instead of rendering a broken multiline crontab entry.

- Preserve percent signs in cron executable, config, and log paths instead of truncating the scheduled command.

- Update the SQLite driver to v1.62.0 with its required libc v1.80.1 runtime, x/sys to v0.50.0, and the paired CodeQL actions to v4.39.3; retain the Go 1.27.0 minimum.

- Reject cron intervals that cannot keep a uniform cadence across hour boundaries instead of silently rendering shorter gaps.

- Bound change and seed receipt reads before decoding and reject trailing response data instead of accepting a valid first JSON object.

- Add a closed durable-cluster snapshot profile to the existing GitHub seed
  transport, with a content-bound token and four ordered tables. Existing
  private-report bytes and validation remain unchanged; projection, source
  qualification and receiver policy stay with the applications.

- Add explicit v1/v2 GitHub native-anchor parsing and incremental range validation while keeping existing seed manifests v1-only.

- Add a canonical typed inventory digest with explicit layout identity, native keys, ordered compact row hashes and bounded streaming validation. Existing seed hashes and protocol capabilities remain unchanged.

- Add optional private GitHub seed codecs and exact-byte clients with seven ordered table descriptors, native schema-cookie and inventory-bound anchors, and verified receipts. Native projection, exclusions and baseline eligibility remain downstream.

- Add optional private Slack seed codecs and exact-byte clients with an immutable manifest plan, typed row preservation and verified receipts. Receiver eligibility, durable staging and activation remain downstream.

- Expose the change-batch decoder so receivers and clients share strict wire validation while retaining separate authorization and original-byte hashing.

- Add an optional change-batch client that sends persisted bytes unchanged, preserves typed values and verifies durable receipt identities. Receiver deployment, source projection and outbox ownership remain downstream; the base service contract does not advertise this route.

- Preserve caller-owned query requests when scoping remote batch reads, including when the HTTP request fails.

- Match literal filenames in mirror commit history so bracket and wildcard characters do not include unrelated file changes.

- Preserve literal whitespace in mirror history paths so reads, commit history, and tree selections address the requested filename.

- Validate all backup file shard paths and required prefixes before restoring payloads, preserving existing targets when a later entry has invalid metadata.

- Reject backup JSONL rows above the decoder's 16 MiB line limit before publication, preserving the previous readable backup on failure.

- Avoid creating SQLite database files or directories when opening with an already-canceled context or expired deadline.

- Discard ignored SQLite URI fragments before adding connection options so read-only opens retain filesystem-level write protection.

- Reject snapshot rows above the importer’s 64 MiB line limit before publication, preserving the previous readable pack when export fails.

- Preserve literal filesystem roots when collecting and restoring backup files so trailing whitespace cannot select or overwrite a neighboring directory; reject ambiguous Windows root components.

## 0.17.4 - 2026-11-06

**Highlights:** Preserve literal SQLite archive paths during store access, snapshots, and freshness checks.

- Preserve literal paths in SQLite freshness checks to prevent missed or spurious refreshes caused by neighboring files; reject ambiguous Windows paths.

- Preserve literal filesystem paths when opening SQLite stores so trailing whitespace cannot select or modify a neighboring archive; reject ambiguous trailing spaces and dots in plain Windows filesystem paths.

- Preserve literal source and destination paths in SQLite cache snapshots so trailing spaces cannot select or overwrite a neighboring archive; reject ambiguous trailing spaces and dots in Windows path components.

- Update the indirect x/crypto dependency to remove the retired OpenPGP package flagged by GO-2026-5932; Crawlkit does not import that package.

- Update SQLite to v1.61.1 while retaining its required libc v1.79.0 runtime and the Go 1.27.0 minimum.
- Run pinned downstream compatibility checks alongside library validation to shorten CI feedback without skipping either gate.

- Keep weekly main CodeQL scans instead of repeating analysis on every main push, retain every pull-request scan, and add independently scheduled manual full scans.

## 0.17.3 - 2026-10-23

**Highlights:** Database writes waiting for SQLite locks now honor context cancellation and deadlines.

- Update SQLite to v1.61.0 and its required libc v1.79.0 runtime so writes waiting for database locks honor context cancellation and deadlines; retain the Go 1.27.0 minimum.

## 0.17.2 - 2026-10-20

**Highlights:** Rebuild with Go 1.27.3 to fix the reachable crypto/x509 certificate-validation vulnerability.

### Security

- Build with Go 1.27.3 to fix the reachable crypto/x509 certificate-validation vulnerability GO-2026-6809 while retaining the Go 1.27.0 minimum; require fleet-signed release tags.

## 0.17.1 - 2026-10-20

**Highlights:** Refreshed security analysis and dependency checks, with more reliable Crabbox validation and macOS release preflight.

- Fix Crabbox hydration readiness and shutdown with lease-scoped state files, and allow automatic local hydration by omitting an unsupported explicit cache option.
- Update SQLite's indirect pprof test dependency to the October 16 revision while preserving the required SQLite/libc version pair and Go 1.27.0 minimum.
- Update govulncheck to v1.9.0, CodeQL to v4.39.0, and TruffleHog to v3.99.3 for current security analysis tooling while retaining the Go 1.27.0 minimum.
- Refresh pprof, Go analysis tooling, and the pinned TruffleHog action while retaining the Go 1.27.0 minimum and SQLite's required libc version.
- Move macOS release preflight to Xcode 27, retaining macOS 13 deployment checks and verifying Intel execution through Rosetta.
- Add an explicit release-workflow dry run to validate signed builds without creating a tag or publishing a release; preserve the existing-version guard for real releases.

## 0.17.0 - 2026-10-11

**Highlights:** Stable private copies of live files, plus Go 1.27.2 standard-library security fixes.

- Add `cache.CopyStable` and `cache.CopyStableFiles` with bounded retries, source identity checks, size and space limits, and caller-owned validation for live file copies; protect Windows copies with a private ACL and allow cleanup retries after blocked deletion. Thanks @arimendelow.
- Build and validate with Go 1.27.2 to pick up standard-library security fixes, retain the Go 1.27.0 module minimum, and update the pinned TruffleHog action to v3.99.0. Thanks @dependabot.
- Refresh ANSI rendering, terminal widths, OS support, cryptography, Unicode, pprof, and dead-code analysis dependencies.
- Refresh indirect go-strftime and pprof dependencies while retaining the Go 1.27.0 minimum and the matching SQLite/libc runtime versions.
- Use one shared autoreview installation from `openclaw/agent-skills`; repository entrypoints now receive upstream fixes without copied helpers or test suites.

## 0.16.8 - 2026-10-03

**Highlights:** More resilient SQLite WAL handling and faster large statement binding.

- Update the SQLite driver to v1.60.1 with its required libc v1.77.1 runtime. WAL shared-memory read faults now return an I/O error instead of crashing the process, and binding statements with many parameters no longer scales quadratically. Retain SQLite 3.53.4 and the Go 1.27.0 minimum.
- Refresh the pinned CodeQL action to v4.38.2 and TruffleHog action to v3.97.9.

## 0.16.7 - 2026-10-01

- Preserve newly copied sidecar files after case-only directory renames on case-folding filesystems while pruning stale siblings; keep source spelling in manifests. Thanks @SebTardif.

## 0.16.6 - 2026-09-27

**Highlights:** Much faster embedding decoding and exact vector scoring, with opt-in portable SIMD kernels.

- Speed up 1,536-dimensional vector decode-and-score scans by 5.9× on Apple Silicon, with opt-in `GOEXPERIMENT=simd` kernels adding 1.7× and retaining the scalar fallback.
- Refresh automatic Gitcrawl compatibility qualification across 34 app commits, including fixture-only Git maintenance isolation, and advance its API baseline to published Crawlkit v0.16.5. Keep both complete CLI suites and the manual qualification pins unchanged.

## 0.16.5 - 2026-09-22

**Highlights:** Safer sidecar paths and a faster SQLite runtime.

- Reject overlapping sidecar roots expressed with mixed relative and absolute paths, and reject nested destination directory symlinks before copying so managed files cannot be written outside the target or pruned through an alias.
- Preserve literal whitespace in sidecar directory names and reject ambiguous Windows directory aliases so sync cannot overwrite or prune a different, trimmed destination.
- Update the SQLite driver to v1.59.0 with its required libc v1.75.7 runtime for faster Linux memory operations and fewer callback allocations, retaining the Go 1.27.0 minimum.

## 0.16.4 - 2026-09-20

- Accept reordered snapshot columns during incremental and merge planning when column names are identical and unique, preserving shard replacement and integrity checks.
- Bound scheduler output draining after command exit or cancellation so descendants cannot indefinitely block discovery or hold the refresh-run lock through inherited pipes.
- Reject path-bearing cache snapshot names before publication while preserving literal valid filenames, preventing writes outside the cache directory. Thanks @SebTardif.

## 0.16.3 - 2026-09-13

- Honor configured embedding request timeouts with caller-supplied HTTP clients without mutating those clients; retain shorter client and context deadlines.
- Preserve literal systemd command arguments and executable names; reject executable-path characters that systemd cannot load.
- Preserve file and SQLite capture contents when `MaxFileBytes` is the maximum signed 64-bit value; keep overflow-free bounded reads for growing sources.
- Read and repair long scheduler history records without blocking later runs or status checks.
- Publish changes to zero-row backup counter keys while reusing unchanged encrypted shards.
- Apply private permissions before overwriting existing controller configurations.
- Allow explicit controller configuration paths without a home directory while preserving default and tilde-path validation.
- Refresh indirect test and generator dependencies: pprof, x/exp, x/tools v0.50.0, and modernc/cc v4.29.7 while preserving SQLite's required libc version.
- Run the same validation gates locally and in Linux CI, including formatting, and cancel superseded automatic CI runs.

## 0.16.2 - 2026-09-11

**Highlights:** Updated runtime dependencies and refreshed analysis tooling.

- Refresh operating-system support to x/sys v0.48.0, cryptography to x/crypto v0.57.0, Unicode text handling to x/text v0.42.0, and terminal character widths to go-runewidth v0.0.30 while retaining the Go 1.27.0 minimum. Thanks @dependabot.
- Update deadcode to v0.50.0, govulncheck to v1.8.0, and the pinned CodeQL action to v4.38.0.

## v0.16.1 - 2026-09-11

- Bound worker shutdown when cancellation arrives during retry or completion
  persistence. Remaining claims share one cleanup deadline instead of waiting
  a separate storage timeout per job; rejected batches use the same bound.

## v0.16.0 - 2026-09-11

- Add the generic `worker` runtime for continuous processing over application-owned
  durable queues, with bounded batches, fresh-input priority, cancellation,
  retry/backoff, and safe status snapshots.
- Define revision and lease fencing contracts so background results cannot
  overwrite newer input; applications retain their schemas, eligibility rules,
  transactions, and result persistence.
- Budget leases for slow storage failure cleanup and bound shutdown cleanup for
  the entire batch. SQLite-backed recovery tests and controlled-clock regressions
  cover edits, deletes, expired ownership, duplicate completion, and slow cleanup.

## v0.15.1 - 2026-09-09

- Preserve optional caller-owned warnings in remote ingest manifests and archive
  snapshot metadata without changing the v1 protocol or legacy JSON payloads.

## v0.15.0 - 2026-09-08

- Reject unsupported cascading foreign keys and triggers before generic
  incremental snapshot mutation, preserving skipped and destination-only rows.
  Dependency-aware custom importer callbacks retain their existing contract.
  Classify validated, manifest-selected work before dependency checks and hooks.
- Preserve exact signed integers on snapshot import while retaining ordinary
  numeric callback types. Refuse unsafe v1 integers, BLOBs, invalid text and
  unrepresentable numbers before export promotion instead of silently losing data.
- Stage snapshot exports in immutable generations and publish the manifest
  last, preserving prior packs on failure and logical incremental shard IDs.
  Read tables in one transaction, with additive caller-owned `ReadTx` and
  transaction-aware `FilterTx` options.
- Publish encrypted backup rotations with unique immutable shard and index
  paths under a held writer lock. Preserve the prior pack on failure, restrict
  cleanup to its manifest-owned paths, and report post-commit cleanup errors
  together with the committed manifest.
- Hold a persistent OS lock for the complete scheduler run; repeated cleanup
  cannot remove another owner's lock. Legacy PID locks require stopped-runner
  migration; stop all older runners before upgrading. Mixed old/new runners
  are not supported.
- Require secure, same-origin credential transport for remote redirects and
  provider-less token login and polling, preserving loopback development.
- Redact URL userinfo from Git command failures without changing successful
  archive output.
- Stage SQLite captures before replacement, remove stale destination sidecars,
  and preserve the previous bundle when capture or promotion fails. Raw file
  copies require a quiescent source or an app-owned coherent snapshot; staging
  does not make copies from a live writer transactionally consistent.
- Preserve sidecars when a configured source root is a symlink, and reject
  invalid source roots before creating the destination.
- Publish newly generated backup identities without overwriting a concurrent
  creator's key.
- Preserve unpublished local commits when `PullCurrent` receives an explicit
  remote, and reject divergent history instead of resetting it.
- Honor requested TOML permissions on existing files before writing replacement
  content, including the private default.
- Include Grain, iMessage, Photos, and WeChat in default metadata discovery
  without automatically scheduling source-specific imports.
- Reject newer SQLite schema versions before applying caller schema, release
  transactions when callbacks panic, and isolate unnamed in-memory stores while
  retaining explicitly named shared databases.
- Verify compressed shard hashes, sizes, and decoded row counts before committing full or incremental snapshot imports; bind supplied plans to current manifest metadata, reject inconsistent file paths and modern table row totals, and roll back corrupt imports. Preserve legacy manifests without per-file metadata; their nonnegative table row totals remain advisory, including positive values.

## v0.14.9 - 2026-09-05

**Highlights:** Safer snapshot shard paths and recovery from interrupted scheduler-history writes.

- Reject absolute and parent-traversing snapshot shard paths in full and incremental imports while preserving current-directory roots and literal filesystem names. Thanks @SebTardif.
- Recover truncated scheduler history tails after interrupted writes while preserving valid final records without a newline and reporting write or cleanup failures. Thanks @SebTardif.
- Update SQLite to v1.58.0 with its required libc v1.75.6 runtime, refresh x/crypto and go-runewidth, and prefer Go 1.27.1 while retaining the Go 1.27.0 minimum.
- Refresh the pinned TruffleHog secret-scanning action to v3.97.4 and GitHub Script to v9.0.0. Thanks @dependabot.

## v0.14.8 - 2026-08-30

- Default release checks to a 30-second HTTP timeout so unresponsive servers cannot hang checks indefinitely.
- Reject release dispatches for existing tags or releases before rebuilding artifacts, and serialize dispatch checks through publication.
- Require Go 1.27.0, update SQLite to v1.57.0 and supporting Go dependencies, and refresh deadcode, govulncheck, CodeQL, and TruffleHog validation tools.
- Update age to v1.3.2 for encrypted-backup fixes and input hardening.

## v0.14.7 - 2026-08-14

- Update `modernc.org/sqlite` to v1.56.0 for the SQLite 3.53.3 journal-rollback corruption fix and regenerated platform bindings.
- Require Go 1.26.6 for the latest standard-library security fixes.
- Refresh the pinned CodeQL init and analysis actions to v4.37.6.

## v0.14.6 - 2026-08-06

- Publish the module as an SSH-signed tag without a GitHub Release or attached
  `crawlctl` artifacts; the unified pipeline still needs its signing secrets
  provisioned before it can attach binaries.
- Fix the TUI filter so typing `q` appends to the query instead of quitting; `ctrl+c`/`ctrl+d` still quit while filtering.
- Fix TUI filter backspace to remove one rune instead of one byte, keeping CJK and emoji queries valid UTF-8.
- Guard `startRefresh` against overlapping runs so slow refreshes no longer stack goroutines; a manual refresh reports "Refresh already in progress".
- Rewrite the README to the shared project standard and move the full package inventory to `docs/packages.md`.
- Prepare the unified release pipeline for future Developer ID-signed and
  notarized `crawlctl` macOS archives and static Linux archives.

## v0.14.5 - 2026-08-02

- Publish the module as an SSH-signed tag without a GitHub Release or attached
  `crawlctl` artifacts; v0.14.4 remains the latest release with binary assets.
- Update Go dependencies and validation tools, including SQLite v1.55.0, `modernc.org/libc` v1.74.4, `go-colorful` v1.4.1, deadcode v0.48.0, and govulncheck v1.6.0; document caller-provided `file:` URI parameter pass-through.
- Refresh the pinned TruffleHog and CodeQL security actions to v3.96.0 and v4.37.4.
- Update the stale repository automation to the immutable v11.0.0 action revision.
- Raise the brokered AWS Crabbox root volume to 400 GB to match the current developer snapshot minimum.

## v0.14.4 - 2026-07-26

### Final attached CLI artifacts

- Publish the final GitHub release with attached `crawlctl` artifacts for macOS and Linux.

### Maintenance

- Update Go dependencies, including `go-runewidth` v0.0.27 and `x/crypto` v0.54.0, and refresh Actions Checkout to v7.0.1 and CodeQL Action to v4.37.3.
- Standardize local build and check commands under the shared crawler Makefile contract.

## v0.14.3 - 2026-07-17

### Highlights

- Update the bundled SQLite engine to v3.53.3 through `modernc.org/sqlite` v1.54.0.

### Maintenance

- Update terminal detection to `go-isatty` v0.0.23 and refresh CI security tooling.

## v0.14.2 - 2026-07-12

- Add a snapshot-scoped publisher status client helper so resumable publishers
  verify the exact immutable candidate instead of trusting an unrelated
  completed candidate from the unscoped status route, and reject successful
  responses that omit the snapshot or return a different snapshot, app, or
  archive.
- Add a 64 MiB mutable SQLite bundle default and preserve exact request content
  lengths for bounded remote uploads. The shipped
  `DefaultSQLiteBundleChunkSize` constant and immutable snapshot default remain
  256 MiB for caller and retry compatibility, including explicitly configured
  legacy mutable bundles. Mutable bundles retain their legacy part-count and
  aggregate-size, chunk-size, and object-size compatibility, while immutable
  snapshots enforce the negotiated 256 MiB part, 4 GiB object, 512 MiB
  compressed, and eight-part bounds. Bundle construction now rejects empty
  sources, removes partial temp artifacts on failure, and rejects source
  identity/content drift. Immutable uploads use private validated part
  snapshots and verify compressed and decompressed digests before any remote
  write. Every file-backed read is capped at its declared size plus one byte so
  concurrent same-inode growth is detected without consuming an unbounded tail.
  Mutable uploads retain bounded sequential file handling: `Size: -1` uses the
  statted file size for local verification while preserving unknown-length
  transport, and part digests remain optional but are verified when supplied.
  Minimal legacy manifests, index-keyed part matching, and no duplicate
  temporary staging are also preserved; tiny chunk sizes avoid caller-sized
  part-slice preallocation. Manifests use crawl-remote's
  deterministic two-space persisted JSON representation and are size-preflighted
  before full encoding: snapshots are capped at 64 KiB while legacy mutable
  manifests retain the service-compatible 1 MiB ceiling.

## v0.14.1 - 2026-07-12

- Add a publisher-authenticated archive status route and client helper so
  interrupted snapshot publication can resume without reader credentials.

## v0.14.0 - 2026-07-12

- Add immutable SQLite snapshot bundle manifests with deterministic source and representation digests, digest-scoped compressed objects and chunks, and explicit snapshot publishing helpers while preserving the legacy `current.*` bundle layout.
- Expose immutable snapshot capabilities separately from the currently served archive capabilities so publishers can safely resume staged profiles before cutover.

## v0.13.4 - 2026-07-09

- Require Go 1.26.5 to include the standard-library TLS security fixes.

## v0.13.3 - 2026-07-06

- Update the TOML parser to v2.4.3 for recursion, panic, and deeply nested input hardening.
- Keep paired CodeQL actions on one version during dependency updates and update TruffleHog to v3.95.8.

## v0.13.2 - 2026-07-02

- Add explicit monotonic snapshot merge planning and import-impact reporting so cache consumers can apply changed shards without silently replacing local rows, while exact mirrors retain replacement semantics.

## v0.13.1 - 2026-06-23

- Harden crawlkit scheduler, output, release-check, vector ranking, and CI
  workflow edges found by `clawpatch`.
- Expose remote ingest reset progress so crawl publishers can drain large
  Cloudflare D1 table replacements before sending row batches.

## v0.13.0 - 2026-06-19

- Add content-deduplicated encrypted file bundles with safe current and historical restore for crawler backups.
- Add shared SQL LIKE literal escaping for crawler search queries.
- Preserve Unicode combining marks in tokenized FTS5 queries.
- Add a safe tokenized FTS5 query helper for arbitrary user search input.
- Preserve unrelated tracked mirror edits across write synchronization rebases.
- Retry atomic branch-and-tag snapshot pushes after rebasing and retargeting unpublished tags.
- Update Go to 1.26.4 for current standard-library security fixes and add race and vulnerability CI gates.
- Preserve unpublished local mirror branches during pulls, clone the requested remote branch, and support caller-selected private repository directory modes.
- Allow managed sidecar trees to prune selected generated files while preserving unrelated files.
- Add non-mutating archive tag validation and rebase-based write synchronization for durable multi-machine backup retries.
- Add reusable Git snapshot history/tag/ref restoration, SQLite bundle snapshots, managed snapshot sidecars, mapped sync-state adapters, FTS5 helpers, and the shared contact-export contract; refresh stable dependencies.

## v0.12.2 - 2026-06-17

- Fix SQLite file URI generation for absolute Windows paths while preserving
  reserved-character escaping, and add Windows CI coverage.

## v0.12.1 - 2026-06-17

- Harden crawlkit maintenance surfaces found by `clawpatch`: safer `crawlctl`
  log tailing, GOWORK-isolated validation, atomic backup/cache/store writes,
  safer snapshot incremental imports, scoped state schemas, scheduler lock and
  interval handling, release/version checks, remote bearer-token transport
  validation, and path-scoped mirror commits.

## v0.12.0 - 2026-06-10

- Add shared `vector.Search` backends, including the existing exact cosine
  scorer and an optional Python `turbovec` bridge for downstream semantic
  search over dimensions divisible by 8 up to 8,192. Thanks @vincentkoc.
- Add a `remote.Client.UploadSQLite` helper, SQLite object metadata in remote
  status payloads, and contract metadata for publisher-side raw SQLite archive
  uploads.
- Add gzip-compressed SQLite bundle manifests, chunk builders, and upload
  helpers for R2-backed remote archive bootstrap/fallback data.

## v0.9.0 - 2026-05-28

- Add explicit `remote` protocol contract metadata and a public
  `Client.Contract` helper so Worker-fronted archive services can prove their
  supported routes, auth roles, query names, and ingest tables without coupling
  Cloudflare deployment state to the Go module.

## v0.8.0 - 2026-05-27

- Add provider-neutral `remote` client/config/status contracts for
  Worker-fronted cloud archives, including authenticated query, batch-read,
  ingest, archive listing, and GitHub login helper calls.
- Add remote archive fields to `control.Status` and database inventories so
  downstream apps can report D1/Worker storage without pretending it is a local
  SQLite path.

## v0.7.0 - 2026-05-22

- Add `crawlctl`, a cross-platform controller for discovering crawl apps, running configured refresh jobs, recording JSONL run history, tailing logs, and installing OS-native schedules through launchd, systemd, Windows Task Scheduler, or cron output.
- Add the `scheduler` package for crawl app discovery, legacy app adapters, job expansion, single-process run locking, native schedule rendering, and run-history helpers.

## v0.6.0 - 2026-05-17

- Add `releasecheck` helpers for cached GitHub release checks and safe stderr
  update notices in downstream crawl app CLIs.

## v0.5.3 - 2026-05-17

- Add OpenAI-compatible embedding dimensions, raw API-key injection, user-agent
  forwarding, response headers on HTTP errors, and float64 vectors for
  downstream stores that need exact JSON embedding values.

## v0.5.2 - 2026-05-11

- Add opt-in platform-native config/runtime paths to `config.App`, with
  XDG/macOS defaults and migration-safe legacy path fallback.

## v0.5.1 - 2026-05-08

- Add reusable `backup` helpers for age identities, encrypted JSONL/Gzip shards,
  manifests, recipient tracking, shard hash verification, and stale shard
  cleanup.

- Add reusable `embed` providers for OpenAI, OpenAI-compatible endpoints,
  Ollama, and llama.cpp, including probe diagnostics and rate-limit errors.
- Add reusable `vector` helpers for float32 blobs, dimension validation,
  cosine similarity, top-k sorting, and reciprocal-rank fusion.

## v0.4.2 - 2026-05-08

- Add snapshot file fingerprints and an incremental import planner/executor so downstream apps can import changed JSONL/Gzip shards without deleting every table.
- Move the module path to `github.com/openclaw/crawlkit`.
- Bump routine Go module dependencies.

## v0.4.1 - 2026-05-06

- Add GitHub Sponsors funding metadata.
- Add crawlkit agent guidance for shared-library maintenance.
- Document downstream adoption status for `gitcrawl`, `discrawl`, `slacrawl`,
  and `notcrawl`, including the app-owned provider/auth/privacy boundary.
- Document the `crawlkit` versus crawl-app boundary for embeddings, search,
  inference, sync state, snapshots, SQLite, and git mirrors.
- Add safer `mirror` helpers for origin updates, existing-origin pulls,
  path-scoped commits, and portable SQLite sidecar cleanup.
- Add `state.ScopedStore` and `state.CursorStore` adapters for legacy sync
  state table shapes used by downstream apps.

## v0.4.0 - 2026-05-05

- Initial `crawlkit` module scaffold.
- Add the `control` package to the public package inventory for app metadata,
  command manifests, status payloads, and database inventory.
- Add `tui`, a shared Bubble Tea terminal archive browser used by the crawl apps for consistent `tui` command behavior.
- Improve `tui` rows with compact column rendering, pane-specific scrolling, and full-height pane borders.
- Tune `tui` pane colors and mouse-wheel buffering to better match the `gitcrawl` terminal browser feel.
- Add shared `tui` explorer controls: mouse row selection, pane-aware right-click menus, help/sort menus, and stable sorting by time/title/kind/scope/container/author.
- Align `tui` pane chrome with `gitcrawl`: wide three-column layout, split/stacked resize modes, focused pane titles, compact row headers, click-to-sort headers, and floating right-click menus.
- Make the shared `tui` explorer group-aware: left pane now shows channels/people or document parents, middle pane shows group members, and right pane shows detail/thread content.
- Polish shared `tui` detail panes with chat-style transcript rendering, document location/preview sections, chronological chat member ordering, and compact columns in narrower tmux panes.
- Fix shared `tui` pane-specific header sorting, scope sorting, and stable detail metadata labels across crawl apps.
- Render shared `tui` parent/member panes with gitcrawl-style table columns, row styling, pane-local header sorting, and a 24-line minimum layout.
- Use a gitcrawl-style viewport for `tui` detail panes so long threads and document previews scroll cleanly inside the focused pane.
- Render `tui` detail content with gitcrawl-style sections, rules, markdown-ish wrapping, and pane-width-aware chat/document previews.
- Add gitcrawl-style pane-specific sorting so group rows and member/message rows keep independent sort modes from headers or the sort menu.
- Add a gitcrawl-style `d` detail-mode toggle so noisy metadata can collapse behind compact chat/document previews.
- Add a shared `v` group-view toggle so chat archives can pivot left pane by channel, person, or thread, and document archives by parent, database, or workspace.
- Add gitcrawl-style selected-row actions for opening URLs and copying URLs, titles, or rendered detail text from the TUI action menu.
- Add gitcrawl-style `a` action-menu shortcut, context-specific action menu titles, and double-click-to-open selected archive rows.
- Add gitcrawl-style body-link actions for opening or copying links found in selected chat messages and document previews.
- Refine the shared TUI toward `gitcrawl` parity with semantic pane titles, compact readable detail by default, bounded document previews, and conversation-window fallback for unthreaded chat messages.
- Match more of the `gitcrawl` interaction model in the shared TUI: action menus now keep the detail pane chrome, and `s`/`m` cycle group/member sorting while `S` opens the full sort menu.
- Preserve useful `tui` table columns in 120-column tmux panes so group rows keep date/age and member rows keep time/age/who/title instead of collapsing to title-only lists.
- Start chat and document `tui` detail panes in compact readable mode, while keeping `d` as the compact/full detail toggle for metadata.
- Trim redundant chat member columns so message panes prioritize time, age, author, and title instead of repeating the selected channel/kind on every row.
- Default single-channel chat archives to a people/group view so the left pane stays useful for Discord and Slack data.
- Match `gitcrawl` TUI resize breakpoints: 140+ columns use three panes, 100-139 uses top split plus full-width detail, and narrow terminals stack.
- Include selected chat row URLs in full detail properties so message panes expose the same useful link context as `gitcrawl`.
- Align shared TUI pane accents, header, footer, and selected-row colors with the current `gitcrawl` terminal browser palette.
- Match `gitcrawl` help behavior by rendering `?` help inside the detail pane instead of replacing the screen with a menu.
- Keep medium-width group panes focused on count/date/age/name instead of repeating the group kind on every row.
- Bring shared TUI detail and sort behavior closer to `gitcrawl`: archive groups can sort by count or time from headers, selected chat messages render before surrounding conversation context, document previews appear before metadata, and detail fields use `key: value` labels.
- Keep split-width member tables readable by rendering compact dates instead of truncated ISO timestamps.
- Open chat and document TUIs on the densest group by default, matching `gitcrawl`'s count-first startup so the middle pane is populated immediately.
- Prioritize gitcrawl-style footer muscle-memory controls in compact tmux panes before app-specific extras.
- Render selected chat message bodies with the same transcript marker as their speaker line so detail panes read more like chat.
- Show chat reply counts in detail metadata when apps provide thread/reply counts.
- Force the Bubble Tea program to shut down on terminal signals so interrupted TUIs restore terminal modes and do not leave orphaned tmux panes.
- Rename the public package nouns to `config`, `store`, `snapshot`, `mirror`, `state`, `output`, `tui`, and `cache`.
- Show pane-specific action menu titles in the TUI status/footer instead of leaking generic row/context labels.
- Add `snapshot.ImportOptions.Progress` so apps can report table/file-level import progress in CI logs.
- Match `gitcrawl` action-menu muscle memory: keyboard `a` opens a general detail-pane menu, right-click keeps pane-scoped floating menus, and `q`/Esc close menus.
- Keep chat/document TUI groups scoped by workspace/server so same-named channels, people, parents, or databases do not collapse into one misleading pane row.
- Add a chat member relation column so Slack/Discord message panes distinguish normal messages, thread roots, and replies at a glance.
- Add gitcrawl-style non-selectable section rows to the TUI context pane, with chronological date breaks for chat and page/database sections for document archives.
