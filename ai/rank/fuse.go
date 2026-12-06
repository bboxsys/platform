// Package rank combines and reorders search results. Fuse merges ranked
// lists by reciprocal rank (RRF), which needs nothing but the order of
// each list, so keyword and vector rankings with incomparable scores
// combine without tuning. A Reranker asks a cross-encoder model to score
// each document against the query; Client is one over HTTP, built from an
// ai_rerank credential, in the Cohere and Jina request shape that
// LiteLLM's /rerank, llama.cpp's server and vLLM accept.
//
// The package knows ids, texts and positions only. It never knows what a
// document stands for, and it never fails a search on its own: a caller
// that reranks keeps its fused order when the reranker errs.
package rank

import "sort"

// DefaultK is the reciprocal-rank constant: an item at rank r in a list
// adds weight/(K+r) to its score. 60 is the value of the original paper
// and of most search engines; a smaller K favours the top of each list.
const DefaultK = 60

// FuseOptions configure Fuse.
type FuseOptions struct {
	// K is the rank constant; zero or less means DefaultK.
	K float64
	// Weights scales each list's contribution, by list position. A list
	// without a weight (Weights nil or shorter than the lists) has weight
	// 1; a weight of 0 makes the list count for nothing.
	Weights []float64
}

// Scored is one fused item.
type Scored struct {
	ID string
	// Score is the sum of weight/(K+rank) over the lists that hold ID. It
	// orders items and means nothing on its own.
	Score float64
}

// Fuse merges ranked lists of ids, best first in each, into one ranking
// by reciprocal rank. Within a list an id counts once, at its first
// position, and ranks count distinct ids from 1, so a repeated id does not
// push the ones after it down. Items are ordered by score, highest first,
// then by id, so equal scores always come out in the same order. Empty
// ids are skipped. The result holds every id of every list.
func Fuse(lists [][]string, o FuseOptions) []Scored {
	k := o.K
	if k <= 0 {
		k = DefaultK
	}
	scores := map[string]float64{}
	for l, list := range lists {
		w := 1.0
		if l < len(o.Weights) {
			w = o.Weights[l]
		}
		seen := make(map[string]bool, len(list))
		rank := 0
		for _, id := range list {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			rank++
			scores[id] += w / (k + float64(rank))
		}
	}
	out := make([]Scored, 0, len(scores))
	for id, s := range scores {
		out = append(out, Scored{ID: id, Score: s})
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Score != out[b].Score {
			return out[a].Score > out[b].Score
		}
		return out[a].ID < out[b].ID
	})
	return out
}
