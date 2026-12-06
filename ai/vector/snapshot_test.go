package vector

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"
)

func snapshotBytes(t testing.TB, ix Index, seq uint64) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := ix.Save(&b, seq); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSnapshotRoundTrip(t *testing.T) {
	vecs, qs := dataset(11, 1500, 30, 20, true)
	for name, ix := range kinds(t, 20) {
		t.Run(name, func(t *testing.T) {
			fill(t, ix, vecs[:1000])
			for i := 0; i < 1000; i += 9 {
				ix.Remove(id(i))
			}
			for i := 0; i < 1000; i += 13 {
				ix.Add(id(i), vecs[1000+i/13])
			}
			ix.Add("an id with spaces, ünïcode and a : colon", vecs[1400])
			b := snapshotBytes(t, ix, 1<<40+7)
			o := Options{Dim: 20, Int8: ix.Stats().Int8}
			got, seq, err := Load(bytes.NewReader(b), o)
			if err != nil {
				t.Fatal(err)
			}
			if seq != 1<<40+7 {
				t.Errorf("seq %d", seq)
			}
			a, z := ix.Stats(), got.Stats()
			// Rebuilds count from the load; ExactBelow is the caller's.
			a.Rebuilds, z.Rebuilds = 0, 0
			a.ExactBelow, z.ExactBelow = 0, 0
			if a != z {
				t.Errorf("stats\n got %+v\nwant %+v", z, a)
			}
			for _, q := range qs {
				w, _ := ix.Search(q, 10, nil)
				g, _ := got.Search(q, 10, nil)
				if !slices.Equal(w, g) {
					t.Fatalf("results differ\n got %v\nwant %v", g, w)
				}
			}
			// The loaded index saves the same bytes: the graph is the saved
			// graph, link for link.
			if b2 := snapshotBytes(t, got, 1<<40+7); !bytes.Equal(b, b2) {
				t.Error("saving the loaded index gives other bytes")
			}
			// And it keeps working.
			if err := got.Add("new", vecs[1499]); err != nil {
				t.Fatal(err)
			}
			if h, _ := got.Search(vecs[1499], 1, nil); len(h) != 1 || h[0].ID != "new" {
				t.Errorf("after load and add: %v", h)
			}
		})
	}
}

func TestSnapshotEmpty(t *testing.T) {
	for name, ix := range kinds(t, 3) {
		got, seq, err := Load(bytes.NewReader(snapshotBytes(t, ix, 0)), Options{Int8: ix.Stats().Int8})
		if err != nil || seq != 0 || got.Len() != 0 {
			t.Errorf("%s: %v %d", name, err, seq)
			continue
		}
		if err := got.Add("a", []float32{1, 2, 3}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSnapshotMismatch(t *testing.T) {
	h := mustHNSW(t, Options{Dim: 8, M: 12, EfConstruction: 64, ExactBelow: -1})
	vecs, _ := dataset(12, 50, 0, 8, false)
	fill(t, h, vecs)
	b := snapshotBytes(t, h, 3)
	for _, o := range []Options{
		{Dim: 9},
		{M: 16},
		{EfConstruction: 200},
		{Int8: true},
	} {
		if _, _, err := Load(bytes.NewReader(b), o); !errors.Is(err, ErrSnapshot) {
			t.Errorf("%+v: %v", o, err)
		}
	}
	// Zero values take the snapshot's; search-time options are the caller's.
	got, _, err := Load(bytes.NewReader(b), Options{EfSearch: 33})
	if err != nil {
		t.Fatal(err)
	}
	if st := got.Stats(); st.M != 12 || st.EfConstruction != 64 || st.EfSearch != 33 || st.Dim != 8 {
		t.Errorf("loaded: %+v", st)
	}
}

func TestSnapshotDamage(t *testing.T) {
	vecs, _ := dataset(13, 120, 0, 6, true)
	for _, name := range []string{"exact", "hnsw-graph", "hnsw-int8"} {
		ix := kinds(t, 6)[name]
		fill(t, ix, vecs)
		for i := 0; i < 120; i += 7 {
			ix.Remove(id(i))
		}
		b := snapshotBytes(t, ix, 9)
		o := Options{Int8: ix.Stats().Int8}
		load := func(b []byte) error {
			t.Helper()
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("%s: Load panicked: %v", name, p)
				}
			}()
			_, _, err := Load(bytes.NewReader(b), o)
			return err
		}
		// Every single flipped byte is caught, by a check or the checksum.
		for i := range b {
			c := slices.Clone(b)
			c[i] ^= 0x5a
			if err := load(c); !errors.Is(err, ErrSnapshot) {
				t.Fatalf("%s: byte %d flipped: %v", name, i, err)
			}
		}
		// So is every cut.
		for n := range len(b) {
			if err := load(b[:n]); !errors.Is(err, ErrSnapshot) {
				t.Fatalf("%s: cut at %d: %v", name, n, err)
			}
		}
	}
	// Foreign files.
	for _, f := range [][]byte{
		nil,
		[]byte("{\"not\": \"a snapshot\"}"),
		[]byte(strings.Repeat("\x00", 4096)),
		append(snapshotMagic[:], make([]byte, 100)...),
	} {
		if _, _, err := Load(bytes.NewReader(f), Options{}); !errors.Is(err, ErrSnapshot) {
			t.Errorf("%q: %v", f[:min(len(f), 16)], err)
		}
	}
	// Another version, with a valid checksum, says so.
	e := mustExact(t, Options{Dim: 2})
	e.Add("a", []float32{1, 1})
	b := snapshotBytes(t, e, 1)
	binary.LittleEndian.PutUint16(b[8:], 2)
	if _, _, err := Load(bytes.NewReader(b), Options{}); !errors.Is(err, ErrSnapshot) || !strings.Contains(err.Error(), "version 2") {
		t.Errorf("version: %v", err)
	}
}
