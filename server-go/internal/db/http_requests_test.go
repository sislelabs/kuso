package db

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestHTTPRequests(t *testing.T) {
	t.Parallel()
	d := openTestDB(t).AsLogDB()
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `TRUNCATE "HttpRequest" RESTART IDENTITY`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	row := func(project, service, env, method, path string, status int, ms int64, age time.Duration) HTTPRequest {
		return HTTPRequest{Ts: now.Add(-age), Project: project, Service: project + "-" + service, Env: env, Pod: "tr-1",
			Host: "h.io", Method: method, Path: path, Status: status, DurationMs: ms, Bytes: 7}
	}
	rows := []HTTPRequest{
		row("alpha", "web", "production", "GET", "/a", 200, 5, 10*24*time.Hour),
		row("alpha", "web", "production", "GET", "/users_1", 500, 20, 3*time.Hour),
		row("alpha", "web", "staging", "POST", "/usersX1", 404, 3000, 2*time.Hour),
		row("alpha", "api", "production", "GET", "/a", 502, 1, time.Hour),
		row("beta", "web", "production", "GET", "/a", 500, 1, 0),
		// Its Traefik pod's log was read late.
		row("gamma", "web", "production", "GET", "/new", 500, 1, time.Minute),
		row("gamma", "web", "production", "GET", "/late", 500, 1, time.Hour),
	}
	if err := d.InsertHTTPRequests(ctx, rows); err != nil {
		t.Fatal(err)
	}
	ids := func(q HTTPRequestQuery) []int64 {
		t.Helper()
		got, err := d.SearchHTTPRequests(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := []int64{}
		for _, r := range got {
			out = append(out, r.ID)
		}
		return out
	}
	counts, err := d.CountServerErrors(ctx, "alpha", "alpha-web", "production", now.Add(-24*time.Hour), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if at := now.Add(-3*time.Hour).Unix() / 60 * 60; !reflect.DeepEqual(counts, map[int64]int{at: 1}) {
		t.Errorf("server errors %v, want one at %d", counts, at)
	}
	for name, c := range map[string]struct {
		q    HTTPRequestQuery
		want []int64
	}{
		"project":        {HTTPRequestQuery{Project: "alpha"}, []int64{4, 3, 2, 1}},
		"no project":     {HTTPRequestQuery{}, []int64{}},
		"service":        {HTTPRequestQuery{Project: "alpha", Service: "alpha-web"}, []int64{3, 2, 1}},
		"foreign":        {HTTPRequestQuery{Project: "alpha", Service: "beta-web"}, []int64{}},
		"env":            {HTTPRequestQuery{Project: "alpha", Env: "staging"}, []int64{3}},
		"status":         {HTTPRequestQuery{Project: "alpha", Status: []StatusRange{{500, 599}, {404, 404}}}, []int64{4, 3, 2}},
		"method":         {HTTPRequestQuery{Project: "alpha", Method: "post"}, []int64{3}},
		"path literal _": {HTTPRequestQuery{Project: "alpha", Path: "users_"}, []int64{2}},
		"duration":       {HTTPRequestQuery{Project: "alpha", MinMs: 10, MaxMs: 100}, []int64{2}},
		"window":         {HTTPRequestQuery{Project: "alpha", Since: now.Add(-150 * time.Minute), Until: now.Add(-90 * time.Minute)}, []int64{3}},
		"page":           {HTTPRequestQuery{Project: "alpha", BeforeID: 4, Limit: 2}, []int64{3, 2}},
		"late row":       {HTTPRequestQuery{Project: "gamma"}, []int64{6, 7}},
		"late row, page": {HTTPRequestQuery{Project: "gamma", BeforeID: 6}, []int64{7}},
	} {
		if got := ids(c.q); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if ts, err := d.LatestHTTPRequestTs(ctx, "tr-1", now.Add(-time.Minute)); err != nil || !ts.Equal(now) {
		t.Errorf("latest = %v, %v; want %v", ts, err, now)
	}
	if ts, err := d.LatestHTTPRequestTs(ctx, "tr-2", now.Add(-time.Minute)); err != nil || !ts.IsZero() {
		t.Errorf("latest of another pod = %v, %v", ts, err)
	}
	if _, err := d.ExecContext(ctx, `ANALYZE "HttpRequest"`); err != nil {
		t.Fatal(err)
	}
	if _, perRow, err := d.HTTPRequestStorage(ctx); err != nil || perRow <= 0 {
		t.Errorf("storage per row %v, %v", perRow, err)
	}
	if n, err := d.PruneHTTPRequestsOlderThan(ctx, now.Add(-7*24*time.Hour), 100); err != nil || n != 1 {
		t.Errorf("retention prune = %d, %v", n, err)
	}
	if n, err := d.PruneOldestHTTPRequests(ctx, 2); err != nil || n != 2 {
		t.Errorf("budget prune = %d, %v", n, err)
	}
	if got := ids(HTTPRequestQuery{Project: "alpha"}); !reflect.DeepEqual(got, []int64{4}) {
		t.Errorf("left %v, want [4]", got)
	}
}

// A failed batch leaves nothing behind: the caller sends all of it again.
func TestInsertHTTPRequests_AllOrNothing(t *testing.T) {
	t.Parallel()
	d := openTestDB(t).AsLogDB()
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "HttpRequest"`); err != nil {
		t.Fatal(err)
	}
	rows := make([]HTTPRequest, httpRequestBatch+1)
	for i := range rows {
		rows[i] = HTTPRequest{Ts: time.Now(), Project: "alpha", Path: "/"}
	}
	rows[httpRequestBatch].Path = "\x00"
	if err := d.InsertHTTPRequests(t.Context(), rows); err == nil {
		t.Fatal("a row Postgres can't store was accepted")
	}
	var n int
	if err := d.QueryRowContext(t.Context(), `SELECT count(*) FROM "HttpRequest"`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows of the failed batch are stored (%v)", n, err)
	}
}
