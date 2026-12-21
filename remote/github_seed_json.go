package remote

// DecodeGitHubSeedManifest validates the exact body once. The resulting plan
// owns its metadata and hashes; it does not retain or mutate the caller's bytes.
func DecodeGitHubSeedManifest(body []byte) (*GitHubSeedPlan, error) {
	var m GitHubSeedManifest
	fields, err := decodeSeedObject(body, "contract app archive binding_id seed_id profile native_schema native_through repository repository_id scope_sha256 native_sha256 tables", &m)
	if err != nil {
		return nil, err
	}
	if err := validateSeedTablesJSON(fields["tables"]); err != nil {
		return nil, err
	}
	chunks, err := validateGitHubSeedManifest(m)
	if err != nil {
		return nil, err
	}
	return &GitHubSeedPlan{manifest: m, seedBinding: seedBinding{
		archive: m.Archive, bindingID: m.BindingID, seedID: m.SeedID,
		digest: seedDigest(body), chunks: chunks,
	}}, nil
}

func DecodeGitHubSeedChunk(body []byte) (GitHubSeedChunk, error) {
	chunk, err := githubProtocol.decodeChunk(body)
	return GitHubSeedChunk(chunk), err
}

func DecodeGitHubSeedComplete(body []byte) (GitHubSeedComplete, error) {
	complete, err := githubProtocol.decodeComplete(body)
	return GitHubSeedComplete(complete), err
}
