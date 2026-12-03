// Searchable log storage types. The actual storage methods live on
// *LogDB in log_db.go after the v0.7.17 split — see the package
// comment there for the rationale. This file keeps only the shared
// row + request structs so callers across the codebase don't have to
// chase a moved import.

package db

import "time"

type LogLine struct {
	ID      int64     `json:"id"`
	Ts      time.Time `json:"ts"`
	Pod     string    `json:"pod"`
	Project string    `json:"project,omitempty"`
	Service string    `json:"service,omitempty"`
	Env     string    `json:"env,omitempty"`
	Line    string    `json:"line"`
}

// SearchLogsRequest is the wire shape — every field optional except
// project + service (which gate access at the handler layer).
type SearchLogsRequest struct {
	Project string
	Service string
	Env     string
	Query   string // substring; empty means "no text filter"
	// Queries are more substrings, ORed with Query: a line matching any
	// of them is returned.
	Queries []string
	Since   time.Time // inclusive; zero = no lower bound
	Until   time.Time // exclusive; zero = no upper bound
	Limit   int
	// BeforeID is a keyset cursor: return only rows older than this id.
	// Zero means "start at the newest". Paging on the primary key
	// rather than OFFSET keeps pages stable while the shipper inserts
	// at the head — with OFFSET, every new line shifts the window and
	// the reader sees duplicated or skipped lines as they scroll back.
	BeforeID int64
	// AfterID is the forward cursor: return only rows newer than this id,
	// oldest-first, so a reader can fetch the lines right after an anchor
	// ("view in context"). Ignored when BeforeID is set.
	AfterID int64
}
