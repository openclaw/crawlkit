package vector

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
)

const DefaultRRFK = 60.0

type SearchBackend = string

const (
	BackendExact    SearchBackend = "exact"
	BackendTurboVec SearchBackend = "turbovec"
)

type Scored[T any] struct {
	Item  T
	Score float64
}

type RRFEntry[T any] struct {
	Item  T
	Score float64
}

func EncodeFloat32(values []float32) ([]byte, error) {
	blob := make([]byte, len(values)*4)
	for i, value := range values {
		binary.LittleEndian.PutUint32(blob[i*4:], math.Float32bits(value))
	}
	return blob, nil
}

func DecodeFloat32(blob []byte) ([]float32, error) {
	if len(blob)%4 != 0 {
		return nil, fmt.Errorf("float32 vector blob length %d is not a multiple of 4", len(blob))
	}
	out := make([]float32, len(blob)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
	}
	return out, nil
}

func ValidateDimensions(values []float32, dimensions int) error {
	if dimensions <= 0 {
		return errors.New("dimensions must be positive")
	}
	if len(values) != dimensions {
		return fmt.Errorf("dimensions mismatch: got %d want %d", len(values), dimensions)
	}
	return nil
}

func Norm(values []float32) float64 {
	return math.Sqrt(normSquared(values))
}

func CosineSimilarity(query []float32, queryNorm float64, candidate []float32) (float64, error) {
	if len(candidate) != len(query) {
		return 0, fmt.Errorf("dimensions mismatch: got %d want %d", len(candidate), len(query))
	}
	if queryNorm == 0 {
		return 0, errors.New("query vector is zero")
	}
	dot, sum := dotNorm(query, queryNorm, candidate)
	candidateNorm := math.Sqrt(sum)
	if candidateNorm == 0 {
		return 0, errors.New("candidate vector is zero")
	}
	score := dot / (queryNorm * candidateNorm)
	if math.IsNaN(score) || math.IsInf(score, 0) {
		return score, nil
	}
	// Independently rounded norms can place exactly parallel vectors inside
	// the unit endpoints. Preserve an explicitly supplied nonstandard norm.
	if score != 0 && score > -1 && score < 1 && parallel(query, candidate) && queryNorm == Norm(query) {
		return math.Copysign(1, score), nil
	}
	return max(-1, min(1, score)), nil
}

func parallel(query, candidate []float32) bool {
	var pivotQ, pivotC float64
	for i, value := range query {
		q, c := float64(value), float64(candidate[i])
		if pivotQ == 0 {
			if q == 0 && c == 0 {
				continue
			}
			if q == 0 || c == 0 {
				return false
			}
			pivotQ, pivotC = q, c
			continue
		}
		// A product of two finite binary32 coordinates is exact in binary64.
		if q*pivotC != c*pivotQ {
			return false
		}
	}
	return pivotQ != 0
}

func TopK[T any](items []Scored[T], limit int, tieLess func(left, right T) bool) []Scored[T] {
	if limit <= 0 || len(items) == 0 {
		return nil
	}
	sorted := append([]Scored[T](nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if order := cmp.Compare(sorted[i].Score, sorted[j].Score); order != 0 {
			return order > 0
		}
		if tieLess == nil {
			return false
		}
		return tieLess(sorted[i].Item, sorted[j].Item)
	})
	if len(sorted) > limit {
		sorted = sorted[:limit]
	}
	return sorted
}

func ReciprocalRankFusion[T any](rankings [][]T, ids []func(T) string, weights []float64, k float64) []RRFEntry[T] {
	if k <= 0 {
		k = DefaultRRFK
	}
	type accumulated struct {
		entry RRFEntry[T]
		order int
	}
	entries := map[string]*accumulated{}
	for rankingIndex, ranking := range rankings {
		weight := 1.0
		if rankingIndex < len(weights) && weights[rankingIndex] != 0 {
			weight = weights[rankingIndex]
		}
		var idFn func(T) string
		if rankingIndex < len(ids) {
			idFn = ids[rankingIndex]
		}
		for index, item := range ranking {
			if idFn == nil {
				continue
			}
			id := idFn(item)
			if id == "" {
				continue
			}
			acc := entries[id]
			if acc == nil {
				acc = &accumulated{entry: RRFEntry[T]{Item: item}, order: len(entries)}
				entries[id] = acc
			}
			acc.entry.Score += weight / (k + float64(index+1))
		}
	}
	out := make([]accumulated, 0, len(entries))
	for _, acc := range entries {
		out = append(out, *acc)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if order := cmp.Compare(out[i].entry.Score, out[j].entry.Score); order != 0 {
			return order > 0
		}
		return out[i].order < out[j].order
	})
	results := make([]RRFEntry[T], 0, len(out))
	for _, acc := range out {
		results = append(results, acc.entry)
	}
	return results
}
