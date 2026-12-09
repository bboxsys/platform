package vector

import (
	"maps"
	"math"
	"slices"
)

// Vectors live in chunks of chunkSize slots, so growing the index never
// copies the vectors already stored and the arenas hold no pointers for
// the garbage collector to scan.
const (
	chunkBits = 10
	chunkSize = 1 << chunkBits
	chunkMask = chunkSize - 1
)

// store holds the vectors by slot. A slot is dead once its vector has been
// removed or replaced while a graph still links to it.
type store struct {
	dim   int
	q8    bool
	ids   []string
	slots map[string]uint32
	dead  []bool
	ndead int
	f32   [][]float32 // chunks of chunkSize*dim
	i8    [][]int8    // chunks of chunkSize*dim, when int8
	scale []float32   // per slot, when int8
}

func newStore(dim int, quant bool) *store {
	return &store{dim: dim, q8: quant, slots: map[string]uint32{}}
}

// newStoreCap returns an empty store with room for n slots, so filling it
// grows nothing.
func newStoreCap(dim int, quant bool, n int) *store {
	if n <= 0 {
		return newStore(dim, quant)
	}
	s := &store{
		dim: dim, q8: quant,
		ids:   make([]string, 0, n),
		slots: make(map[string]uint32, n),
		dead:  make([]bool, 0, n),
	}
	chunks := (n + chunkSize - 1) / chunkSize
	if quant {
		s.i8 = make([][]int8, 0, chunks)
		s.scale = make([]float32, 0, n)
	} else {
		s.f32 = make([][]float32, 0, chunks)
	}
	return s
}

func (s *store) n() int    { return len(s.ids) }
func (s *store) live() int { return len(s.ids) - s.ndead }

// append stores a normalized vector in a new slot.
func (s *store) append(id string, v []float32) uint32 {
	slot := uint32(len(s.ids))
	s.ids = append(s.ids, id)
	s.dead = append(s.dead, false)
	s.slots[id] = slot
	if int(slot)&chunkMask == 0 {
		if s.q8 {
			s.i8 = append(s.i8, make([]int8, chunkSize*s.dim))
		} else {
			s.f32 = append(s.f32, make([]float32, chunkSize*s.dim))
		}
	}
	if s.q8 {
		s.scale = append(s.scale, 0)
	}
	s.set(slot, v)
	return slot
}

// set writes a normalized vector into a slot.
func (s *store) set(slot uint32, v []float32) {
	if s.q8 {
		s.scale[slot] = quantize(s.i8At(slot), v)
		return
	}
	copy(s.f32At(slot), v)
}

func (s *store) f32At(slot uint32) []float32 {
	off := int(slot&chunkMask) * s.dim
	return s.f32[slot>>chunkBits][off : off+s.dim : off+s.dim]
}

func (s *store) i8At(slot uint32) []int8 {
	off := int(slot&chunkMask) * s.dim
	return s.i8[slot>>chunkBits][off : off+s.dim : off+s.dim]
}

// same reports whether the slot holds what set(slot, v) would write. For
// int8 v is quantized into buf, which has the store's dimension.
func (s *store) same(slot uint32, v []float32, buf []int8) bool {
	if !s.q8 {
		cur := s.f32At(slot)
		for i, x := range v {
			if cur[i] != x {
				return false
			}
		}
		return true
	}
	if quantize(buf, v) != s.scale[slot] {
		return false
	}
	cur := s.i8At(slot)
	for i, x := range buf {
		if cur[i] != x {
			return false
		}
	}
	return true
}

// vector returns the slot's vector as float32 (dequantized for int8).
func (s *store) vector(slot uint32) []float32 {
	if !s.q8 {
		return s.f32At(slot)
	}
	q, sc := s.i8At(slot), s.scale[slot]
	out := make([]float32, s.dim)
	for i, x := range q {
		out[i] = float32(x) * sc
	}
	return out
}

// simQ is the similarity of a normalized float32 vector to a slot. For
// int8 the query stays float32 (asymmetric), which loses less than
// quantizing it too.
func (s *store) simQ(q []float32, slot uint32) float32 {
	if s.q8 {
		return dotF32I8(q, s.i8At(slot)) * s.scale[slot]
	}
	return dot(q, s.f32At(slot))
}

// sim is the similarity of two slots.
func (s *store) sim(a, b uint32) float32 {
	if s.q8 {
		return float32(dotI8(s.i8At(a), s.i8At(b))) * s.scale[a] * s.scale[b]
	}
	return dot(s.f32At(a), s.f32At(b))
}

// kill marks a slot dead and forgets its id.
func (s *store) kill(slot uint32) {
	if s.dead[slot] {
		return
	}
	s.dead[slot] = true
	s.ndead++
	if cur, ok := s.slots[s.ids[slot]]; ok && cur == slot {
		delete(s.slots, s.ids[slot])
	}
}

// swapRemove deletes a slot by moving the last slot into it. Only valid
// when no graph refers to slots.
func (s *store) swapRemove(slot uint32) {
	last := uint32(len(s.ids) - 1)
	delete(s.slots, s.ids[slot])
	if slot != last {
		id := s.ids[last]
		s.ids[slot] = id
		s.slots[id] = slot
		if s.q8 {
			copy(s.i8At(slot), s.i8At(last))
			s.scale[slot] = s.scale[last]
		} else {
			copy(s.f32At(slot), s.f32At(last))
		}
	}
	s.ids[last] = ""
	s.ids = s.ids[:last]
	s.dead = s.dead[:last]
	if s.q8 {
		s.scale = s.scale[:last]
	}
	if int(last)&chunkMask == 0 {
		if s.q8 {
			s.i8 = s.i8[:len(s.i8)-1]
		} else {
			s.f32 = s.f32[:len(s.f32)-1]
		}
	}
}

// compact returns a new store with the live slots only, in slot order.
func (s *store) compact() *store {
	c := newStore(s.dim, s.q8)
	for slot := range s.ids {
		if s.dead[slot] {
			continue
		}
		u := uint32(slot)
		ns := c.append(s.ids[slot], nil)
		if s.q8 {
			copy(c.i8At(ns), s.i8At(u))
			c.scale[ns] = s.scale[u]
		} else {
			copy(c.f32At(ns), s.f32At(u))
		}
	}
	return c
}

// clone returns a copy of the store that shares no memory with it.
func (s *store) clone() *store {
	c := &store{
		dim: s.dim, q8: s.q8, ndead: s.ndead,
		ids:   slices.Clone(s.ids),
		dead:  slices.Clone(s.dead),
		slots: maps.Clone(s.slots),
		scale: slices.Clone(s.scale),
	}
	for _, ch := range s.f32 {
		c.f32 = append(c.f32, slices.Clone(ch))
	}
	for _, ch := range s.i8 {
		c.i8 = append(c.i8, slices.Clone(ch))
	}
	return c
}

// bytes estimates the memory the store holds.
func (s *store) bytes() int64 {
	per := int64(4 * s.dim)
	if s.q8 {
		per = int64(s.dim + 4)
	}
	chunks := int64(len(s.f32) + len(s.i8))
	b := chunks * chunkSize * per
	for _, id := range s.ids {
		b += int64(len(id))
	}
	// Slice entries (string header, dead flag) and the id map (an entry,
	// its share of buckets and overhead, measured near 60 bytes).
	b += int64(cap(s.ids))*16 + int64(cap(s.dead)) + int64(len(s.slots))*60
	return b
}

// quantize writes v into q as int8 and returns the scale that restores it.
func quantize(q []int8, v []float32) float32 {
	if v == nil {
		return 0
	}
	var max float32
	for _, x := range v {
		if a := float32(math.Abs(float64(x))); a > max {
			max = a
		}
	}
	if max == 0 {
		clear(q)
		return 0
	}
	sc := max / 127
	inv := 1 / sc
	for i, x := range v {
		r := math.Round(float64(x * inv))
		if r > 127 {
			r = 127
		} else if r < -127 {
			r = -127
		}
		q[i] = int8(r)
	}
	return sc
}

// The dot products slice eight lanes at a time, so the compiler drops the
// bounds checks; with eight accumulators this is about 20 percent faster
// than indexing.

func dot(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3, s4, s5, s6, s7 float32
	for len(a) >= 8 {
		x, y := a[:8:8], b[:8:8]
		s0 += x[0] * y[0]
		s1 += x[1] * y[1]
		s2 += x[2] * y[2]
		s3 += x[3] * y[3]
		s4 += x[4] * y[4]
		s5 += x[5] * y[5]
		s6 += x[6] * y[6]
		s7 += x[7] * y[7]
		a, b = a[8:], b[8:]
	}
	for i := range a {
		s0 += a[i] * b[i]
	}
	return (s0 + s1) + (s2 + s3) + (s4 + s5) + (s6 + s7)
}

func dotF32I8(a []float32, b []int8) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3, s4, s5, s6, s7 float32
	for len(a) >= 8 {
		x, y := a[:8:8], b[:8:8]
		s0 += x[0] * float32(y[0])
		s1 += x[1] * float32(y[1])
		s2 += x[2] * float32(y[2])
		s3 += x[3] * float32(y[3])
		s4 += x[4] * float32(y[4])
		s5 += x[5] * float32(y[5])
		s6 += x[6] * float32(y[6])
		s7 += x[7] * float32(y[7])
		a, b = a[8:], b[8:]
	}
	for i := range a {
		s0 += a[i] * float32(b[i])
	}
	return (s0 + s1) + (s2 + s3) + (s4 + s5) + (s6 + s7)
}

func dotI8(a, b []int8) int32 {
	b = b[:len(a)]
	var s0, s1, s2, s3, s4, s5, s6, s7 int32
	for len(a) >= 8 {
		x, y := a[:8:8], b[:8:8]
		s0 += int32(x[0]) * int32(y[0])
		s1 += int32(x[1]) * int32(y[1])
		s2 += int32(x[2]) * int32(y[2])
		s3 += int32(x[3]) * int32(y[3])
		s4 += int32(x[4]) * int32(y[4])
		s5 += int32(x[5]) * int32(y[5])
		s6 += int32(x[6]) * int32(y[6])
		s7 += int32(x[7]) * int32(y[7])
		a, b = a[8:], b[8:]
	}
	for i := range a {
		s0 += int32(a[i]) * int32(b[i])
	}
	return (s0 + s1) + (s2 + s3) + (s4 + s5) + (s6 + s7)
}
