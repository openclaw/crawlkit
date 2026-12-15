package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Keep wire fields single-valued, including when the first value was null.
type responseField[T any] struct {
	value T
	seen  bool
}

func (f *responseField[T]) UnmarshalJSON(data []byte) error {
	if f.seen {
		return errors.New("embedding response contains a repeated field")
	}
	f.seen = true
	return json.Unmarshal(data, &f.value)
}

// embeddingArray contains only JSON numbers or arrays of numbers. Reject null
// before encoding/json can retain an old coordinate or synthesize a zero.
type embeddingArray[T any] []T

func (values *embeddingArray[T]) UnmarshalJSON(data []byte) error {
	if bytes.Contains(data, []byte("null")) {
		return errors.New("embedding response contains a null coordinate or vector")
	}
	return json.Unmarshal(data, (*[]T)(values))
}

// A decoder can consume the last complete JSON value before reporting the
// error returned with its bytes. Replay that error on the next read.
type responseReader struct {
	body io.Reader
	err  error
}

func (r *responseReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.body.Read(p)
	r.err = err
	return n, err
}

func postJSON(ctx context.Context, client *http.Client, endpoint, apiKey, userAgent string, payload any, target any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal embedding request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build embedding request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("embedding request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &HTTPError{StatusCode: resp.StatusCode, Body: string(msg), Header: resp.Header.Clone()}
	}
	reader := &responseReader{body: resp.Body}
	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode embedding response: %w", err)
	}
	trailer := io.MultiReader(decoder.Buffered(), reader)
	var buf [4096]byte
	for {
		n, err := trailer.Read(buf[:])
		if len(bytes.Trim(buf[:n], " \t\r\n")) != 0 {
			return errors.New("embedding response contains trailing data")
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read embedding response trailer: %w", err)
		}
	}
}
