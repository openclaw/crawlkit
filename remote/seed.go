package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

const MaxSeedChunks = 8192

type SeedTable struct {
	Name   string          `json:"name"`
	Rows   string          `json:"rows"`
	SHA256 string          `json:"sha256"`
	Chunks []SeedChunkInfo `json:"chunks"`
}

type SeedChunkInfo struct {
	Rows   int    `json:"rows"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// SeedReceipt shares the exact-byte receipt contract. Only a receiver-qualified
// completion receipt can establish a baseline; begin/chunk receipts cannot.
type SeedReceipt = ChangeReceipt

type seedChunk GitHubSeedChunk
type seedComplete GitHubSeedComplete

type seedDescriptor struct {
	table string
	SeedChunkInfo
}

func seedBatchID(seedID, suffix string) string { return "seed1:" + seedID + ":" + suffix }
func seedPreviousCursor(seedID string, index int) string {
	if index == 0 {
		return seedBatchID(seedID, "begin")
	}
	return seedBatchID(seedID, strconv.Itoa(index-1))
}

func encodeSeed(value any) ([]byte, error) {
	body, err := json.Marshal(value)
	if err == nil && len(body) > MaxChangeBytes {
		err = errors.New("seed body exceeds 4 MiB")
	}
	if err != nil {
		return nil, err
	}
	return body, nil
}

func seedHex(value string, bytes int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == bytes && strings.ToLower(value) == value
}

func validateSeedTables(tables []SeedTable, names []string) ([]seedDescriptor, error) {
	if len(tables) != len(names) {
		return nil, errors.New("seed requires all ordered tables, including empty tables")
	}
	var descriptors []seedDescriptor
	for i, table := range tables {
		if table.Name != names[i] || table.Chunks == nil || len(table.Chunks) > MaxSeedChunks-len(descriptors) {
			return nil, errors.New("invalid seed table order/chunks")
		}
		var rows int64
		hash := sha256.New()
		for _, chunk := range table.Chunks {
			if chunk.Rows < 1 || chunk.Rows > MaxChanges || chunk.Bytes < 1 || chunk.Bytes > MaxChangeBytes || !seedHex(chunk.SHA256, sha256.Size) {
				return nil, errors.New("invalid seed chunk rows/bytes/hash")
			}
			rows += int64(chunk.Rows)
			digest, _ := hex.DecodeString(chunk.SHA256)
			_, _ = hash.Write(digest)
			descriptors = append(descriptors, seedDescriptor{table.Name, chunk})
		}
		if table.Rows != strconv.FormatInt(rows, 10) || table.SHA256 != hex.EncodeToString(hash.Sum(nil)) {
			return nil, errors.New("seed table row count or ordered digest hash mismatch")
		}
	}
	return descriptors, nil
}

func validateSeedRows(index int, cursor, seedID string, changes []Change, tables []string) error {
	if index < 0 || index >= MaxSeedChunks || cursor != seedPreviousCursor(seedID, index) {
		return errors.New("invalid seed chunk index/expected cursor")
	}
	if len(changes) == 0 {
		return errors.New("seed chunks must contain rows")
	}
	if err := validateChanges(changes); err != nil {
		return err
	}
	for _, change := range changes {
		if change.Operation != "upsert" || !slices.Contains(tables, change.Table) || change.Table != changes[0].Table {
			return errors.New("seed chunks require upserts from one supported table")
		}
	}
	return nil
}

func seedDigest(body []byte) string {
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func cloneSeedTables(tables []SeedTable) []SeedTable {
	tables = slices.Clone(tables)
	for i := range tables {
		tables[i].Chunks = slices.Clone(tables[i].Chunks)
	}
	return tables
}

type seedProtocol struct {
	name, app, contract string
	tables              []string
}

func (s seedProtocol) validateIdentity(contract, app, archive, binding, seedID string) error {
	if contract != s.contract || app != s.app {
		return errors.New("unsupported " + s.name + " seed contract/app")
	}
	if !changeMetadata(archive, maxChangeIDBytes, false) || !changeMetadata(binding, maxChangeIDBytes, false) || !seedHex(seedID, 16) {
		return errors.New("invalid " + s.name + " seed archive/binding/ID")
	}
	return nil
}

func (s seedProtocol) validateChunk(c seedChunk) error {
	if err := s.validateIdentity(c.Contract, c.App, c.Archive, c.BindingID, c.SeedID); err != nil {
		return err
	}
	return validateSeedRows(c.Index, c.ExpectedCursor, c.SeedID, c.Changes, s.tables)
}

func (s seedProtocol) validateComplete(c seedComplete) error {
	if err := s.validateIdentity(c.Contract, c.App, c.Archive, c.BindingID, c.SeedID); err != nil {
		return err
	}
	if !seedHex(c.ManifestSHA256, sha256.Size) || !changeMetadata(c.ExpectedCursor, maxChangeCursorBytes, false) {
		return errors.New("invalid seed completion manifest hash/cursor")
	}
	return nil
}

type seedBinding struct {
	archive, bindingID, seedID string
	digest                     string
	chunks                     []seedDescriptor
}

func (s seedProtocol) checkChunk(p *seedBinding, body []byte) (seedChunk, error) {
	c, err := s.decodeChunk(body)
	if err != nil {
		return seedChunk{}, err
	}
	if p == nil || c.Archive != p.archive || c.BindingID != p.bindingID || c.SeedID != p.seedID || c.Index >= len(p.chunks) {
		return seedChunk{}, errors.New("seed chunk does not match manifest identity/index")
	}
	d := p.chunks[c.Index]
	if len(c.Changes) != d.Rows || len(body) != d.Bytes || seedDigest(body) != d.SHA256 || c.Changes[0].Table != d.table {
		return seedChunk{}, errors.New("seed chunk does not match manifest table/count/bytes/hash")
	}
	return c, nil
}

func (s seedProtocol) checkComplete(p *seedBinding, body []byte) (seedComplete, error) {
	c, err := s.decodeComplete(body)
	if err != nil {
		return seedComplete{}, err
	}
	if p == nil || c.Archive != p.archive || c.BindingID != p.bindingID || c.SeedID != p.seedID || c.ManifestSHA256 != p.digest || c.ExpectedCursor != seedPreviousCursor(p.seedID, len(p.chunks)) {
		return seedComplete{}, errors.New("seed completion does not match manifest/hash/final cursor")
	}
	return c, nil
}

func (p *seedBinding) matches(archive string) bool {
	return p != nil && p.digest != "" && p.archive == strings.TrimSpace(archive)
}

func (s seedProtocol) beginSeed(ctx context.Context, c *Client, archive string, p *seedBinding, body []byte) (SeedReceipt, error) {
	if !p.matches(archive) || seedDigest(body) != p.digest {
		return SeedReceipt{}, errors.New("seed manifest bytes/route do not match plan")
	}
	return c.sendChangeRequest(ctx, archivePath(s.app, archive, "seeds"), body, s.app, p.archive, p.bindingID, seedBatchID(p.seedID, "begin"))
}

func (s seedProtocol) applySeedChunk(ctx context.Context, c *Client, archive string, p *seedBinding, body []byte) (SeedReceipt, error) {
	if !p.matches(archive) {
		return SeedReceipt{}, errors.New("seed route does not match plan")
	}
	chunk, err := s.checkChunk(p, body)
	if err != nil {
		return SeedReceipt{}, err
	}
	index := strconv.Itoa(chunk.Index)
	return c.sendChangeRequest(ctx, archivePath(chunk.App, archive, "seeds/"+chunk.SeedID+"/chunks/"+index), body, chunk.App, chunk.Archive, chunk.BindingID, seedBatchID(chunk.SeedID, index))
}

func (s seedProtocol) completeSeed(ctx context.Context, c *Client, archive string, p *seedBinding, body []byte) (SeedReceipt, error) {
	if !p.matches(archive) {
		return SeedReceipt{}, errors.New("seed route does not match plan")
	}
	complete, err := s.checkComplete(p, body)
	if err != nil {
		return SeedReceipt{}, err
	}
	return c.sendChangeRequest(ctx, archivePath(complete.App, archive, "seeds/"+complete.SeedID+"/complete"), body, complete.App, complete.Archive, complete.BindingID, seedBatchID(complete.SeedID, "complete"))
}
