package bm25

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"
)

// within runs fn and fails the test when it has not returned in time. A
// call that blocks is left behind: the test is failing anyway.
func within(t *testing.T, what string, d time.Duration, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %v", what, d)
	}
}

// blockedSearch starts a search whose filter stops at its first record
// until release is closed. It returns once the search is stopped there, or
// has finished without asking the filter.
func blockedSearch(ix *Index, q Query, o SearchOptions) (release chan struct{}, result <-chan Result) {
	release = make(chan struct{})
	inside := make(chan struct{})
	out := make(chan Result, 1)
	filter := o.Filter
	first := true
	o.Filter = func(id string) bool {
		if first {
			first = false
			close(inside)
			<-release
		}
		return filter == nil || filter(id)
	}
	go func() { out <- ix.Search(q, o) }()
	select {
	case <-inside:
	case r := <-out:
		out <- r
	}
	return release, out
}

// TestASearchWaitsForNoSearchAndNoWriter: while a search runs, writes
// return, and a search started after them returns and sees them. The
// search that was running answers as the index was when it began.
func TestASearchWaitsForNoSearchAndNoWriter(t *testing.T) {
	ix := New(Options{})
	for i := range 200 {
		mustAdd(t, ix, fmt.Sprint("r", i), fmt.Sprintf("common word%d", i%10))
	}
	q := ix.Parse("common")
	release, slow := blockedSearch(ix, q, SearchOptions{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	defer free() // a check that fails leaves the search stopped

	within(t, "Add behind a running search", 2*time.Second, func() { mustAdd(t, ix, "new", "common fresh") })
	within(t, "Remove behind a running search", 2*time.Second, func() { ix.Remove("r0") })
	within(t, "a search behind a running search and two writes", 2*time.Second, func() {
		got := ix.Search(ix.Parse("fresh"), SearchOptions{})
		if !slices.Equal(ids(got), []string{"new"}) {
			t.Errorf("a search after the writes found %v", ids(got))
		}
		if got := ix.Search(q, SearchOptions{}); got.Total != 200 {
			t.Errorf("a search after the writes found %d records, want 200", got.Total)
		}
	})
	within(t, "Has, Len, Stats and DocFreq behind a running search", 2*time.Second, func() {
		if !ix.Has("new") || ix.Has("r0") || ix.Len() != 200 || ix.Stats().Records != 200 || ix.DocFreq("fresh") != 1 {
			t.Errorf("Has, Len, Stats or DocFreq do not see the writes")
		}
	})
	free()
	r := <-slow
	if r.Total != 200 || slices.Contains(ids(r), "new") || !slices.Contains(ids(r), "r0") {
		t.Errorf("the running search found %d records (%v), want the 200 it began with", r.Total, ids(r))
	}
}

// TestASearchReadsTheIndexAsItBegan holds a search at its first record
// while the writer adds, replaces and removes records, compacts lists,
// renumbers slots and drops dead terms, and compares what it answers with
// an index of the records live when it began.
func TestASearchReadsTheIndexAsItBegan(t *testing.T) {
	subsets := [][]string{nil, {""}, {"work"}, {"", "home"}}
	var renumbered, dropped, held int
	for seed := range int64(3) {
		c := newGroupCorpus(100 + seed)
		c.churn(t, 400)
		for round := range 12 {
			before := maps.Clone(c.recs)
			groups := subsets[round%len(subsets)]
			text := c.words[c.rng.Intn(4)] + " " + c.query()
			q := c.ix.Parse(text)
			o := SearchOptions{
				Limit:       []int{0, 5, 20}[c.rng.Intn(3)],
				Match:       Match(c.rng.Intn(3)),
				ExpandBelow: []int{0, 10}[c.rng.Intn(2)],
				Groups:      groups,
				Filter:      func(id string) bool { return id[len(id)-1]%4 != 0 },
			}
			release, result := blockedSearch(c.ix, q, o)

			c.ix.wmu.Lock()
			slots, terms := len(c.ix.w.docs), c.ix.w.terms.n
			c.ix.wmu.Unlock()
			// Records with words of their own, so that dead terms pile up
			// and are dropped.
			for i := range 700 {
				id := fmt.Sprintf("u%03d", c.rng.Intn(500))
				r := c.record(id)
				r.Fields = append(r.Fields, Field{Text: fmt.Sprintf("only%d%dx%d", seed, round, i)})
				if err := c.ix.Add(r); err != nil {
					t.Fatal(err)
				}
				c.recs[id] = r
			}
			c.churn(t, 1500)
			c.ix.wmu.Lock()
			if len(c.ix.w.docs) < slots {
				renumbered++
			}
			if c.ix.w.terms.n < terms {
				dropped++
			}
			c.ix.wmu.Unlock()

			close(release)
			got := <-result
			if got.Total > 0 {
				held++
			}
			now := c.recs
			c.recs = before
			want := c.subset(t, groups).Search(q, SearchOptions{Limit: o.Limit, Match: o.Match, ExpandBelow: o.ExpandBelow, Filter: o.Filter})
			c.recs = now
			sameResult(t, fmt.Sprintf("seed %d round %d groups %q query %q", seed, round, groups, text), got, want)

			// And a search now answers as an index of the records now.
			o.Groups = groups
			sameResult(t, fmt.Sprintf("seed %d round %d after the writes", seed, round), c.ix.Search(q, o),
				c.subset(t, groups).Search(q, SearchOptions{Limit: o.Limit, Match: o.Match, ExpandBelow: o.ExpandBelow, Filter: o.Filter}))
		}
	}
	if renumbered == 0 || dropped == 0 || held == 0 {
		t.Fatalf("renumbered under a search %d times, dropped terms %d times, searches held %d: the test checks too little", renumbered, dropped, held)
	}
	t.Logf("renumbered under a search %d times, dropped terms %d times, %d searches held", renumbered, dropped, held)
}

// TestDeadTermsAreDropped: the words of removed records stay out of the
// counts and the spelling variants, and the vocabulary is rebuilt once
// they outnumber the live ones.
func TestDeadTermsAreDropped(t *testing.T) {
	ix := New(Options{})
	for i := range 3000 {
		mustAdd(t, ix, fmt.Sprint("r", i%100), fmt.Sprintf("common uniqueword%05d", i))
		ix.Search(ix.Parse("common"), SearchOptions{Limit: 1}) // a state between writes
	}
	if st := ix.Stats(); st.Records != 100 || st.Terms != 101 {
		t.Fatalf("stats %+v, want 100 records and 101 terms", st)
	}
	ix.wmu.Lock()
	held := ix.w.terms.n
	ix.wmu.Unlock()
	if held > 2*101+1025 {
		t.Errorf("%d terms held for 101 live ones", held)
	}
	if n := ix.DocFreq("uniqueword00005"); n != 0 {
		t.Errorf("a removed record's word has document frequency %d", n)
	}
	// One edit from a word of a removed record and from one of a live one.
	r := ix.Search(ix.Parse("uniqueword02999x"), SearchOptions{ExpandBelow: 5})
	if len(r.Hits) == 0 || r.Hits[0].ID != "r99" {
		t.Errorf("expansion found %v through %v", ids(r), r.Expanded)
	}
	for _, w := range r.Expanded["uniqueword02999x"] {
		var n int
		if _, err := fmt.Sscanf(w, "uniqueword%d", &n); err != nil || n < 2900 {
			t.Errorf("expanded to %s, the word of no live record", w)
		}
	}
	r = ix.Search(ix.Parse("uniqueword00005x"), SearchOptions{ExpandBelow: 5})
	if len(r.Hits) != 0 || r.Expanded != nil {
		t.Errorf("a removed word was a variant: %v through %v", ids(r), r.Expanded)
	}
}

// TestSearchesDuringRebuilds runs searches of every kind while the writer
// moves records between groups, empties and refills groups, compacts,
// renumbers and drops dead terms: for the race detector, and for a search
// that answers what it began with (every record holds "common").
func TestSearchesDuringRebuilds(t *testing.T) {
	ix := New(Options{})
	groups := []string{"a", "b", "c", "d"}
	add := func(i int) {
		id := fmt.Sprint("r", i%250)
		g := groups[i%7%len(groups)]
		if i%500 < 50 {
			g = "brief" // a group that empties and comes back
		}
		if err := ix.Add(Record{ID: id, Group: g, Fields: []Field{{Text: fmt.Sprintf("common word%d text%d", i%10, i)}, {Text: fmt.Sprintf("title%d", i%13), Weight: 2}}}); err != nil {
			t.Error(err)
		}
	}
	for i := range 250 {
		add(i)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := range 4 {
		wg.Go(func() {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				o := SearchOptions{Match: Any}
				if w%2 == 1 {
					o.Groups = groups[w%3 : w%3+2]
				}
				r := search(ix, "common", o)
				if len(r.Hits) != r.Total || r.Total > 250 || (o.Groups == nil && r.Total < 200) {
					t.Errorf("a search for what every record holds found %d of %d hits", len(r.Hits), r.Total)
					return
				}
				seen := map[string]bool{}
				for _, h := range r.Hits {
					if seen[h.ID] {
						t.Errorf("hit %s twice", h.ID)
						return
					}
					seen[h.ID] = true
				}
				search(ix, fmt.Sprintf(`"word%d text%d" or title%d -nothing`, n%10, n, n%13), SearchOptions{Limit: 5, ExpandBelow: 3, Groups: o.Groups})
				search(ix, "comon wrd tetx", SearchOptions{ExpandBelow: 100})
				ix.StatsOf(groups[w%4:])
				ix.DocFreqIn("common", groups[:1])
				ix.Stats()
			}
		})
	}
	for i := 250; i < 8000; i++ {
		if i%11 == 0 {
			ix.Remove(fmt.Sprint("r", (i*7)%250))
			continue
		}
		add(i)
	}
	close(stop)
	wg.Wait()
}
