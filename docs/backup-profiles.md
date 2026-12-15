# Backup encryption profiles

The `backup` package writes classic age/X25519 backups unless a caller explicitly
sets `Config.CryptoProfile`. Existing format-1 archives, classic identity helpers,
and recipient-only classic writers remain supported.

`CryptoProfileHybrid` selects `age-mlkem768x25519-v1`, using age's maintained
ML-KEM-768/X25519 hybrid recipient. It writes backup format 2. This is an opt-in
capability; it does not change any application's default or convert an archive.

```go
recipient, err := backup.EnsureIdentityProfile(identityPath, backup.CryptoProfileHybrid)
if err != nil {
    return err
}
cfg := backup.Config{
    Repo:          newHybridArchivePath,
    Identity:      identityPath,
    Recipients:    []string{recipient},
    CryptoProfile: backup.CryptoProfileHybrid,
}
manifest, err := backup.WriteSnapshot(ctx, cfg, shards, backup.Manifest{})
```

Keep the identity outside the archive, private and recoverable according to the
application's custody policy. A hybrid write requires a readable hybrid identity
whose recipient occurs in the configured recipient set. A missing, classic, or
unmatched identity fails before destination mutation. Mixed classic/hybrid
recipients, unknown profiles, and profile/format mismatches are errors; the
library never retries with weaker encryption. `Config.CryptoProfile` and the
manifest's `crypto_profile` field use `omitempty`, so old serialized classic
configuration remains classic.

| Caller or archive | Behavior |
| --- | --- |
| Zero selector or `CryptoProfileClassic` | Reads and writes classic format 1. Existing classic helper behavior remains available. |
| Explicit `CryptoProfileHybrid` | Reads and writes format 2 with the stable hybrid profile name. Requires matching local recovery identity before writing. |
| Format-1-only reader | Refuses format 2 as unsupported. Preserve the classic archive and its identity for that reader. |
| Wrong, mixed, or unknown profile | Refuses; no fallback, automatic conversion, or key replacement. |

Use a new archive root for the first hybrid snapshot. Before publication it may
be absent, empty, or a newly initialized standalone Git repository with an
unborn branch and no objects, references, index, reflogs, or alternate/linked
repository metadata. Its root may contain only `.git` and the persistent
`.crawlkit-backup.lock`; empty `data` directories left by a
failed first publication are also allowed. A root with unpublished data files
but no manifest is refused. Subsequent snapshots must match the existing manifest's
profile, checked again under the writer lock. Low-level hybrid `WriteShard`
callers should first establish the archive with `WriteSnapshot`; normal callers
should use `WriteSnapshot` or `WriteSnapshotWithFiles` for complete publication.
The legacy `WriteManifest` helper remains classic-only and refuses to replace a
hybrid manifest. Hybrid publication requires the config-aware snapshot API.
Do not point a hybrid writer at a classic archive, remove its manifest to force
conversion, or delete the classic key or Git history.

Readers must set their intended profile explicitly. `ReadManifest` and
`ReadManifestAt` return public metadata; that metadata is not a signature or a
trusted instruction to choose an algorithm. `ReadSnapshot[At]` and
`RestoreFiles[At]Under` validate the selected format and authenticate ciphertext.
Hybrid metadata also validates canonical recipients, confined object paths,
declared encrypted sizes, hashes, row counts, and duplicate JSON keys. Classic
format-1 recovery keeps its existing acceptance rules.

Publication retains immutable objects, a manifest written last, and cleanup
limited to paths owned by the previous manifest. Before publication fails, newly
created unpublished objects are removed. If cleanup fails after publication, the
returned manifest is the committed one and the error says cleanup failed. Each
restored file is verified before replacing that destination file; restoring a
whole directory is not an all-files transaction. On error the restore count includes
every destination already replaced, including a replacement followed by a directory
sync error. Restore into a destination whose names and directories are under the
caller’s control throughout the operation. Name checks and replacement are distinct
filesystem operations. Historical reads resolve one
Git commit and require every loaded object to come from that commit.

Applications own supported-reader coordination, key custody and backup,
retained-data policy, rollout, recovery drills, and any eventual classic
retirement. The new library capability does not settle those policies.
