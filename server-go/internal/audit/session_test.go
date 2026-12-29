package audit

import (
	"bytes"
	"context"
	"testing"
	"time"

	"kuso/server/internal/actor"
)

// A row with no attribution hashes exactly as before migration 0022, so
// every chain written before it still verifies.
func TestRowHashUnchangedWithoutAttribution(t *testing.T) {
	t.Parallel()
	r := chainRecord{Chain: ChainRoutine, Seq: 3, Timestamp: time.Unix(1700000000, 0), Action: "x", User: "u"}
	before := rowHash(genesisHash, r)
	r.Session = "claude-code:abc"
	if bytes.Equal(before, rowHash(genesisHash, r)) {
		t.Fatal("the session is not part of the hash")
	}
	r.Session = ""
	if !bytes.Equal(before, rowHash(genesisHash, r)) {
		t.Fatal("an unattributed row's hash changed")
	}
}

func TestLogRecordsActorAndSessionsGroupThem(t *testing.T) {
	t.Parallel()
	d := openAuditTestDB(t)
	s := &Service{DB: d, Enabled: true}
	agentCtx := actor.With(context.Background(), actor.Resolve(true, "tok1", "claude-code:s1"))
	s.Log(agentCtx, Entry{User: "1", Action: "service.setEnv", Pipeline: "shop", App: "web", Message: "a"})
	s.Log(agentCtx, Entry{User: "1", Action: "addon.create", Pipeline: "blog", Message: "b"})
	s.Log(actor.With(context.Background(), actor.Resolve(false, "", "")), Entry{User: "1", Action: "project.update", Pipeline: "shop", Message: "human"})

	rows, err := s.GetForSession(context.Background(), "claude-code:s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Message != "a" || rows[0].ActorKind != actor.KindAgent || rows[0].TokenID != "tok1" || rows[0].Agent != "claude-code" {
		t.Fatalf("session rows = %+v", rows)
	}
	all, _, _, err := s.Get(context.Background(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if all[0].ActorKind != actor.KindHuman || all[0].Session != "" {
		t.Fatalf("human row = %+v", all[0])
	}
	list, err := s.ListSessions(context.Background(), "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Changes != 2 || list[0].Agent != "claude-code" || len(list[0].Projects) != 2 {
		t.Fatalf("sessions = %+v", list)
	}
	if mine, _ := s.ListSessions(context.Background(), "someone-else", "", 10); len(mine) != 0 {
		t.Fatalf("another user's sessions = %+v", mine)
	}
	if mine, _ := s.ListSessions(context.Background(), "", "tok1", 10); len(mine) != 1 {
		t.Fatalf("the token's own sessions = %+v", mine)
	}
	if other, _ := s.ListSessions(context.Background(), "", "tok2", 10); len(other) != 0 {
		t.Fatalf("another token's sessions = %+v", other)
	}
	mustVerify(t, s)
	if _, err := d.DB.Exec(`UPDATE "Audit" SET "session" = 'claude-code:other' WHERE "session" = 'claude-code:s1'`); err != nil {
		t.Fatal(err)
	}
	chainBreak(t, s, ChainRoutine)
}
