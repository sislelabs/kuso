package db

import (
	"context"
	"testing"
	"time"
)

func TestListImageDeploysSince(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i, r := range []Revision{
		{ID: "old", Kind: "service", Name: "web", Snapshot: []byte(`{"patch":{"image":{"tag":"0"}}}`), CreatedAt: now.Add(-48 * time.Hour)},
		{ID: "img", Kind: "service", Name: "web", Snapshot: []byte(`{"patch":{"image":{"repository":"nginx","tag":"1.28"}}}`), CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "env", Kind: "environment", Name: "web-staging", Snapshot: []byte(`{"op":"environment.image","service":"web","env":"staging","image":{"tag":"1.29"}}`), CreatedAt: now.Add(-time.Hour)},
		{ID: "cfg", Kind: "service", Name: "web", Snapshot: []byte(`{"patch":{"port":80}}`), CreatedAt: now},
		{ID: "add", Kind: "addon", Name: "db", Snapshot: []byte(`{"patch":{"image":{"tag":"x"}}}`), CreatedAt: now},
	} {
		r.Project = "shop"
		if err := d.InsertRevision(ctx, r); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
	}
	got, err := d.ListImageDeploysSince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Tag != "1.29" || got[0].Service != "web" || got[1].Tag != "1.28" {
		t.Fatalf("deploys = %+v", got)
	}
}

func TestServiceRenames(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, r := range []Revision{
		{ID: "2", Project: "shop", Name: "site", Snapshot: []byte(`{"op":"service.rename","informational":true,"from":"api"}`), CreatedAt: now},
		{ID: "1", Project: "shop", Name: "api", Snapshot: []byte(`{"op":"service.rename","informational":true,"from":"web"}`), CreatedAt: now.Add(-time.Hour)},
		{ID: "3", Project: "shop", Name: "api", Snapshot: []byte(`{"patch":{"port":80}}`), CreatedAt: now},
		{ID: "4", Project: "other", Name: "b", Snapshot: []byte(`{"op":"service.rename","from":"a"}`), CreatedAt: now},
	} {
		r.Kind = "service"
		if err := d.InsertRevision(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.ServiceRenames(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].From != "web" || got[0].To != "api" || got[1].From != "api" || got[1].To != "site" || !got[1].At.Equal(now) {
		t.Fatalf("renames = %+v", got)
	}
}
