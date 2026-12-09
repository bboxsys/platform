package vector

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"math"
)

// A snapshot is little-endian:
//
//	magic    8 bytes, "\x89VECTOR\n"
//	version  uint16, 1
//	kind     uint8, 1 exact, 2 hnsw
//	flags    uint8, 1 int8, 2 graph present
//	dim, m, ef_construction  uint32 each (m and ef_construction 0 for exact)
//	seq      uint64, the caller's sequence number
//	slots, dead              uint32 each
//	entry    uint32, top int32 (the graph's entry point and highest layer)
//	per slot: id length (uvarint), id, dead (uint8), the vector
//	          (dim float32, or dim int8 and a float32 scale)
//	per slot, with a graph: level (uint8), then for each layer from the
//	          bottom a link count (uint8) and the links (uint32 each)
//	crc32    uint32, Castagnoli, of every byte before it
//
// Slots are kept as they are, tombstones included, so a loaded graph is
// the saved graph link for link.

var snapshotMagic = [8]byte{0x89, 'V', 'E', 'C', 'T', 'O', 'R', '\n'}

const (
	snapshotVersion = 1
	kindExact       = 1
	kindHNSW        = 2
	flagInt8        = 1
	flagGraph       = 2
	maxIDLen        = 1 << 20
	headerLen       = 8 + 2 + 1 + 1 + 4*3 + 8 + 4*2 + 4 + 4
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

type hashWriter struct {
	w   *bufio.Writer
	h   hash.Hash32
	buf []byte
}

func (hw *hashWriter) Write(p []byte) (int, error) {
	hw.h.Write(p)
	return hw.w.Write(p)
}

// saveView is what save writes: the slots below n of a store whose ids
// and vectors there no longer change, their tombstones as they were, and
// the graph's entry point. The graph's links may still change: they are
// read in pieces under lock, when lock is set, and links to a slot at n
// or above are left out.
type saveView struct {
	s            store // a copy of the header; dead is the view's own
	n            int
	ndead        int
	g            *graph
	entry        uint32
	top          int
	lock, unlock func()
}

// linkPiece is how many slots' links save reads under one hold of the
// lock.
const linkPiece = 1024

func save(w io.Writer, kind uint8, o Options, seq uint64, v saveView) error {
	s, g := &v.s, v.g
	hw := &hashWriter{w: bufio.NewWriterSize(w, 1<<16), h: crc32.New(castagnoli)}
	hdr := make([]byte, headerLen)
	copy(hdr, snapshotMagic[:])
	le := binary.LittleEndian
	le.PutUint16(hdr[8:], snapshotVersion)
	hdr[10] = kind
	if s.q8 {
		hdr[11] |= flagInt8
	}
	if g != nil {
		hdr[11] |= flagGraph
	}
	le.PutUint32(hdr[12:], uint32(s.dim))
	if kind == kindHNSW {
		le.PutUint32(hdr[16:], uint32(o.M))
		le.PutUint32(hdr[20:], uint32(o.EfConstruction))
	}
	le.PutUint64(hdr[24:], seq)
	le.PutUint32(hdr[32:], uint32(v.n))
	le.PutUint32(hdr[36:], uint32(v.ndead))
	top := int32(-1)
	if g != nil {
		le.PutUint32(hdr[40:], v.entry)
		top = int32(v.top)
	}
	le.PutUint32(hdr[44:], uint32(top))
	if _, err := hw.Write(hdr); err != nil {
		return err
	}
	vb := make([]byte, 4*s.dim+binary.MaxVarintLen64+1)
	for slot := range v.n {
		u := uint32(slot)
		id := s.ids[slot]
		b := binary.AppendUvarint(vb[:0], uint64(len(id)))
		if _, err := hw.Write(b); err != nil {
			return err
		}
		if _, err := io.WriteString(hw, id); err != nil {
			return err
		}
		b = vb[:0]
		if s.dead[slot] {
			b = append(b, 1)
		} else {
			b = append(b, 0)
		}
		if s.q8 {
			for _, x := range s.i8At(u) {
				b = append(b, byte(x))
			}
			b = le.AppendUint32(b, math.Float32bits(s.scale[slot]))
		} else {
			for _, x := range s.f32At(u) {
				b = le.AppendUint32(b, math.Float32bits(x))
			}
		}
		if _, err := hw.Write(b); err != nil {
			return err
		}
	}
	if g != nil {
		var lb []byte
		for from := 0; from < v.n; from += linkPiece {
			to := min(from+linkPiece, v.n)
			if v.lock != nil {
				v.lock()
			}
			lb = appendLinks(lb[:0], g, from, to, uint32(v.n))
			if v.unlock != nil {
				v.unlock()
			}
			if _, err := hw.Write(lb); err != nil {
				return err
			}
		}
	}
	sum := le.AppendUint32(nil, hw.h.Sum32())
	if _, err := hw.w.Write(sum); err != nil {
		return err
	}
	return hw.w.Flush()
}

// appendLinks encodes the levels and links of slots from..to-1, leaving
// out links to slots at n or above.
func appendLinks(b []byte, g *graph, from, to int, n uint32) []byte {
	le := binary.LittleEndian
	for slot := from; slot < to; slot++ {
		u := uint32(slot)
		lvl := int(g.levels[slot])
		b = append(b, byte(lvl))
		for l := 0; l <= lvl; l++ {
			ns := g.links(u, l)
			at := len(b)
			b = append(b, 0)
			c := 0
			for _, x := range ns {
				if x < n {
					b = le.AppendUint32(b, x)
					c++
				}
			}
			b[at] = byte(c)
		}
	}
	return b
}

// hashReader reads through a buffer and hashes what it hands out, so
// the checksum covers exactly the bytes before it.
type hashReader struct {
	r *bufio.Reader
	h hash.Hash32
}

func (hr *hashReader) Read(p []byte) (int, error) {
	n, err := hr.r.Read(p)
	hr.h.Write(p[:n])
	return n, err
}

func (hr *hashReader) ReadByte() (byte, error) {
	c, err := hr.r.ReadByte()
	if err == nil {
		hr.h.Write([]byte{c})
	}
	return c, err
}

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrSnapshot, fmt.Sprintf(format, a...))
}

// Load reads a snapshot written by Save and returns the index, of the
// kind that was saved, and the sequence number saved with it.
//
// o is checked against the snapshot: a nonzero Dim, M or EfConstruction,
// and Int8, must match what the index was built with, so a configuration
// change makes Load fail rather than mix parameters. The rest of o
// (EfSearch, RebuildFraction, ExactBelow, Seed) applies to the loaded
// index. A file that is not a snapshot, is of another version, is cut
// short or fails its checksum returns an error wrapping ErrSnapshot; the
// caller rebuilds the index from its own records. Load reads ahead, so r
// should hold the snapshot alone.
func Load(r io.Reader, o Options) (Index, uint64, error) {
	hr := &hashReader{r: bufio.NewReaderSize(r, 1<<16), h: crc32.New(castagnoli)}
	hdr := make([]byte, headerLen)
	if _, err := io.ReadFull(hr, hdr); err != nil {
		return nil, 0, bad("header: %v", err)
	}
	if [8]byte(hdr[:8]) != snapshotMagic {
		return nil, 0, bad("not a vector snapshot")
	}
	le := binary.LittleEndian
	if v := le.Uint16(hdr[8:]); v != snapshotVersion {
		return nil, 0, bad("version %d, this build reads %d", v, snapshotVersion)
	}
	kind, flags := hdr[10], hdr[11]
	dim := int(le.Uint32(hdr[12:]))
	m := int(le.Uint32(hdr[16:]))
	efc := int(le.Uint32(hdr[20:]))
	seq := le.Uint64(hdr[24:])
	n := le.Uint32(hdr[32:])
	ndead := le.Uint32(hdr[36:])
	entry := le.Uint32(hdr[40:])
	top := int(int32(le.Uint32(hdr[44:])))
	quant := flags&flagInt8 != 0
	hasGraph := flags&flagGraph != 0

	switch {
	case kind != kindExact && kind != kindHNSW:
		return nil, 0, bad("unknown kind %d", kind)
	case flags&^(flagInt8|flagGraph) != 0:
		return nil, 0, bad("unknown flags %#x", flags)
	case dim < 1 || dim > MaxDim:
		return nil, 0, bad("dimension %d", dim)
	case n > math.MaxInt32 || ndead > n:
		return nil, 0, bad("%d slots, %d dead", n, ndead)
	case kind == kindExact && (hasGraph || ndead > 0 || m != 0 || efc != 0):
		return nil, 0, bad("exact snapshot with graph fields")
	case kind == kindHNSW && (m < 2 || m > 127 || efc < m || efc > 1<<20):
		return nil, 0, bad("m %d, ef_construction %d", m, efc)
	case !hasGraph && ndead > 0:
		return nil, 0, bad("tombstones without a graph")
	case hasGraph && n == 0 && top != -1, hasGraph && n > 0 && (top < 0 || top > maxLevel || entry >= n):
		return nil, 0, bad("graph entry %d at layer %d of %d slots", entry, top, n)
	}

	// The snapshot's build parameters win; the caller's must agree.
	switch {
	case o.Dim != 0 && o.Dim != dim:
		return nil, 0, bad("dimension %d, expected %d", dim, o.Dim)
	case o.Int8 != quant:
		return nil, 0, bad("int8 %v, expected %v", quant, o.Int8)
	case kind == kindHNSW && o.M != 0 && o.M != m:
		return nil, 0, bad("m %d, expected %d", m, o.M)
	case kind == kindHNSW && o.EfConstruction != 0 && o.EfConstruction != efc:
		return nil, 0, bad("ef_construction %d, expected %d", efc, o.EfConstruction)
	}
	o.Dim, o.Int8 = dim, quant
	if kind == kindHNSW {
		o.M, o.EfConstruction = m, efc
	}
	o, err := o.withDefaults()
	if err != nil {
		return nil, 0, bad("%v", err)
	}

	s := newStore(dim, quant)
	vb := make([]byte, 4*dim)
	dead := uint32(0)
	for slot := range n {
		l, err := binary.ReadUvarint(hr)
		if err != nil {
			return nil, 0, bad("slot %d: %v", slot, err)
		}
		if l > maxIDLen {
			return nil, 0, bad("slot %d: id of %d bytes", slot, l)
		}
		idb := make([]byte, l+1)
		if _, err := io.ReadFull(hr, idb); err != nil {
			return nil, 0, bad("slot %d: %v", slot, err)
		}
		id, isDead := string(idb[:l]), idb[l]
		if isDead > 1 {
			return nil, 0, bad("slot %d: dead flag %d", slot, isDead)
		}
		if _, dup := s.slots[id]; dup && isDead == 0 {
			return nil, 0, bad("slot %d: id %q twice", slot, id)
		}
		vlen := 4 * dim
		if quant {
			vlen = dim + 4
		}
		if _, err := io.ReadFull(hr, vb[:vlen]); err != nil {
			return nil, 0, bad("slot %d: %v", slot, err)
		}
		// append registers the id; a dead slot's id must not shadow a
		// live slot of the same id, saved before or after it.
		prev, hadPrev := s.slots[id]
		u := s.append(id, nil)
		if quant {
			q := s.i8At(u)
			for i := range q {
				q[i] = int8(vb[i])
			}
			s.scale[u] = math.Float32frombits(le.Uint32(vb[dim:]))
		} else {
			v := s.f32At(u)
			for i := range v {
				v[i] = math.Float32frombits(le.Uint32(vb[4*i:]))
			}
		}
		if isDead == 1 {
			s.dead[u] = true
			s.ndead++
			dead++
			delete(s.slots, id)
			if hadPrev {
				s.slots[id] = prev
			}
		}
	}
	if dead != ndead {
		return nil, 0, bad("%d dead slots, header says %d", dead, ndead)
	}

	var g *graph
	if hasGraph {
		g = newGraph(m, efc)
		g.top, g.entry = top, entry
		lb := make([]byte, 4*g.m0)
		ns := make([]uint32, 0, g.m0)
		for slot := range n {
			lvl, err := hr.ReadByte()
			if err != nil {
				return nil, 0, bad("links of slot %d: %v", slot, err)
			}
			if int(lvl) > top {
				return nil, 0, bad("slot %d at layer %d above the top %d", slot, lvl, top)
			}
			g.addNode(slot, int(lvl))
			for l := 0; l <= int(lvl); l++ {
				c, err := hr.ReadByte()
				if err != nil {
					return nil, 0, bad("links of slot %d: %v", slot, err)
				}
				capl := g.m
				if l == 0 {
					capl = g.m0
				}
				if int(c) > capl {
					return nil, 0, bad("slot %d: %d links at layer %d", slot, c, l)
				}
				if _, err := io.ReadFull(hr, lb[:4*int(c)]); err != nil {
					return nil, 0, bad("links of slot %d: %v", slot, err)
				}
				ns = ns[:0]
				for i := range int(c) {
					x := le.Uint32(lb[4*i:])
					if x >= n {
						return nil, 0, bad("slot %d links to slot %d of %d", slot, x, n)
					}
					ns = append(ns, x)
				}
				g.setLinks(slot, l, ns)
			}
		}
		if n > 0 && int(g.levels[entry]) != top {
			return nil, 0, bad("entry %d is not on the top layer", entry)
		}
	}

	want := hr.h.Sum32()
	var sum [4]byte
	if _, err := io.ReadFull(hr.r, sum[:]); err != nil {
		return nil, 0, bad("checksum: %v", err)
	}
	if le.Uint32(sum[:]) != want {
		return nil, 0, bad("checksum mismatch")
	}

	if kind == kindExact {
		return &Exact{o: o, s: s}, seq, nil
	}
	h := &HNSW{o: o, s: s, g: g}
	h.pcg, h.rng = newRand(o.Seed)
	if g == nil && o.ExactBelow < 0 {
		// Saved without a graph, loaded to always keep one.
		h.g = buildGraph(s, o.M, o.EfConstruction, h.rng, o.Seed == 0)
	}
	return h, seq, nil
}
