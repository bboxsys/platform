package bm25

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"sync"
	"testing"
)

// manyGroups is a random corpus over many groups, with whole groups
// emptied and refilled, so that group ids are freed and reused, the
// renumbering runs, and a term is held in far more groups than a search
// sees (the per-group lookup of view.lists and view.docFreq).
type manyGroups struct {
	rng    *rand.Rand
	words  []string
	ix     *Index
	recs   map[string]Record
	groups []string
}

func newManyGroups(seed int64, ngroups int) *manyGroups {
	c := &manyGroups{rng: rand.New(rand.NewSource(seed)), ix: New(Options{}), recs: map[string]Record{}}
	seen := map[string]bool{}
	for len(c.words) < 40 {
		b := make([]byte, 4+c.rng.Intn(5))
		for i := range b {
			b[i] = "abdeiklmnorst"[c.rng.Intn(13)]
		}
		if w := string(b); !seen[w] && stem(w) == w {
			seen[w] = true
			c.words = append(c.words, w)
		}
	}
	for i := range ngroups {
		c.groups = append(c.groups, fmt.Sprint("g", i))
	}
	return c
}

func (c *manyGroups) record(id, group string) Record {
	r := Record{ID: id, Group: group}
	for range 1 + c.rng.Intn(2) {
		w := make([]byte, 0, 64)
		for j := range 1 + c.rng.Intn(8) {
			if j > 0 {
				w = append(w, ' ')
			}
			w = append(w, c.words[min(c.rng.Intn(len(c.words)), c.rng.Intn(len(c.words)))]...)
		}
		r.Fields = append(r.Fields, Field{Text: string(w), Weight: float64(1 + c.rng.Intn(3))})
	}
	return r
}

func (c *manyGroups) add(t *testing.T, r Record) {
	t.Helper()
	if err := c.ix.Add(r); err != nil {
		t.Fatal(err)
	}
	c.recs[r.ID] = r
}

// dropGroup removes every record of a group, freeing its id.
func (c *manyGroups) dropGroup(g string) {
	for id, r := range c.recs {
		if r.Group == g {
			c.ix.Remove(id)
			delete(c.recs, id)
		}
	}
}

func (c *manyGroups) subset(t *testing.T, groups []string) *Index {
	t.Helper()
	ix := New(Options{})
	for _, r := range c.recs {
		if groups == nil || slices.Contains(groups, r.Group) {
			r.Group = ""
			if err := ix.Add(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	return ix
}

func (c *manyGroups) query() string {
	w := func() string { return c.words[c.rng.Intn(len(c.words))] }
	switch c.rng.Intn(5) {
	case 0:
		return `"` + w() + " " + w() + `"`
	case 1:
		return w() + " -" + w()
	case 2:
		b := []byte(w())
		b[c.rng.Intn(len(b))] = 'z'
		return string(b)
	case 3:
		return w() + " or " + w()
	}
	return w() + " " + w()
}

// TestManyGroupsRankAsTheirOwnIndex: 40 groups, groups emptied and
// refilled (ids reused), small visible sets (the lookup path), duplicated
// names in Groups.
func TestManyGroupsRankAsTheirOwnIndex(t *testing.T) {
	for seed := range int64(3) {
		c := newManyGroups(seed, 40)
		next := 0
		for round := range 6 {
			for range 3000 {
				id := fmt.Sprint("r", c.rng.Intn(1500))
				if c.rng.Intn(5) == 0 {
					c.ix.Remove(id)
					delete(c.recs, id)
					continue
				}
				c.add(t, c.record(id, c.groups[c.rng.Intn(len(c.groups))]))
			}
			// Empty some groups, then give their names to new ones and
			// refill a few with fresh names.
			for range 5 {
				c.dropGroup(c.groups[c.rng.Intn(len(c.groups))])
			}
			for range 3 {
				g := fmt.Sprint("new", next)
				next++
				c.groups[c.rng.Intn(len(c.groups))] = g
				for range 20 {
					c.add(t, c.record(fmt.Sprint("r", c.rng.Intn(1500)), g))
				}
			}
			sets := [][]string{
				{c.groups[0]},
				{c.groups[1], c.groups[1]},
				{c.groups[2], c.groups[3]},
				{c.groups[4], "missing", c.groups[4]},
				c.groups[:20],
				nil,
			}
			for _, groups := range sets {
				var uniq []string
				for _, g := range groups {
					if !slices.Contains(uniq, g) {
						uniq = append(uniq, g)
					}
				}
				if groups == nil {
					uniq = nil
				}
				own := c.subset(t, uniq)
				if got, want := c.ix.StatsOf(groups), own.Stats(); got != want {
					t.Fatalf("seed %d round %d StatsOf(%q) = %+v, own %+v", seed, round, groups, got, want)
				}
				for _, w := range c.words {
					if got, want := c.ix.DocFreqIn(w, groups), own.DocFreq(w); got != want {
						t.Fatalf("seed %d round %d DocFreqIn(%q,%q) = %d, own %d", seed, round, w, groups, got, want)
					}
				}
				for range 80 {
					text := c.query()
					q := c.ix.Parse(text)
					o := SearchOptions{Limit: []int{0, 3, 10}[c.rng.Intn(3)], Match: Match(c.rng.Intn(3)), ExpandBelow: []int{0, 5}[c.rng.Intn(2)]}
					want := own.Search(q, o)
					o.Groups = groups
					got := c.ix.Search(q, o)
					sameResult(t, fmt.Sprintf("seed %d round %d groups %q query %q", seed, round, groups, text), got, want)
				}
			}
		}
	}
}

// TestPoolAcrossIndexes: two indexes with very different group
// counts share the scratch pool while both are written to.
func TestPoolAcrossIndexes(t *testing.T) {
	big, small := New(Options{}), New(Options{})
	for i := range 2000 {
		big.Add(Record{ID: fmt.Sprint(i), Fields: []Field{{Text: fmt.Sprintf("shared word%d", i%7)}}, Group: fmt.Sprint("b", i%500)})
	}
	for i := range 50 {
		small.Add(Record{ID: fmt.Sprint(i), Fields: []Field{{Text: fmt.Sprintf("shared word%d", i%7)}}, Group: fmt.Sprint("s", i%2)})
	}
	wantSmall := ids(search(small, "shared", SearchOptions{Groups: []string{"s1"}}))
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := range 6 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if w%2 == 0 {
					search(big, `shared "shared word3"`, SearchOptions{Groups: []string{fmt.Sprint("b", w*37%500), "b499", "b1"}, ExpandBelow: 3})
				} else {
					r := search(small, "shared", SearchOptions{Groups: []string{"s1"}})
					for _, h := range r.Hits {
						var n int
						fmt.Sscan(h.ID, &n)
						if n%2 != 1 {
							t.Errorf("small index returned %s of the hidden group", h.ID)
							return
						}
					}
				}
			}
		})
	}
	for i := range 4000 {
		big.Add(Record{ID: fmt.Sprint(i % 2500), Fields: []Field{{Text: fmt.Sprintf("shared word%d", i%5)}}, Group: fmt.Sprint("b", i%600)})
	}
	close(stop)
	wg.Wait()
	if got := ids(search(small, "shared", SearchOptions{Groups: []string{"s1"}})); !slices.Equal(got, wantSmall) {
		t.Errorf("small after: %v, before %v", got, wantSmall)
	}
}

// TestLengthAfterHeavyRecord: a record far longer than the rest, added
// and removed again, leaves the total length of a group and of the index
// as an index of the remaining records alone has it, also with weights
// that are not binary fractions and records added while it was there.
func TestLengthAfterHeavyRecord(t *testing.T) {
	ix := New(Options{})
	own := New(Options{})
	add := func(i int) {
		r := Record{ID: fmt.Sprint("a", i), Fields: []Field{{Text: fmt.Sprintf("alpha beta w%d", i%3), Weight: 0.1}}, Group: "a"}
		if err := ix.Add(r); err != nil {
			t.Fatal(err)
		}
		r.Group = ""
		if err := own.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 7 {
		add(i)
	}
	for i, w := range []float64{1e15, 3e12, 1e300} {
		if err := ix.Add(Record{ID: "heavy", Fields: []Field{{Text: "gamma", Weight: w}}, Group: "a"}); err != nil {
			t.Fatal(err)
		}
		add(7 + i)
		ix.Remove("heavy")
	}
	for _, groups := range [][]string{{"a"}, nil} {
		if got, want := ix.StatsOf(groups).AvgLength, own.Stats().AvgLength; math.Abs(got-want) > 1e-12*want {
			t.Errorf("groups %q: average length %v, own index %v", groups, got, want)
		}
		got := ix.Search(Terms("w1"), SearchOptions{Groups: groups})
		want := own.Search(Terms("w1"), SearchOptions{})
		sameResult(t, fmt.Sprintf("groups %q after a heavy record came and went", groups), got, want)
	}
}
