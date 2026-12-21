package remote

import (
	"encoding/json"
	"errors"

	"github.com/openclaw/crawlkit/internal/jsontext"
)

func validateSeedTablesJSON(body []byte) error {
	var tables []json.RawMessage
	if err := json.Unmarshal(body, &tables); err != nil {
		return err
	}
	for _, raw := range tables {
		var table SeedTable
		fields, err := decodeChangeObject(raw, "name rows sha256 chunks", "", &table)
		if err != nil {
			return err
		}
		var chunks []json.RawMessage
		if err := json.Unmarshal(fields["chunks"], &chunks); err != nil {
			return err
		}
		for _, raw := range chunks {
			var chunk SeedChunkInfo
			if _, err := decodeChangeObject(raw, "rows bytes sha256", "", &chunk); err != nil {
				return err
			}
		}
	}
	return nil
}

func decodeSeedObject(body []byte, required string, target any) (map[string]json.RawMessage, error) {
	if len(body) > MaxChangeBytes {
		return nil, errors.New("seed body exceeds 4 MiB")
	}
	fields, err := decodeChangeObject(body, required, "", target)
	if err != nil {
		return nil, err
	}
	if err := jsontext.Validate(body); err != nil {
		return nil, err
	}
	return fields, nil
}

func (s seedProtocol) decodeChunk(body []byte) (seedChunk, error) {
	var c seedChunk
	fields, err := decodeSeedObject(body, "contract app archive binding_id seed_id index expected_cursor changes", &c)
	if err != nil {
		return seedChunk{}, err
	}
	if err := validateChangesJSON(fields["changes"]); err != nil {
		return seedChunk{}, err
	}
	if err := s.validateChunk(c); err != nil {
		return seedChunk{}, err
	}
	return c, nil
}

func (s seedProtocol) decodeComplete(body []byte) (seedComplete, error) {
	var c seedComplete
	if _, err := decodeSeedObject(body, "contract app archive binding_id seed_id manifest_sha256 expected_cursor", &c); err != nil {
		return seedComplete{}, err
	}
	if err := s.validateComplete(c); err != nil {
		return seedComplete{}, err
	}
	return c, nil
}
