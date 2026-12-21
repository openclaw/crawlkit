package remote

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
)

const (
	// These optional routes do not advertise receiver support or authorization.
	SlackSeedContract      = "slacrawl-seed-v1"
	SlackSeedsRoute        = "/v1/apps/slacrawl/archives/:archive/seeds"
	SlackSeedChunksRoute   = SlackSeedsRoute + "/:seed_id/chunks/:index"
	SlackSeedCompleteRoute = SlackSeedsRoute + "/:seed_id/complete"
)

// SlackSeedScope describes the proposed private archive scope, not permission
// to publish it. Source admission and receiver authorization remain downstream.
type SlackSeedScope struct {
	WorkspaceID           string   `json:"workspace_id"`
	ChannelIDs            []string `json:"channel_ids"`
	IncludeWorkspaceUsers bool     `json:"include_workspace_users"`
}

type SlackSeedManifest struct {
	Contract      string         `json:"contract"`
	App           string         `json:"app"`
	Archive       string         `json:"archive"`
	BindingID     string         `json:"binding_id"`
	SeedID        string         `json:"seed_id"`
	Profile       string         `json:"profile"`
	NativeSchema  int            `json:"native_schema"`
	NativeThrough string         `json:"native_through"`
	Scope         SlackSeedScope `json:"scope"`
	Tables        []SeedTable    `json:"tables"`
}

type SlackSeedChunk struct {
	Contract       string   `json:"contract"`
	App            string   `json:"app"`
	Archive        string   `json:"archive"`
	BindingID      string   `json:"binding_id"`
	SeedID         string   `json:"seed_id"`
	Index          int      `json:"index"`
	ExpectedCursor string   `json:"expected_cursor"`
	Changes        []Change `json:"changes"`
}

type SlackSeedComplete struct {
	Contract       string `json:"contract"`
	App            string `json:"app"`
	Archive        string `json:"archive"`
	BindingID      string `json:"binding_id"`
	SeedID         string `json:"seed_id"`
	ManifestSHA256 string `json:"manifest_sha256"`
	ExpectedCursor string `json:"expected_cursor"`
}

type SlackSeedPlan struct {
	manifest SlackSeedManifest
	seedBinding
}

var slackSeedTables = [...]string{"workspaces", "channels", "users", "messages", "message_files", "message_mentions"}

// Manifest returns caller-owned metadata; changing it cannot change this plan.
func (p *SlackSeedPlan) Manifest() SlackSeedManifest {
	m := p.manifest
	m.Scope.ChannelIDs = slices.Clone(m.Scope.ChannelIDs)
	m.Tables = cloneSeedTables(m.Tables)
	return m
}

func (p *SlackSeedPlan) ManifestSHA256() string { return p.digest }

// EncodeSlackSeedManifest sorts scope channels in its own copy. Table/chunk/row
// order is preserved. Persist these bytes; hashes never use a JSON re-encoding.
func EncodeSlackSeedManifest(m SlackSeedManifest) ([]byte, error) {
	m.Scope.ChannelIDs = slices.Clone(m.Scope.ChannelIDs)
	slices.Sort(m.Scope.ChannelIDs)
	if _, err := validateSlackSeedManifest(m); err != nil {
		return nil, err
	}
	return encodeSeed(m)
}

func EncodeSlackSeedChunk(chunk SlackSeedChunk) ([]byte, error) {
	if err := slackProtocol.validateChunk(seedChunk(chunk)); err != nil {
		return nil, err
	}
	return encodeSeed(chunk)
}

func EncodeSlackSeedComplete(complete SlackSeedComplete) ([]byte, error) {
	if err := slackProtocol.validateComplete(seedComplete(complete)); err != nil {
		return nil, err
	}
	return encodeSeed(complete)
}

var slackProtocol = seedProtocol{
	name: "Slack", app: "slacrawl", contract: SlackSeedContract,
	tables: slackSeedTables[:],
}

func validateSlackSeedManifest(m SlackSeedManifest) ([]seedDescriptor, error) {
	if err := slackProtocol.validateIdentity(m.Contract, m.App, m.Archive, m.BindingID, m.SeedID); err != nil {
		return nil, err
	}
	if m.Profile != "slacrawl-private-archive-v1" || m.NativeSchema != 9 {
		return nil, errors.New("unsupported Slack seed profile/schema")
	}
	anchor := strings.Split(m.NativeThrough, ":")
	if len(anchor) != 4 || anchor[0] != "slacrawl-native-v1" || !seedHex(anchor[1], 16) || !seedHex(anchor[3], 16) {
		return nil, errors.New("invalid Slack seed native anchor")
	}
	sequence, err := strconv.ParseInt(anchor[2], 10, 64)
	if err != nil || sequence < 0 || strconv.FormatInt(sequence, 10) != anchor[2] {
		return nil, errors.New("seed native sequence must be a nonnegative canonical int64")
	}
	if !changeMetadata(m.Scope.WorkspaceID, maxChangeIDBytes, false) || len(m.Scope.ChannelIDs) == 0 {
		return nil, errors.New("seed workspace and nonempty channel scope are required")
	}
	seen := make(map[string]bool, len(m.Scope.ChannelIDs))
	for _, channel := range m.Scope.ChannelIDs {
		if !changeMetadata(channel, maxChangeIDBytes, false) || seen[channel] {
			return nil, errors.New("seed channels must be valid unique identifiers")
		}
		seen[channel] = true
	}
	descriptors, err := validateSeedTables(m.Tables, slackSeedTables[:])
	if err != nil {
		return nil, err
	}
	if !m.Scope.IncludeWorkspaceUsers && m.Tables[2].Rows != "0" {
		return nil, errors.New("seed users require explicit scope opt-in")
	}
	return descriptors, nil
}

func (p *SlackSeedPlan) binding() *seedBinding {
	if p == nil {
		return nil
	}
	return &p.seedBinding
}

func (p *SlackSeedPlan) ValidateChunk(body []byte) (SlackSeedChunk, error) {
	chunk, err := slackProtocol.checkChunk(p.binding(), body)
	return SlackSeedChunk(chunk), err
}

func (p *SlackSeedPlan) ValidateComplete(body []byte) (SlackSeedComplete, error) {
	complete, err := slackProtocol.checkComplete(p.binding(), body)
	return SlackSeedComplete(complete), err
}

func (c *Client) BeginSlackSeed(ctx context.Context, archive string, p *SlackSeedPlan, body []byte) (SeedReceipt, error) {
	return slackProtocol.beginSeed(ctx, c, archive, p.binding(), body)
}

func (c *Client) ApplySlackSeedChunk(ctx context.Context, archive string, p *SlackSeedPlan, body []byte) (SeedReceipt, error) {
	return slackProtocol.applySeedChunk(ctx, c, archive, p.binding(), body)
}

func (c *Client) CompleteSlackSeed(ctx context.Context, archive string, p *SlackSeedPlan, body []byte) (SeedReceipt, error) {
	return slackProtocol.completeSeed(ctx, c, archive, p.binding(), body)
}
