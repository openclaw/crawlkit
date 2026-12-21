package remote

import (
	"context"
	"crypto/sha256"
	"errors"
	"strconv"
	"strings"
)

const (
	// These optional routes do not advertise receiver support or authorization.
	GitHubSeedContract      = "gitcrawl-seed-v1"
	GitHubSeedsRoute        = "/v1/apps/gitcrawl/archives/:archive/seeds"
	GitHubSeedChunksRoute   = GitHubSeedsRoute + "/:seed_id/chunks/:index"
	GitHubSeedCompleteRoute = GitHubSeedsRoute + "/:seed_id/complete"
	// GitHubRetainedSnapshotProfile carries a stopped archive without claiming
	// a live native change journal or incremental acquisition completeness.
	GitHubRetainedSnapshotProfile = "gitcrawl-retained-snapshot-v1"
)

// GitHubSeedManifest binds native capture evidence to exact seed request bytes.
// It grants no scope, exclusion-policy, publication or baseline authorization.
// NativeSHA256 describes the native inventory, not a transport-body hash.
type GitHubSeedManifest struct {
	Contract      string      `json:"contract"`
	App           string      `json:"app"`
	Archive       string      `json:"archive"`
	BindingID     string      `json:"binding_id"`
	SeedID        string      `json:"seed_id"`
	Profile       string      `json:"profile"`
	NativeSchema  int         `json:"native_schema"`
	NativeThrough string      `json:"native_through"`
	Repository    string      `json:"repository"`
	RepositoryID  string      `json:"repository_id"`
	ScopeSHA256   string      `json:"scope_sha256"`
	NativeSHA256  string      `json:"native_sha256"`
	Tables        []SeedTable `json:"tables"`
}

type GitHubSeedChunk struct {
	Contract       string   `json:"contract"`
	App            string   `json:"app"`
	Archive        string   `json:"archive"`
	BindingID      string   `json:"binding_id"`
	SeedID         string   `json:"seed_id"`
	Index          int      `json:"index"`
	ExpectedCursor string   `json:"expected_cursor"`
	Changes        []Change `json:"changes"`
}

type GitHubSeedComplete struct {
	Contract       string `json:"contract"`
	App            string `json:"app"`
	Archive        string `json:"archive"`
	BindingID      string `json:"binding_id"`
	SeedID         string `json:"seed_id"`
	ManifestSHA256 string `json:"manifest_sha256"`
	ExpectedCursor string `json:"expected_cursor"`
}

type GitHubSeedPlan struct {
	manifest GitHubSeedManifest
	seedBinding
}

var githubSeedTables = [...]string{
	"repositories", "threads", "comments", "thread_child_observation_reservations",
	"thread_child_observation_memberships", "thread_exclusions", "thread_excluded_nodes",
}

var githubClusterSeedTables = [...]string{"selection", "groups", "members", "threads"}

// Manifest returns caller-owned metadata; changing it cannot change this plan.
func (p *GitHubSeedPlan) Manifest() GitHubSeedManifest {
	m := p.manifest
	m.Tables = cloneSeedTables(m.Tables)
	return m
}

func (p *GitHubSeedPlan) ManifestSHA256() string { return p.digest }

// EncodeGitHubSeedManifest preserves table/chunk/row order. Persist these
// bytes; transport hashes never use a JSON re-encoding.
func EncodeGitHubSeedManifest(m GitHubSeedManifest) ([]byte, error) {
	if _, err := validateGitHubSeedManifest(m); err != nil {
		return nil, err
	}
	return encodeSeed(m)
}

func EncodeGitHubSeedChunk(chunk GitHubSeedChunk) ([]byte, error) {
	if err := githubProtocol.validateChunk(seedChunk(chunk)); err != nil {
		return nil, err
	}
	return encodeSeed(chunk)
}

func EncodeGitHubSeedComplete(complete GitHubSeedComplete) ([]byte, error) {
	if err := githubProtocol.validateComplete(seedComplete(complete)); err != nil {
		return nil, err
	}
	return encodeSeed(complete)
}

var githubProtocol = seedProtocol{
	name: "GitHub", app: "gitcrawl", contract: GitHubSeedContract,
	tables: append(githubSeedTables[:], githubClusterSeedTables[:]...),
}

func validateGitHubSeedManifest(m GitHubSeedManifest) ([]seedDescriptor, error) {
	if err := githubProtocol.validateIdentity(m.Contract, m.App, m.Archive, m.BindingID, m.SeedID); err != nil {
		return nil, err
	}
	if (m.Profile != "gitcrawl-private-report-v1" && m.Profile != "gitcrawl.public-durable-cluster-context/v1" && m.Profile != GitHubRetainedSnapshotProfile) || m.NativeSchema != 16 {
		return nil, errors.New("unsupported GitHub seed profile/schema")
	}
	parts := strings.Split(m.Repository, "/")
	if !changeMetadata(m.Repository, maxChangeIDBytes, false) || len(parts) != 2 || parts[0] == "" || parts[1] == "" ||
		strings.ContainsAny(m.Repository, " \t\r\n\\") || strings.ToLower(m.Repository) != m.Repository {
		return nil, errors.New("seed repository must be an exact lowercase owner/repo")
	}
	id, err := strconv.ParseInt(m.RepositoryID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != m.RepositoryID {
		return nil, errors.New("seed repository ID must be a positive canonical int64")
	}
	if !seedHex(m.ScopeSHA256, sha256.Size) || !seedHex(m.NativeSHA256, sha256.Size) {
		return nil, errors.New("invalid seed scope/native inventory digest")
	}
	if m.Profile == "gitcrawl.public-durable-cluster-context/v1" {
		if m.NativeThrough != "gitcrawl-cluster-v1:"+m.ScopeSHA256+":"+m.NativeSHA256 {
			return nil, errors.New("invalid GitHub cluster seed content anchor")
		}
		return validateSeedTables(m.Tables, githubClusterSeedTables[:])
	}
	if m.Profile == GitHubRetainedSnapshotProfile {
		anchor, err := ParseGitHubSnapshotAnchor(m.NativeThrough)
		if err != nil || anchor.ScopeSHA256 != m.ScopeSHA256 || anchor.InventorySHA256 != m.NativeSHA256 {
			return nil, errors.New("invalid GitHub retained snapshot anchor")
		}
		return validateSeedTables(m.Tables, githubSeedTables[:])
	}
	anchor, err := ParseGitHubNativeAnchor(m.NativeThrough)
	if err != nil || anchor.Version != GitHubNativeV1 || anchor.ScopeSHA256 != m.ScopeSHA256 || anchor.InventorySHA256 != m.NativeSHA256 {
		return nil, errors.New("invalid GitHub seed native anchor")
	}
	return validateSeedTables(m.Tables, githubSeedTables[:])
}

func (p *GitHubSeedPlan) binding() *seedBinding {
	if p == nil {
		return nil
	}
	return &p.seedBinding
}

func (p *GitHubSeedPlan) ValidateChunk(body []byte) (GitHubSeedChunk, error) {
	chunk, err := githubProtocol.checkChunk(p.binding(), body)
	return GitHubSeedChunk(chunk), err
}

func (p *GitHubSeedPlan) ValidateComplete(body []byte) (GitHubSeedComplete, error) {
	complete, err := githubProtocol.checkComplete(p.binding(), body)
	return GitHubSeedComplete(complete), err
}

func (c *Client) BeginGitHubSeed(ctx context.Context, archive string, p *GitHubSeedPlan, body []byte) (SeedReceipt, error) {
	return githubProtocol.beginSeed(ctx, c, archive, p.binding(), body)
}

func (c *Client) ApplyGitHubSeedChunk(ctx context.Context, archive string, p *GitHubSeedPlan, body []byte) (SeedReceipt, error) {
	return githubProtocol.applySeedChunk(ctx, c, archive, p.binding(), body)
}

func (c *Client) CompleteGitHubSeed(ctx context.Context, archive string, p *GitHubSeedPlan, body []byte) (SeedReceipt, error) {
	return githubProtocol.completeSeed(ctx, c, archive, p.binding(), body)
}
