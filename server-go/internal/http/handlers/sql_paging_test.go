package handlers

import (
	"context"
	"database/sql"
	"os"
	"testing"
)

func testPGConn(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	conn, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// Sorting by a column with repeated values must still page through every row
// exactly once, whether or not the table has a primary key to break ties.
func TestQueryPage_ServesEveryRowOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := testPGConn(t)
	if _, err := db.Exec(`
		DROP SCHEMA IF EXISTS zz_page CASCADE;
		CREATE SCHEMA zz_page;
		CREATE TABLE zz_page.keyed (id int PRIMARY KEY, grp int);
		CREATE TABLE zz_page.composite (id int, grp int, PRIMARY KEY (grp, id));
		CREATE TABLE zz_page.nokey (id int, grp int);
		CREATE TABLE zz_page.parted (id int, grp int) PARTITION BY HASH (id);
		CREATE TABLE zz_page.parted0 PARTITION OF zz_page.parted FOR VALUES WITH (MODULUS 2, REMAINDER 0);
		CREATE TABLE zz_page.parted1 PARTITION OF zz_page.parted FOR VALUES WITH (MODULUS 2, REMAINDER 1);
		INSERT INTO zz_page.keyed SELECT i, i%3 FROM generate_series(1,1000) i;
		INSERT INTO zz_page.composite SELECT * FROM zz_page.keyed;
		INSERT INTO zz_page.nokey SELECT * FROM zz_page.keyed;
		INSERT INTO zz_page.parted SELECT * FROM zz_page.keyed`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP SCHEMA IF EXISTS zz_page CASCADE`) })
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	for _, table := range []string{"keyed", "composite", "nokey", "parted"} {
		cols, err := loadColumns(ctx, db, "zz_page", table)
		if err != nil {
			t.Fatal(err)
		}
		cs := newColSet([]string{"id", "grp"}, cols.PrimaryKey)
		for _, sort := range []struct{ by, dir string }{{"grp", "asc"}, {"grp", "desc"}, {"", ""}} {
			seen := map[int]bool{}
			for offset := 0; offset < 1000; offset += 100 {
				rows, err := queryPage(ctx, conn, cs, "zz_page", table, sort.by, sort.dir, 100, offset)
				if err != nil {
					t.Fatalf("%s by %q: %v", table, sort.by, err)
				}
				for rows.Next() {
					var id, grp int
					if err := rows.Scan(&id, &grp); err != nil {
						t.Fatal(err)
					}
					seen[id] = true
				}
				rows.Close()
			}
			if len(seen) != 1000 {
				t.Errorf("%s by %q %s: %d distinct rows over all pages, want 1000", table, sort.by, sort.dir, len(seen))
			}
		}
	}
}

// A database without a usable ctid must still serve the chosen sort.
func TestQueryPage_FallsBackWithoutCtid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := testPGConn(t)
	if _, err := db.Exec(`CREATE OR REPLACE VIEW zz_page_view AS SELECT i AS id, i%3 AS grp FROM generate_series(1,9) i`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP VIEW IF EXISTS zz_page_view`) })
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rows, err := queryPage(ctx, conn, newColSet([]string{"id", "grp"}, nil), "public", "zz_page_view", "grp", "asc", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	if n != 9 {
		t.Errorf("rows = %d, want 9", n)
	}
}

// The grid sends the displayed text back, so each value has to survive being
// written as it was shown.
func TestStringifyCell_RoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := testPGConn(t)
	if _, err := db.Exec(`DROP TABLE IF EXISTS zz_cells;
		CREATE TABLE zz_cells (id int PRIMARY KEY, raw bytea, opens time, late time, tz timetz);
		INSERT INTO zz_cells VALUES (1, '\x00ff10', '09:30', '24:00', '09:30:00.25+05:30')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP TABLE IF EXISTS zz_cells`) })
	out, _, err := runReadOnlyPGQuery(ctx, db, `SELECT raw, opens, late, tz FROM zz_cells`, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`\x00ff10`, "09:30:00", "24:00:00", "09:30:00.25+05:30"}
	for i, w := range want {
		if out.Rows[0][i] != w {
			t.Errorf("%s = %q, want %q", out.Columns[i], out.Rows[0][i], w)
		}
	}

	set := map[string]cellValue{
		"raw":   {Value: out.Rows[0][0] + "41"},
		"opens": {Value: "09:45:00"},
		"late":  {Value: out.Rows[0][2]},
		"tz":    {Value: out.Rows[0][3]},
	}
	cs := newColSet(nil, nil)
	cs.bytea = map[string]bool{"raw": true}
	if err := decodeByteaCells(cs, set); err != nil {
		t.Fatal(err)
	}
	if err := decodeByteaCells(cs, map[string]cellValue{"raw": {Value: `\x00f`}}); err == nil {
		t.Error("half a byte of hex was accepted")
	}
	q, args, err := buildUpdate("public", "zz_cells", set, map[string]cellValue{"id": {Value: 1}})
	if err != nil {
		t.Fatal(err)
	}
	row, _, err := updateExactlyOne(ctx, db, q, args)
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range []string{"1", `\x00ff1041`, "09:45:00", "24:00:00", "09:30:00.25+05:30"} {
		if row[i] != w {
			t.Errorf("stored column %d = %q, want %q", i, row[i], w)
		}
	}
	var hexed string
	if err := db.QueryRow(`SELECT encode(raw, 'hex') FROM zz_cells`).Scan(&hexed); err != nil || hexed != "00ff1041" {
		t.Errorf("stored bytes = %q (%v), want 00ff1041", hexed, err)
	}
}
