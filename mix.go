package ultron

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// Mix is a set of weighted Attackers. The weights decide the share of each
// Attacker in the total load; the load level itself (Concurrency or Arrival
// Rate) is set by the Plan and applies to the whole Mix.
type Mix struct {
	entries []mixEntry
}

type mixEntry struct {
	attacker Attacker
	name     string
	weight   uint32
}

// NewMix returns an empty Mix.
func NewMix() *Mix {
	return &Mix{}
}

// Add puts an Attacker into the Mix with the given weight.
func (m *Mix) Add(a Attacker, weight uint32) {
	entry := mixEntry{attacker: a, weight: weight}
	if a != nil {
		entry.name = a.Name()
	}
	m.entries = append(m.entries, entry)
}

func (m *Mix) validate() error {
	if m == nil || len(m.entries) == 0 {
		return errors.New("ultron: the Mix has no Attacker")
	}
	seen := make(map[string]bool, len(m.entries))
	for i, e := range m.entries {
		switch {
		case e.attacker == nil:
			return fmt.Errorf("ultron: Attacker #%d of the Mix is nil", i)
		case e.weight == 0:
			return fmt.Errorf("ultron: Attacker %q has weight 0", e.name)
		case seen[e.name]:
			return fmt.Errorf("ultron: the Mix has two Attackers named %q", e.name)
		}
		seen[e.name] = true
	}
	return nil
}

// names returns the names of the Attackers in Mix order.
func (m *Mix) names() []string {
	out := make([]string, 0, len(m.entries))
	for _, e := range m.entries {
		out = append(out, e.name)
	}
	return out
}

// fingerprint summarizes the Attacker names and weights of the Mix, in
// order: every Worker of a Run must have the same.
func (m *Mix) fingerprint() string {
	h := sha256.New()
	for _, e := range m.entries {
		fmt.Fprintf(h, "%q:%d\n", e.name, e.weight)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// sequence lays the Attackers out in one weighted cycle using smooth weighted
// round-robin, so that every Attacker appears exactly weight/gcd times and the
// appearances are spread evenly.
func (m *Mix) sequence() []*mixEntry {
	g := uint32(0)
	for _, e := range m.entries {
		g = gcd(g, e.weight)
	}
	var total int64
	weights := make([]int64, len(m.entries))
	for i, e := range m.entries {
		weights[i] = int64(e.weight / g)
		total += weights[i]
	}
	current := make([]int64, len(m.entries))
	seq := make([]*mixEntry, 0, total)
	for range total {
		best := 0
		for i := range current {
			current[i] += weights[i]
			if current[i] > current[best] {
				best = i
			}
		}
		current[best] -= total
		seq = append(seq, &m.entries[best])
	}
	return seq
}

func gcd(a, b uint32) uint32 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// mixCursor picks Attackers for one Virtual User. Each Virtual User walks the
// shared weighted cycle from its own starting point, so picking needs no
// coordination between Virtual Users.
type mixCursor struct {
	seq []*mixEntry
	pos int
}

func newMixCursor(seq []*mixEntry, start int) *mixCursor {
	return &mixCursor{seq: seq, pos: start % len(seq)}
}

// peek returns the Attacker next would return, without moving on.
func (c *mixCursor) peek() *mixEntry {
	return c.seq[c.pos]
}

func (c *mixCursor) next() *mixEntry {
	e := c.seq[c.pos]
	c.pos++
	if c.pos == len(c.seq) {
		c.pos = 0
	}
	return e
}
