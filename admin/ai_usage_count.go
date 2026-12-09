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
// without a filter counts the keys, and with one waits for it (fillWait).

// runCombo is the fields AIRunQuery filters on, as a record has them.
type runCombo struct{ instance, host, account, model string }

// runOverflow is the combination that counts the records of a new
// combination over the counts' bound (runCounts.add): it matches no
// filter, so a filtered count walks while it holds a record.
var runOverflow = runCombo{usageOverflow, usageOverflow, usageOverflow, usageOverflow}

func (c runCombo) bytes() int64 {
	return int64(len(c.instance) + len(c.host) + len(c.account) + len(c.model))
}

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
	// owners is the sender that made each combination; senderBytes what
	// each sender's combinations cost, as size estimates it.
	owners      []string
	senderBytes map[string]int64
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
	return &runCounts{ids: map[runCombo]int32{}, ledger: map[int64][]runCountShare{}, senderBytes: map[string]int64{}}
}

// expiryMinute is the ledger minute of a record that expires at the given
// Unix second; 0 is no expiry.
func expiryMinute(expiresAt uint64) int64 {
	if expiresAt == 0 || expiresAt > math.MaxInt64 {
		return neverExpires
	}
	return int64(expiresAt) / 60
}

// add counts n records of combo, from sender, that expire in minute. A
// combination it does not hold yet is counted under runOverflow instead
// when full is set or the sender's combinations already cost share bytes
// (share 0: no share).
func (c *runCounts) add(combo runCombo, sender string, minute int64, n int, full bool, share int64) {
	id, ok := c.ids[combo]
	if !ok && combo != runOverflow {
		cost := runComboCost + combo.bytes()
		if full || (share > 0 && c.senderBytes[sender]+cost > share) {
			combo, sender = runOverflow, ""
			id, ok = c.ids[combo]
		}
	}
	if !ok {
		id = int32(len(c.combos))
		c.ids[combo] = id
		c.combos = append(c.combos, combo)
		c.live = append(c.live, 0)
		c.owners = append(c.owners, sender)
		c.strBytes += combo.bytes()
		c.senderBytes[sender] += runComboCost + combo.bytes()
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

// overflows reports whether a combination c does not hold yet is counted
// under runOverflow instead: when full is set or the sender's combinations
// already cost share bytes (share 0: no share).
func (c *runCounts) overflows(combo runCombo, sender string, full bool, share int64) bool {
	if _, ok := c.ids[combo]; ok || combo == runOverflow {
		return false
	}
	cost := runComboCost + combo.bytes()
	return full || (share > 0 && c.senderBytes[sender]+cost > share)
}

// merge adds o's counts to c, with no bound: o was bounded as it was
// filled.
func (c *runCounts) merge(o *runCounts) {
	for _, m := range o.minutes {
		for _, sh := range o.ledger[m] {
			c.add(o.combos[sh.combo], o.owners[sh.combo], m, sh.n, false, 0)
		}
	}
}

// overflowing reports whether a record counted under runOverflow is still
// held: a count with a filter is not exact while one is.
func (c *runCounts) overflowing() bool {
	id, ok := c.ids[runOverflow]
	return ok && c.live[id] > 0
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
	owners := make([]string, 0, len(c.combos)-c.dead)
	c.strBytes = 0
	c.senderBytes = map[string]int64{}
	for id, combo := range c.combos {
		if c.live[id] == 0 {
			remap[id] = -1
			continue
		}
		remap[id] = int32(len(combos))
		ids[combo] = int32(len(combos))
		combos = append(combos, combo)
		live = append(live, c.live[id])
		owners = append(owners, c.owners[id])
		c.strBytes += combo.bytes()
		c.senderBytes[c.owners[id]] += runComboCost + combo.bytes()
	}
	for _, shares := range c.ledger {
		for i := range shares {
			shares[i].combo = remap[shares[i].combo]
		}
	}
	c.ids, c.combos, c.live, c.owners, c.dead = ids, combos, live, owners, 0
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
