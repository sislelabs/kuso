package db

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
)

// CON-11: replicas booting together on an empty database race on the
// baseline's CREATE ... IF NOT EXISTS; none of them may exit.
func TestOpen_ConcurrentFirstBoot(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN unset")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	u, err := url.Parse(dsn)
	if err != nil || u.Path == "" {
		t.Skip("needs a URL DSN")
	}
	for round := 0; round < 2; round++ {
		name := fmt.Sprintf("boot_race_%d_%d", os.Getpid(), round)
		if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + name
		var wg sync.WaitGroup
		for i := 0; i < 3; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				d, err := Open(u.String())
				if err != nil {
					t.Errorf("round %d: %v", round, err)
					return
				}
				_ = d.Close()
			}()
		}
		wg.Wait()
		if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	}
}
