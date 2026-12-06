package vector

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
)

// dataset makes n vectors of dim and nq queries. Random vectors are
// Gaussian; clustered ones are a Gaussian around one of 1000 centres whose
// length equals the noise's, so neighbours share a cluster without being
// near copies, which is closer to text embeddings than either extreme.
func dataset(seed uint64, n, nq, dim int, clustered bool) (vecs, queries [][]float32) {
	r := rand.New(rand.NewPCG(seed, 7))
	var centres [][]float32
	if clustered {
		centres = make([][]float32, 1000)
		for i := range centres {
			c := make([]float32, dim)
			for j := range c {
				c[j] = float32(r.NormFloat64())
			}
			centres[i] = c
		}
	}
	gen := func() []float32 {
		v := make([]float32, dim)
		var c []float32
		if clustered {
			c = centres[r.IntN(len(centres))]
		}
		for j := range v {
			v[j] = float32(r.NormFloat64())
			if c != nil {
				v[j] += c[j]
			}
		}
		return v
	}
	vecs = make([][]float32, n)
	for i := range vecs {
		vecs[i] = gen()
	}
	queries = make([][]float32, nq)
	for i := range queries {
		queries[i] = gen()
	}
	return vecs, queries
}

func id(i int) string { return fmt.Sprintf("v%07d", i) }

func fill(t testing.TB, ix Index, vecs [][]float32) {
	t.Helper()
	for i, v := range vecs {
		if err := ix.Add(id(i), v); err != nil {
			t.Fatal(err)
		}
	}
}

// recallAt is the share of the exact top k that ix finds, over queries.
func recallAt(t testing.TB, ix, exact Index, queries [][]float32, k int, filter func(string) bool) float64 {
	t.Helper()
	found, total := 0, 0
	for _, q := range queries {
		want, err := exact.Search(q, k, filter)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ix.Search(q, k, filter)
		if err != nil {
			t.Fatal(err)
		}
		in := map[string]bool{}
		for _, h := range want {
			in[h.ID] = true
		}
		for _, h := range got {
			if in[h.ID] {
				found++
			}
		}
		total += len(want)
	}
	if total == 0 {
		return 1
	}
	return float64(found) / float64(total)
}

func mustHNSW(t testing.TB, o Options) *HNSW {
	t.Helper()
	h, err := NewHNSW(o)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func mustExact(t testing.TB, o Options) *Exact {
	t.Helper()
	e, err := NewExact(o)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-5 }
