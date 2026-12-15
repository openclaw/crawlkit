package backup

import (
	"context"
	"encoding/hex"
	"iter"
	"os"
	"strings"
)

type shardCheck struct {
	path, hash string
	plainBytes int64
}

// Verification failures apply to one expected payload in the locked refresh.
type shardReuse struct {
	names    map[string]string
	groups   map[entryHint][]reuseObject
	assigned map[string]*shardAssignment
	rejected map[shardCheck]bool
	verify   func(context.Context, Config, shardCheck) (int64, bool, error)
}

func newShardReuse() *shardReuse {
	return &shardReuse{names: map[string]string{}, groups: map[entryHint][]reuseObject{}, assigned: map[string]*shardAssignment{}, rejected: map[shardCheck]bool{}, verify: verifyShard}
}

type reuseObject struct {
	entry backupEntry
	key   string
}

// The allocator claims directory entries. Keep the candidate's spelling for
// the manifest, including when several paths resolve to the same entry.
func (r *shardReuse) objectKey(cfg Config, path string) (string, error) {
	if key, known := r.names[path]; known {
		return key, nil
	}
	target, err := ResolveShardPath(cfg.Repo, path)
	if err != nil {
		return "", err
	}
	key := path
	if info, err := os.Lstat(target); err == nil {
		entry := backupEntry{target, info}
		bucket := hint(info)
		for _, other := range r.groups[bucket] {
			same, err := sameBackupEntry(entry, other.entry, cfg.Repo)
			if err != nil {
				return "", err
			}
			if same {
				key = other.key
				break
			}
		}
		if key == path {
			r.groups[bucket] = append(r.groups[bucket], reuseObject{entry, path})
		}
	}
	r.names[path] = key
	return key, nil
}

func verifyShard(ctx context.Context, cfg Config, check shardCheck) (int64, bool, error) {
	target, err := ResolveShardPath(cfg.Repo, check.path)
	if err != nil {
		return 0, false, err
	}
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() || !verifiedStoredPayload(ctx, cfg, target, check.hash, check.plainBytes) {
		return 0, false, ctx.Err()
	}
	return info.Size(), true, nil
}

func (r *shardReuse) check(ctx context.Context, cfg Config, key shardCheck) (int64, bool, error) {
	// The current holder already verified these bytes under the writer lock.
	object := key
	object.path = r.names[key.path]
	if owner := r.assigned[object.path]; owner != nil && owner.request.hash == key.hash && owner.request.plainBytes == key.plainBytes {
		return owner.entry.Bytes, true, nil
	}
	if r.rejected[object] {
		return 0, false, nil
	}
	size, ok, err := r.verify(ctx, cfg, key)
	if !ok && err == nil {
		r.rejected[object] = true
	}
	return size, ok, err
}

// Prefer the original table when a legacy unversioned object and generated
// objects share a logical path. An unversioned object can also survive a rename.
func (m Manifest) logicalEntries(table, rel, hash string) iter.Seq[ShardEntry] {
	return func(yield func(ShardEntry) bool) {
		unversioned, found := m.Entry(rel)
		canUse := found && unversioned.SHA256 == hash
		if canUse && unversioned.Table == table && !yield(unversioned) {
			return
		}
		legacy := versionedShardPath(rel, hash)
		prefix := strings.TrimSuffix(legacy, ".age") + "-"
		for _, entry := range m.Shards {
			if entry.Table != table || entry.SHA256 != hash {
				continue
			}
			suffix, generated := strings.CutPrefix(entry.Path, prefix)
			generation := strings.TrimSuffix(suffix, ".age")
			_, hexErr := hex.DecodeString(generation)
			if entry.Path == legacy || (generated && strings.HasSuffix(suffix, ".age") &&
				len(generation) == 32 && hexErr == nil && strings.ToLower(generation) == generation) {
				if !yield(entry) {
					return
				}
			}
		}
		if canUse && unversioned.Table != table {
			yield(unversioned)
		}
	}
}

type shardRequest struct {
	table, logical, hash string
	plainBytes           int64
}

type shardAssignment struct {
	request shardRequest
	entry   ShardEntry
}

// Move an earlier selection only when this record has no free, verified
// candidate. A physical name can also be another record's logical name.
func (r *shardReuse) assign(ctx context.Context, cfg Config, old Manifest, dest *shardAssignment, seen map[string]bool) (bool, error) {
	req := dest.request
	for _, move := range []bool{false, true} {
		for candidate := range old.logicalEntries(req.table, req.logical, req.hash) {
			object, err := r.objectKey(cfg, candidate.Path)
			if err != nil {
				return false, err
			}
			owner := r.assigned[object]
			if seen[object] || (owner != nil) != move || (owner != nil && owner.request == req) {
				continue
			}
			size, ok, err := r.check(ctx, cfg, shardCheck{candidate.Path, req.hash, req.plainBytes})
			if err != nil {
				return false, err
			}
			if !ok {
				continue
			}
			seen[object] = true
			if owner != nil {
				moved, err := r.assign(ctx, cfg, old, owner, seen)
				if err != nil {
					return false, err
				}
				if !moved {
					continue
				}
			}
			candidate.Table, candidate.Rows, candidate.Bytes = req.table, dest.entry.Rows, size
			dest.entry = candidate
			r.assigned[object] = dest
			return true, nil
		}
	}
	return false, nil
}
