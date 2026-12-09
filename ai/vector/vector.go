// Package vector is nearest-neighbour search over vectors held in memory:
// an exact scan (Exact) and a Hierarchical Navigable Small World graph
// (HNSW), behind one Index interface, with snapshots and optional int8
// quantization.
//
// The package is generic. A vector has a string id and nothing else; the
// caller keeps its own map from id to what the vector stands for, keeps
// one index per partition it cares about, and narrows a search with a
// filter. Similarity is cosine: vectors are normalized on insert, so the
// score of a hit is the dot product, between -1 and 1.
//
// The dimension is fixed per index. HNSW searches by exact scan until it
// holds ExactBelow vectors, builds its graph then, and drops it again when
// it falls under half of that. Exact is the yardstick its recall is
// measured against.
package vector

import (
	"errors"
	"fmt"
	"io"
	"math"
)

// Index is a set of vectors keyed by id.
//
// Every method is safe for concurrent use. Searches run in parallel with
// each other; a write waits for running searches only while it applies
// its change, not while it computes it.
type Index interface {
	// Add stores vec under id, replacing the vector id had. vec must have
	// the index's dimension and a nonzero, finite length; it is copied and
	// normalized.
	Add(id string, vec []float32) error
	// AddBatch adds many vectors, all or none. ids and vecs pair up by
	// position; a later duplicate id wins. It is the fast way to load an
	// index.
	AddBatch(ids []string, vecs [][]float32) error
	// Remove deletes id and reports whether it was present. In an HNSW
	// graph the vector stays as a tombstone until the next rebuild.
	Remove(id string) bool
	// Search returns up to k ids nearest to query, best first, with their
	// cosine similarity. filter, when not nil, is asked about candidate
	// ids and a false answer keeps an id out of the result. It runs under
	// the index's read lock, so it must be fast and must not call the
	// index.
	Search(query []float32, k int, filter func(id string) bool) ([]Hit, error)
	// Len is the number of live vectors.
	Len() int
	// Dim is the dimension of every vector in the index.
	Dim() int
	// Stats describes the index: its kind, size, parameters and memory.
	Stats() Stats
	// Save writes a snapshot of the index with seq, the caller's sequence
	// number for the changes it covers. Load reads it back.
	Save(w io.Writer, seq uint64) error
}

// Hit is one search result.
type Hit struct {
	ID    string
	Score float32 // cosine similarity
}

// Stats describes an index.
type Stats struct {
	Kind            string // "exact" or "hnsw"
	Dim             int
	Len             int   // live vectors
	Tombstones      int   // removed or replaced vectors still in the graph
	Graph           bool  // HNSW: the graph is built (false below ExactBelow)
	Levels          int   // HNSW: layers in the graph
	Rebuilds        int   // HNSW: graph builds since the index was made or loaded
	Int8            bool  // vectors are stored quantized
	Bytes           int64 // estimate of the memory the index holds
	M               int
	EfConstruction  int
	EfSearch        int
	ExactBelow      int
	RebuildFraction float64
}

// Options configure an index. Zero values take the defaults below.
type Options struct {
	// Dim is the dimension of every vector. Required.
	Dim int
	// M is the number of links a node keeps per layer above the bottom
	// one; the bottom layer keeps 2*M. Default 16.
	M int
	// EfConstruction is the width of the search that links a new node.
	// Default 200.
	EfConstruction int
	// EfSearch is the width of a query's search in the bottom layer; it
	// is raised to k when k is larger. Default 100.
	EfSearch int
	// RebuildFraction is the share of tombstones in the graph at which it
	// is built again from the live vectors. Default 0.2; negative never
	// rebuilds on its own.
	RebuildFraction float64
	// ExactBelow is the number of live vectors under which HNSW searches
	// by exact scan without a graph: the graph is built when the index
	// reaches it and dropped when it falls under half of it. Default
	// 5000; negative always keeps a graph.
	ExactBelow int
	// Int8 stores each vector as int8 with one float32 scale, a quarter
	// of the memory, at some cost in recall. Off by default.
	Int8 bool
	// Seed makes the levels a graph draws for its nodes, and so the
	// graph, the same from run to run for the same writes; graphs are then
	// built on one goroutine. Zero draws a random seed and builds on all
	// cores. For tests.
	Seed uint64
}

// Defaults for Options.
const (
	DefaultM               = 16
	DefaultEfConstruction  = 200
	DefaultEfSearch        = 100
	DefaultRebuildFraction = 0.2
	DefaultExactBelow      = 5000
)

// MaxDim is the largest dimension an index accepts.
const MaxDim = 1 << 16

var (
	// ErrDim is returned for a vector or query of the wrong dimension.
	ErrDim = errors.New("vector: wrong dimension")
	// ErrVector is returned for a vector that cannot be normalized: zero
	// length, NaN or infinite components.
	ErrVector = errors.New("vector: vector has zero length or a component that is not finite")
	// ErrSnapshot is returned by Load for a file that is not a snapshot,
	// is damaged, or was built with other parameters. The caller rebuilds
	// the index from its own records.
	ErrSnapshot = errors.New("vector: unusable snapshot")
)

func (o Options) withDefaults() (Options, error) {
	if o.Dim <= 0 || o.Dim > MaxDim {
		return o, fmt.Errorf("vector: dimension %d out of range 1..%d", o.Dim, MaxDim)
	}
	if o.M == 0 {
		o.M = DefaultM
	}
	if o.M < 2 || o.M > 127 {
		return o, fmt.Errorf("vector: m %d out of range 2..127", o.M)
	}
	if o.EfConstruction == 0 {
		o.EfConstruction = DefaultEfConstruction
	}
	if o.EfConstruction < o.M {
		o.EfConstruction = o.M
	}
	if o.EfSearch <= 0 {
		o.EfSearch = DefaultEfSearch
	}
	if o.RebuildFraction == 0 {
		o.RebuildFraction = DefaultRebuildFraction
	}
	if o.ExactBelow == 0 {
		o.ExactBelow = DefaultExactBelow
	}
	return o, nil
}

// Normalize writes src at unit length into dst, as an index does with a
// vector it is given: the same arithmetic, so the dot product of two
// Normalize'd vectors is the score a float32 index gives the pair. It is
// for a caller that holds the vectors elsewhere and orders candidates
// exactly, a rescoring pass after an int8 search. dst may be src. A dst
// of another length than src is refused with ErrDim, a src of zero
// length or with a component that is not finite with ErrVector; dst is
// left as it was then.
func Normalize(dst, src []float32) error {
	if len(dst) != len(src) {
		return fmt.Errorf("%w: %d into %d", ErrDim, len(src), len(dst))
	}
	return normalizeInto(dst, src, len(src))
}

// normalized returns a unit-length copy of v.
func normalized(v []float32, dim int) ([]float32, error) {
	out := make([]float32, dim)
	if err := normalizeInto(out, v, dim); err != nil {
		return nil, err
	}
	return out, nil
}

// normalizeInto writes v at unit length into dst, which may be v itself.
// On an error dst is left as it was.
func normalizeInto(dst, v []float32, dim int) error {
	if len(v) != dim {
		return fmt.Errorf("%w: %d, index has %d", ErrDim, len(v), dim)
	}
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return ErrVector
	}
	inv := 1 / math.Sqrt(sum)
	for i, x := range v {
		dst[i] = float32(float64(x) * inv)
	}
	return nil
}

func normalizeBatch(ids []string, vecs [][]float32, dim int) ([][]float32, error) {
	if len(ids) != len(vecs) {
		return nil, fmt.Errorf("vector: %d ids for %d vectors", len(ids), len(vecs))
	}
	out := make([][]float32, len(vecs))
	for i, v := range vecs {
		n, err := normalized(v, dim)
		if err != nil {
			return nil, fmt.Errorf("vector %q: %w", ids[i], err)
		}
		out[i] = n
	}
	return out, nil
}
