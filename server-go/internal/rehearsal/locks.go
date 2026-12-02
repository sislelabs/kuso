package rehearsal

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"kuso/server/internal/db"
)

// maxLocks bounds the locks a result keeps, longest held first.
const maxLocks = 20

// lockSummary is what the sampler sidecars saw (releaserun's lock sampler
// script): every write-blocking table lock the hook held, how long from the
// first to the last sample that saw it, and the oldest open transaction.
type lockSummary struct {
	Locks      []db.RehearsalLock
	LongestTxS int
	Samples    int
}

func summarizeLocks(logs []string) lockSummary {
	type key struct{ table, mode string }
	type span struct{ first, last int64 }
	spans := map[key]*span{}
	var s lockSummary
	for _, log := range logs {
		for line := range strings.SplitSeq(log, "\n") {
			f := strings.Split(strings.TrimRight(line, "\r"), "\x1f")
			if len(f) != 6 {
				continue
			}
			at, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				continue
			}
			switch f[0] {
			case "T":
				s.Samples++
			case "L":
				if f[5] != "true" {
					continue
				}
				k := key{f[4], f[3]}
				if sp := spans[k]; sp == nil {
					spans[k] = &span{at, at}
				} else {
					sp.first, sp.last = min(sp.first, at), max(sp.last, at)
				}
			case "X":
				if age, err := strconv.Atoi(f[3]); err == nil {
					s.LongestTxS = max(s.LongestTxS, age)
				}
			}
		}
	}
	for k, sp := range spans {
		// One sample a second: a lock seen once was held for about a second.
		s.Locks = append(s.Locks, db.RehearsalLock{Table: k.table, Mode: k.mode, HeldSeconds: int(sp.last-sp.first) + 1})
	}
	slices.SortFunc(s.Locks, func(a, b db.RehearsalLock) int {
		return cmp.Or(b.HeldSeconds-a.HeldSeconds, strings.Compare(a.Table, b.Table), strings.Compare(a.Mode, b.Mode))
	})
	if len(s.Locks) > maxLocks {
		s.Locks = s.Locks[:maxLocks]
	}
	return s
}
