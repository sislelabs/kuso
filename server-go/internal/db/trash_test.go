package db

import (
	"context"
	"testing"
	"time"
)

// The bin shows who deleted an item by username, not by user id.
func TestTrash_DeletedByName(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.DB.Exec(`DELETE FROM "TrashItem"`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO "User" (id, username, email, password, "twoFaEnabled", "isActive", provider, "createdAt", "updatedAt")
		VALUES ('u-7f3a', 'alice', 'a@x', 'x', false, true, 'local', now(), now())`); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, it := range []TrashItem{
		{ID: "i1", Kind: "service", Project: "p", Name: "web", Namespace: "kuso", DeletedBy: "u-7f3a", DeletedAt: now, PurgeAt: now},
		{ID: "i2", Kind: "service", Project: "p", Name: "api", Namespace: "kuso", DeletedBy: "u-gone", DeletedAt: now.Add(-time.Minute), PurgeAt: now},
	} {
		if err := d.InsertTrashItem(ctx, &it); err != nil {
			t.Fatal(err)
		}
	}
	list, err := d.ListTrash(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].DeletedByName != "alice" || list[0].DeletedBy != "u-7f3a" || list[1].DeletedByName != "" {
		t.Fatalf("list = %+v", list)
	}
	it, err := d.GetTrashItem(ctx, "i1")
	if err != nil || it.DeletedByName != "alice" {
		t.Fatalf("get = %+v, %v", it, err)
	}
	due, err := d.DueTrash(ctx, now.Add(time.Second))
	if err != nil || len(due) != 2 {
		t.Fatalf("due = %+v, %v", due, err)
	}
}
