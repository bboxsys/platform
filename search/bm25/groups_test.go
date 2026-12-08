package bm25

import (
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

// groupCorpus is a random index of records in three groups, with the
// records of each group kept so that an index of any subset of the groups
// can be built beside it.
type groupCorpus struct {
	rng   *rand.Rand
	words []string
	ix    *Index
	recs  map[string]Record // live records by id
}

func newGroupCorpus(seed int64) *groupCorpus {
	c := &groupCorpus{rng: rand.New(rand.NewSource(seed)), ix: New(Options{}), recs: map[string]Record{}}
	// Words of a small alphabet, so that many lie within an edit or two of
	// each other and spelling expansion has variants to choose from.
	seen := map[string]bool{}
	for len(c.words) < 60 {
		b := make([]byte, 4+c.rng.Intn(6))
		for i := range b {
			b[i] = "abcdeiklmnorst"[c.rng.Intn(14)]
		}
		if w := string(b); !seen[w] && stem(w) == w {
			seen[w] = true
			c.words = append(c.words, w)
		}
	}
	return c
}

var groupNames = []string{"", "work", "home"}

func (c *groupCorpus) text(n int) string {
	w := make([]string, n)
	for i := range w {
		// Skewed toward the first words, so frequencies differ.
		w[i] = c.words[min(c.rng.Intn(len(c.words)), c.rng.Intn(len(c.words)))]
	}
	return strings.Join(w, " ")
}

// record makes a random record. Weights are binary fractions, so lengths
// add up exactly however the records are grouped.
func (c *groupCorpus) record(id string) Record {
	weights := []float64{1, 2, 0.5, 3}
	r := Record{ID: id, Group: groupNames[c.rng.Intn(len(groupNames))]}
	for range 1 + c.rng.Intn(3) {
		r.Fields = append(r.Fields, Field{Text: c.text(1 + c.rng.Intn(10)), Weight: weights[c.rng.Intn(len(weights))]})
	}
	return r
}

// churn adds, replaces (often into another group) and removes records.
func (c *groupCorpus) churn(t testing.TB, ops int) {
	t.Helper()
	for range ops {
		id := fmt.Sprintf("r%03d", c.rng.Intn(400))
		if c.rng.Intn(6) == 0 {
			c.ix.Remove(id)
			delete(c.recs, id)
			continue
		}
		r := c.record(id)
		if err := c.ix.Add(r); err != nil {
			t.Fatal(err)
		}
		c.recs[id] = r
	}
}

// subset builds an index of the records of the groups alone.
func (c *groupCorpus) subset(t testing.TB, groups []string) *Index {
	t.Helper()
	ix := New(Options{})
	ids := make([]string, 0, len(c.recs))
	for id := range c.recs {
		ids = append(ids, id)
	}
	// Shuffled, so that slot order differs from the grouped index's.
	c.rng.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	for _, id := range ids {
		if r := c.recs[id]; groups == nil || slices.Contains(groups, r.Group) {
			r.Group = ""
			if err := ix.Add(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	return ix
}

// query makes a random query text: terms, quoted phrases, "or",
// exclusions and misspellings.
func (c *groupCorpus) query() string {
	word := func() string { return c.words[c.rng.Intn(len(c.words))] }
	misspell := func(w string) string {
		b := []byte(w)
		switch i := c.rng.Intn(len(b)); c.rng.Intn(3) {
		case 0:
			b[i] = "abcdeiklmnorstuz"[c.rng.Intn(16)]
		case 1:
			b = slices.Delete(b, i, i+1)
		default:
			if i+1 < len(b) {
				b[i], b[i+1] = b[i+1], b[i]
			}
		}
		return string(b)
	}
	var parts []string
	for range 1 + c.rng.Intn(3) {
		switch c.rng.Intn(7) {
		case 0:
			parts = append(parts, `"`+word()+" "+word()+`"`)
		case 1:
			parts = append(parts, word()+" or "+word())
		case 2:
			parts = append(parts, "-"+word())
		case 3, 4:
			parts = append(parts, misspell(word()))
		default:
			parts = append(parts, word())
		}
	}
	return strings.Join(parts, " ")
}

func sameResult(t *testing.T, what string, got, want Result) {
	t.Helper()
	if got.Total != want.Total || len(got.Hits) != len(want.Hits) {
		t.Fatalf("%s: total %d with %d hits, own index %d with %d", what, got.Total, len(got.Hits), want.Total, len(want.Hits))
	}
	for i := range got.Hits {
		g, w := got.Hits[i], want.Hits[i]
		if g.ID != w.ID || g.All != w.All || math.Abs(g.Score-w.Score) > 1e-9*math.Abs(w.Score) {
			t.Fatalf("%s: hit %d is %+v, own index %+v", what, i, g, w)
		}
	}
	if !reflect.DeepEqual(got.Expanded, want.Expanded) {
		t.Fatalf("%s: expanded %v, own index %v", what, got.Expanded, want.Expanded)
	}
}

// TestGroupsRankAsTheirOwnIndex holds the invariant of SearchOptions.Groups:
// a search that sees some groups answers as an index of their records
// alone, hits, order, All, Total and Expanded, with the same scores.
func TestGroupsRankAsTheirOwnIndex(t *testing.T) {
	subsets := [][]string{nil, {""}, {"work"}, {"home"}, {"", "work"}, {"work", "home"}, {"home", ""}, {"", "work", "home"}, {"work", "missing"}}
	searches := 0
	for seed := range int64(4) {
		c := newGroupCorpus(seed)
		for round := range 3 {
			c.churn(t, 600)
			for _, groups := range subsets {
				own := c.subset(t, groups)
				for range 60 {
					text := c.query()
					q := c.ix.Parse(text)
					o := SearchOptions{
						Limit:       []int{0, 1, 5, 20}[c.rng.Intn(4)],
						Match:       Match(c.rng.Intn(3)),
						ExpandBelow: []int{0, 3, 10}[c.rng.Intn(3)],
					}
					var asked []string
					keep := c.rng.Intn(3) == 0
					if keep {
						o.Filter = func(id string) bool {
							asked = append(asked, id)
							return id[len(id)-1]%3 != 0
						}
					}
					want := own.Search(q, o)
					o.Groups = groups
					got := c.ix.Search(q, o)
					sameResult(t, fmt.Sprintf("seed %d round %d groups %q query %q options %+v", seed, round, groups, text, o), got, want)
					for _, id := range asked {
						if groups != nil && !slices.Contains(groups, c.recs[id].Group) {
							t.Fatalf("filter asked about %s of group %q, groups %q", id, c.recs[id].Group, groups)
						}
					}
					searches++
				}
			}
		}
	}
	t.Logf("%d searches compared", searches)
}

func TestGroupStats(t *testing.T) {
	c := newGroupCorpus(9)
	c.churn(t, 2000)
	for _, groups := range [][]string{nil, {""}, {"work"}, {"home", "work"}, {"missing"}, {}} {
		own := c.subset(t, groups)
		if got, want := c.ix.StatsOf(groups), own.Stats(); got != want {
			t.Errorf("StatsOf(%q) = %+v, own index %+v", groups, got, want)
		}
		for _, w := range append(c.words, "absent") {
			if got, want := c.ix.DocFreqIn(w, groups), own.DocFreq(w); got != want {
				t.Errorf("DocFreqIn(%q, %q) = %d, own index %d", w, groups, got, want)
			}
		}
	}
	if c.ix.StatsOf(nil) != c.ix.Stats() {
		t.Error("StatsOf(nil) is not Stats")
	}
}

func TestGroupsEmptyAndUnknown(t *testing.T) {
	ix := New(Options{})
	ix.Add(Record{ID: "a", Fields: []Field{{Text: "shared word"}}, Group: "x"})
	ix.Add(Record{ID: "b", Fields: []Field{{Text: "shared word"}}})
	for _, groups := range [][]string{{}, {"nothing"}} {
		if r := search(ix, "shared", SearchOptions{Groups: groups, ExpandBelow: 5}); r.Total != 0 || len(r.Hits) != 0 {
			t.Errorf("groups %q: %+v", groups, r)
		}
	}
	if got := ids(search(ix, "shared", SearchOptions{Groups: []string{""}})); !slices.Equal(got, []string{"b"}) {
		t.Errorf(`group "": %v`, got)
	}
	if got := ids(search(ix, "shared", SearchOptions{})); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("every group: %v", got)
	}
}

func TestGroupMove(t *testing.T) {
	ix := New(Options{})
	ix.Add(Record{ID: "a", Fields: []Field{{Text: "alpha beta"}}, Group: "x"})
	ix.Add(Record{ID: "b", Fields: []Field{{Text: "alpha"}}, Group: "x"})
	ix.Add(Record{ID: "a", Fields: []Field{{Text: "alpha beta gamma"}}, Group: "y"})
	if got := ix.DocFreqIn("alpha", []string{"x"}); got != 1 {
		t.Errorf("df in x after the move: %d", got)
	}
	if got := ix.DocFreqIn("beta", []string{"x"}); got != 0 {
		t.Errorf("beta stayed in x: %d", got)
	}
	if st := ix.StatsOf([]string{"y"}); st.Records != 1 || st.AvgLength != 3 || st.Terms != 3 {
		t.Errorf("y: %+v", st)
	}
	if got := ids(search(ix, "beta", SearchOptions{Groups: []string{"x"}})); len(got) != 0 {
		t.Errorf("x still finds the moved record: %v", got)
	}
	ix.Remove("b")
	if st := ix.StatsOf([]string{"x"}); st != (Stats{}) {
		t.Errorf("x after its last record: %+v", st)
	}
	if st := ix.Stats(); st.Records != 1 || st.Terms != 3 {
		t.Errorf("index: %+v", st)
	}
}

func TestMaxGroups(t *testing.T) {
	ix := New(Options{})
	rec := func(id, group string) Record {
		return Record{ID: id, Fields: []Field{{Text: "word"}}, Group: group}
	}
	for i := range MaxGroups {
		if err := ix.Add(rec(fmt.Sprint(i), fmt.Sprint("g", i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := ix.Add(rec("new", "one more")); err == nil {
		t.Fatal("a group past MaxGroups was accepted")
	}
	if ix.Has("new") || ix.Len() != MaxGroups {
		t.Fatal("a refused Add changed the index")
	}
	// A record of a group it shares with another goes in.
	if err := ix.Add(rec("same", "g7")); err != nil {
		t.Fatal(err)
	}
	// So does one that replaces the last record of its group.
	if err := ix.Add(rec("1", "one more")); err != nil {
		t.Fatalf("replacing the last record of a group: %v", err)
	}
	if got := ix.DocFreqIn("word", []string{"g1"}); got != 0 {
		t.Errorf("g1 kept the record: %d", got)
	}
	// Replacing a record whose group keeps others does not make room.
	if err := ix.Add(rec("7", "two more")); err == nil {
		t.Fatal("a group past MaxGroups was accepted on a replacement")
	}
	if got := ix.DocFreqIn("word", []string{"g7"}); got != 2 {
		t.Errorf("a refused replacement removed the record: %d", got)
	}
	// A removal frees its group's place.
	ix.Remove("2")
	if err := ix.Add(rec("new", "two more")); err != nil {
		t.Fatal(err)
	}
	if got := ids(search(ix, "word", SearchOptions{Groups: []string{"two more", "one more"}})); !slices.Equal(got, []string{"1", "new"}) {
		t.Errorf("reused group ids: %v", got)
	}
}

// TestHiddenGroupDoesNotMoveARanking is the count of hidden matches at the
// size of a unit test: a caller that sees one group writes two records of
// equal length, one with a word and one with a word of its own, and reads
// their order. The order must not depend on how many records of another
// group hold the word.
func TestHiddenGroupDoesNotMoveARanking(t *testing.T) {
	order := func(hidden int) []string {
		ix := New(Options{})
		for i := range 50 {
			ix.Add(Record{ID: fmt.Sprint("filler", i), Fields: []Field{{Text: "ordinary words of a note"}}, Group: "hidden"})
		}
		for i := range hidden {
			ix.Add(Record{ID: fmt.Sprint("h", i), Fields: []Field{{Text: "zanzibar ordinary"}}, Group: "hidden"})
		}
		ix.Add(Record{ID: "probe-word", Fields: []Field{{Text: "zanzibar padding"}}, Group: "mine"})
		ix.Add(Record{ID: "probe-made", Fields: []Field{{Text: "qqcontrol padding"}}, Group: "mine"})
		ix.Add(Record{ID: "calib", Fields: []Field{{Text: "qqcontrol"}}, Group: "mine"})
		return ids(ix.Search(Terms("zanzibar", "qqcontrol"), SearchOptions{Match: Any, Groups: []string{"mine"}, Filter: func(id string) bool { return id != "calib" }}))
	}
	want := order(0)
	for _, hidden := range []int{1, 2, 3, 100} {
		if got := order(hidden); !slices.Equal(got, want) {
			t.Errorf("%d hidden records: %v, with none %v", hidden, got, want)
		}
	}

	// Words only hidden records hold do not crowd a visible variant out.
	variants := func(hiddenWords int) []string {
		ix := New(Options{})
		ix.Add(Record{ID: "visible", Fields: []Field{{Text: "quixotal"}}, Group: "mine"})
		for i := range hiddenWords {
			for j := range 2 {
				ix.Add(Record{ID: fmt.Sprint("h", i, j), Fields: []Field{{Text: "quixota" + string(rune('c'+i))}}, Group: "hidden"})
			}
		}
		r := ix.Search(Terms("quixotab"), SearchOptions{ExpandBelow: 10, Groups: []string{"mine"}})
		if !reflect.DeepEqual(r.Expanded, map[string][]string{"quixotab": {"quixotal"}}) {
			t.Errorf("%d hidden words: expanded %v", hiddenWords, r.Expanded)
		}
		return ids(r)
	}
	if got := variants(8); !slices.Equal(got, variants(0)) || !slices.Equal(got, []string{"visible"}) {
		t.Errorf("hidden words: %v", got)
	}
}

func TestGroupsConcurrent(t *testing.T) {
	ix := New(Options{})
	groups := []string{"a", "b", "c"}
	for i := range 200 {
		ix.Add(Record{ID: fmt.Sprint("r", i), Fields: []Field{{Text: fmt.Sprintf("common word%d text %d", i%10, i)}}, Group: groups[i%3]})
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				r := search(ix, fmt.Sprintf(`common "word%d text" -nothing`, w), SearchOptions{Limit: 5, ExpandBelow: 3, Groups: groups[w%3 : w%3+1]})
				for _, h := range r.Hits {
					if h.ID == "" {
						t.Error("empty hit")
						return
					}
				}
				search(ix, "comon wrd", SearchOptions{ExpandBelow: 100, Groups: groups[:2]})
				ix.StatsOf(groups[1:])
				ix.DocFreqIn("common", groups[:1])
			}
		})
	}
	for i := range 3000 {
		id := fmt.Sprint("r", i%300)
		if i%7 == 0 {
			ix.Remove(id)
		} else {
			ix.Add(Record{ID: id, Fields: []Field{{Text: fmt.Sprintf("common word%d text %d", i%10, i)}}, Group: groups[i%5%3]})
		}
	}
	close(stop)
	wg.Wait()
}
