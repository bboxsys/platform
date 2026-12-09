package admin

import (
	"math"
	"sort"
)

// The runs route answers the number of records that match its filters
// beside each page. Counting them by a walk costs a read of every record
// (seconds and hundreds of MiB at a million records), so the store keeps
// the counts: per combination of the filters' fields, with a ledger of
// when each count expires, by the minute of the records' expiry. The walk
// at the open (ai_usage_index.go) fills them; until it ends, CountRuns
// walks.

// runCombo is the fields AIRunQuery filters on, as a record has them.
type runCombo struct{ instance, host, account, model string }

func (c runCombo) matches(q AIRunQuery) bool {
	return (q.Instance == "" || q.Instance == c.instance) && (q.Host == "" || q.Host == c.host) &&
		(q.AccountID == "" || q.AccountID == c.account) && (q.Model == "" || q.Model == c.model)
}

// neverExpires is the ledger minute of a record stored without an expiry.
const neverExpires = math.MaxInt64

// runCountShare is how many records of one combination expire in a
// minute.
type runCountShare struct {
	combo int32
	n     int
}

// runCounts is the counts. Its methods need AIUsageStore.mu.
type runCounts struct {
	ids    map[runCombo]int32
	combos []runCombo
	live   []int // per combo id
	// minutes are the ledger's minutes (Unix seconds / 60 of the expiry),
	// ascending; ledger holds each one's shares.
	minutes []int64
	ledger  map[int64][]runCountShare
	// dead counts the combinations whose records have all expired;
	// strBytes is the bytes of the combinations' strings, shares the
	// shares in the ledger. They size the counts (size).
	dead     int
	strBytes int64
	shares   int64
}

// What one combination, one share and one ledger minute cost in memory,
// as size estimates it: the strings' headers, the map entries and the
// slices' slots.
const (
	runComboCost  = 192
	runShareCost  = 32
	runMinuteCost = 64
)

// size estimates the memory the counts hold, in bytes.
func (c *runCounts) size() int64 {
	return int64(len(c.combos))*runComboCost + c.strBytes + c.shares*runShareCost + int64(len(c.minutes))*runMinuteCost
}

func newRunCounts() *runCounts {
	return &runCounts{ids: map[runCombo]int32{}, ledger: map[int64][]runCountShare{}}
}

// expiryMinute is the ledger minute of a record that expires at the given
// Unix second; 0 is no expiry.
func expiryMinute(expiresAt uint64) int64 {
	if expiresAt == 0 || expiresAt > math.MaxInt64 {
		return neverExpires
	}
	return int64(expiresAt) / 60
}

// add counts n records of combo that expire in minute.
func (c *runCounts) add(combo runCombo, minute int64, n int) {
	id, ok := c.ids[combo]
	if !ok {
		id = int32(len(c.combos))
		c.ids[combo] = id
		c.combos = append(c.combos, combo)
		c.live = append(c.live, 0)
		c.strBytes += int64(len(combo.instance) + len(combo.host) + len(combo.account) + len(combo.model))
	} else if c.live[id] == 0 {
		c.dead--
	}
	c.live[id] += n
	shares, ok := c.ledger[minute]
	if !ok {
		i := sort.Search(len(c.minutes), func(i int) bool { return c.minutes[i] >= minute })
		c.minutes = append(c.minutes, 0)
		copy(c.minutes[i+1:], c.minutes[i:])
		c.minutes[i] = minute
	}
	for i := range shares {
		if shares[i].combo == id {
			shares[i].n += n
			c.ledger[minute] = shares
			return
		}
	}
	c.ledger[minute] = append(shares, runCountShare{combo: id, n: n})
	c.shares++
}

// merge adds o's counts to c.
func (c *runCounts) merge(o *runCounts) {
	for _, m := range o.minutes {
		for _, sh := range o.ledger[m] {
			c.add(o.combos[sh.combo], m, sh.n)
		}
	}
}

// expire drops the minutes whose records have all expired at the Unix
// second now. A minute's records go once the minute has ended, so a count
// may hold up to a minute of records that have just expired. Once half
// the combinations or more have no record left, they go too.
func (c *runCounts) expire(now int64) {
	n := 0
	for _, m := range c.minutes {
		if m == neverExpires || m >= now/60 {
			break
		}
		for _, sh := range c.ledger[m] {
			c.live[sh.combo] -= sh.n
			if c.live[sh.combo] == 0 {
				c.dead++
			}
		}
		c.shares -= int64(len(c.ledger[m]))
		delete(c.ledger, m)
		n++
	}
	c.minutes = c.minutes[n:]
	if n > 0 && c.dead > 0 && c.dead*2 >= len(c.combos) {
		c.compact()
	}
}

// compact drops the combinations without a record left, with their
// strings, and renumbers the rest. A combination with none has no share
// in the ledger.
func (c *runCounts) compact() {
	remap := make([]int32, len(c.combos))
	ids := make(map[runCombo]int32, len(c.combos)-c.dead)
	combos := make([]runCombo, 0, len(c.combos)-c.dead)
	live := make([]int, 0, len(c.combos)-c.dead)
	c.strBytes = 0
	for id, combo := range c.combos {
		if c.live[id] == 0 {
			remap[id] = -1
			continue
		}
		remap[id] = int32(len(combos))
		ids[combo] = int32(len(combos))
		combos = append(combos, combo)
		live = append(live, c.live[id])
		c.strBytes += int64(len(combo.instance) + len(combo.host) + len(combo.account) + len(combo.model))
	}
	for _, shares := range c.ledger {
		for i := range shares {
			shares[i].combo = remap[shares[i].combo]
		}
	}
	c.ids, c.combos, c.live, c.dead = ids, combos, live, 0
}

// count is how many held records match q.
func (c *runCounts) count(q AIRunQuery) int {
	total := 0
	for id, combo := range c.combos {
		if combo.matches(q) {
			total += c.live[id]
		}
	}
	return total
}
