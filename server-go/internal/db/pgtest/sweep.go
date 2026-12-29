package pgtest

import (
	"database/sql"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/lib/pq"
)

var ownerPID = regexp.MustCompile(`_(?:run)?(\d+)(?:_|$)`)

// Sweep drops the databases under parent whose processes are all gone: a
// killed run drops nothing itself. Only for a server on this machine, where
// the process ids in the names mean something. Best effort.
func Sweep(admin *sql.DB, dsn, parent string) {
	if u, err := url.Parse(dsn); err != nil || !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname()) {
		return
	}
	rows, err := admin.Query(`SELECT datname FROM pg_database WHERE starts_with(datname, $1 || '_')`, parent)
	if err != nil {
		return
	}
	defer rows.Close()
	var dead []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil {
			return
		}
		if m := ownerPID.FindStringSubmatch(strings.TrimPrefix(name, parent)); m != nil && !alive(m[1]) {
			dead = append(dead, name)
		}
	}
	for _, name := range dead {
		// Another run may be sweeping too.
		_, _ = admin.Exec(`DROP DATABASE IF EXISTS ` + pq.QuoteIdentifier(name) + ` WITH (FORCE)`)
	}
}

func alive(pid string) bool {
	n, err := strconv.Atoi(pid)
	if err != nil {
		return true
	}
	p, err := os.FindProcess(n)
	return err == nil && p.Signal(syscall.Signal(0)) != os.ErrProcessDone
}
