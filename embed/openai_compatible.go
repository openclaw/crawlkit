package embed

import (
	"context"
	"fmt"
	"net/http"
)

type openAICompatibleProvider struct {
	client        *http.Client
	baseURL       string
	apiKey        string
	model         string
	maxInputChars int
	dimensions    int
	userAgent     string
}

type openAIEmbeddingRequest struct {
	Model      string   `json:"model"`
	Input      []string `json:"input"`
	Dimensions int      `json:"dimensions,omitempty"`
}

type openAIEmbeddingResponse struct {
	Model responseField[string]                `json:"model"`
	Data  responseField[[]openAIEmbeddingItem] `json:"data"`
}

type openAIEmbeddingItem struct {
	Index     responseField[*int]                    `json:"index"`
	Embedding responseField[embeddingArray[float64]] `json:"embedding"`
}

func newOpenAICompatibleProvider(settings providerSettings) Provider {
	return &openAICompatibleProvider{
		client:        settings.HTTPClient,
		baseURL:       settings.BaseURL,
		apiKey:        settings.APIKey,
		model:         settings.Model,
		maxInputChars: settings.MaxInputChars,
		dimensions:    settings.Dimensions,
		userAgent:     settings.UserAgent,
	}
}

func (p *openAICompatibleProvider) Embed(ctx context.Context, inputs []string) (EmbeddingBatch, error) {
	if len(inputs) == 0 {
		return EmbeddingBatch{Model: p.model}, nil
	}
	payload := openAIEmbeddingRequest{
		Model:      p.model,
		Input:      trimInputs(inputs, p.maxInputChars),
		Dimensions: p.dimensions,
	}
	var response openAIEmbeddingResponse
	if err := postJSON(ctx, p.client, p.baseURL+"/embeddings", p.apiKey, p.userAgent, payload, &response); err != nil {
		return EmbeddingBatch{}, err
	}
	items := response.Data.value
	if len(items) != len(inputs) {
		return EmbeddingBatch{}, fmt.Errorf("openai-compatible embedding response returned %d vectors for %d inputs", len(items), len(inputs))
	}
	vectors := make([][]float64, len(inputs))
	seen := make([]bool, len(inputs))
	for position, item := range items {
		index := position
		if item.Index.value != nil {
			index = *item.Index.value
		}
		if index < 0 || index >= len(inputs) {
			return EmbeddingBatch{}, fmt.Errorf("openai-compatible embedding response index %d out of range", index)
		}
		if seen[index] {
			return EmbeddingBatch{}, fmt.Errorf("openai-compatible embedding response duplicate index %d", index)
		}
		seen[index] = true
		vectors[index] = item.Embedding.value
	}
	dimensions, err := inferDimensions(vectors)
	if err != nil {
		return EmbeddingBatch{}, err
	}
	vectors32, err := convertVectors[float32](vectors)
	if err != nil {
		return EmbeddingBatch{}, err
	}
	model := response.Model.value
	if model == "" {
		model = p.model
	}
	return EmbeddingBatch{Model: model, Dimensions: dimensions, Vectors: vectors32, Vectors64: vectors}, nil
}
