package vector

import (
	"errors"
	"math"
	"slices"
	"testing"
)

// The score a float32 index gives a hit is the dot product of the
// Normalize'd query and vector.
func TestNormalizeGivesTheIndexScore(t *testing.T) {
	const dim = 24
	vecs, qs := dataset(47, 600, 20, dim, true)
	for name, ix := range map[string]Index{
		"exact":      mustExact(t, Options{Dim: dim}),
		"hnsw-scan":  mustHNSW(t, Options{Dim: dim}),
		"hnsw-graph": mustHNSW(t, Options{Dim: dim, ExactBelow: -1, Seed: 3}),
	} {
		t.Run(name, func(t *testing.T) {
			fill(t, ix, vecs)
			byID := make(map[string][]float32, len(vecs))
			for i, v := range vecs {
				byID[id(i)] = v
			}
			q := make([]float32, dim)
			v := make([]float32, dim)
			for _, query := range qs {
				hits, err := ix.Search(query, 10, nil)
				if err != nil || len(hits) != 10 {
					t.Fatalf("search: %d hits, %v", len(hits), err)
				}
				if err := Normalize(q, query); err != nil {
					t.Fatal(err)
				}
				for _, hit := range hits {
					if err := Normalize(v, byID[hit.ID]); err != nil {
						t.Fatal(err)
					}
					if got := dot(q, v); got != hit.Score {
						t.Errorf("%s: dot %v, index score %v", hit.ID, got, hit.Score)
					}
					var sum float64
					for i := range q {
						sum += float64(q[i]) * float64(v[i])
					}
					if math.Abs(sum-float64(hit.Score)) > 1e-5 {
						t.Errorf("%s: plain dot %v, index score %v", hit.ID, sum, hit.Score)
					}
				}
			}
		})
	}
}

func TestNormalize(t *testing.T) {
	v := []float32{3, 0, 4}
	if err := Normalize(v, v); err != nil || !near(v[0], 0.6) || v[1] != 0 || !near(v[2], 0.8) {
		t.Errorf("in place: %v, %v", v, err)
	}
	src := []float32{0, 2, 0}
	dst := []float32{9, 9, 9}
	if err := Normalize(dst, src); err != nil || !slices.Equal(dst, []float32{0, 1, 0}) || src[1] != 2 {
		t.Errorf("into dst: %v from %v, %v", dst, src, err)
	}
	for name, c := range map[string]struct {
		dst, src []float32
		want     error
	}{
		"short dst": {make([]float32, 2), []float32{1, 2, 3}, ErrDim},
		"long dst":  {make([]float32, 4), []float32{1, 2, 3}, ErrDim},
		"zero":      {make([]float32, 3), []float32{0, 0, 0}, ErrVector},
		"empty":     {nil, nil, ErrVector},
		"nan":       {make([]float32, 2), []float32{1, float32(math.NaN())}, ErrVector},
		"inf":       {make([]float32, 2), []float32{1, float32(math.Inf(-1))}, ErrVector},
	} {
		before := slices.Clone(c.dst)
		if err := Normalize(c.dst, c.src); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if !slices.Equal(c.dst, before) {
			t.Errorf("%s: dst written on an error: %v", name, c.dst)
		}
	}
}
