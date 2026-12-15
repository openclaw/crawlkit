package backup

import (
	"context"
	"os"
)

type shardCheck struct {
	path, hash string
	plainBytes int64
}

// Verification failures apply to one expected payload in the locked refresh.
type shardReuse struct {
	claimed  map[string]bool
	rejected map[shardCheck]bool
	verify   func(context.Context, Config, shardCheck) (int64, bool, error)
}

func newShardReuse() *shardReuse {
	return &shardReuse{claimed: map[string]bool{}, rejected: map[shardCheck]bool{}, verify: verifyShard}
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
	if r.rejected[key] {
		return 0, false, nil
	}
	size, ok, err := r.verify(ctx, cfg, key)
	if !ok && err == nil {
		r.rejected[key] = true
	}
	return size, ok, err
}
