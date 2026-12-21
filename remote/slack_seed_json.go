package remote

// DecodeSlackSeedManifest validates the exact body once. The resulting plan
// owns its metadata and hashes; it does not retain or mutate the caller's bytes.
func DecodeSlackSeedManifest(body []byte) (*SlackSeedPlan, error) {
	var m SlackSeedManifest
	fields, err := decodeSeedObject(body, "contract app archive binding_id seed_id profile native_schema native_through scope tables", &m)
	if err != nil {
		return nil, err
	}
	if _, err := decodeChangeObject(fields["scope"], "workspace_id channel_ids include_workspace_users", "", &m.Scope); err != nil {
		return nil, err
	}
	if err := validateSeedTablesJSON(fields["tables"]); err != nil {
		return nil, err
	}
	chunks, err := validateSlackSeedManifest(m)
	if err != nil {
		return nil, err
	}
	return &SlackSeedPlan{manifest: m, seedBinding: seedBinding{
		archive: m.Archive, bindingID: m.BindingID, seedID: m.SeedID,
		digest: seedDigest(body), chunks: chunks,
	}}, nil
}

func DecodeSlackSeedChunk(body []byte) (SlackSeedChunk, error) {
	chunk, err := slackProtocol.decodeChunk(body)
	return SlackSeedChunk(chunk), err
}

func DecodeSlackSeedComplete(body []byte) (SlackSeedComplete, error) {
	complete, err := slackProtocol.decodeComplete(body)
	return SlackSeedComplete(complete), err
}
