package handlers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
)

func TestAuditVerifyAuthAndReport(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	if _, err := d.DB.Exec(`UPDATE "AuditChainHead" SET "seq" = 0, "hash" = decode(repeat('00', 32), 'hex'), "floorSeq" = 1`); err != nil {
		t.Fatal(err)
	}
	svc := &audit.Service{DB: d, Enabled: true}
	svc.Log(context.Background(), audit.Entry{Severity: "warn", Action: "token.create", Message: "m"})
	svc.Log(context.Background(), audit.Entry{Action: "service.restart", Message: "m"})

	r := chi.NewRouter()
	(&AuditHandler{Svc: svc, DB: d, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Mount(r)

	viewer := &auth.Claims{UserID: "u2", Permissions: []string{string(auth.PermProjectRead)}}
	if rr := auditDo(t, r, viewer, http.MethodGet, "/api/audit/verify", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("non-admin verify = %d, want 403", rr.Code)
	}
	admin := &auth.Claims{UserID: "u1", Permissions: []string{string(auth.PermSettingsAdmin)}}
	rr := auditDo(t, r, admin, http.MethodGet, "/api/audit/verify", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("admin verify = %d: %s", rr.Code, rr.Body)
	}
	var rep audit.VerifyReport
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.OK || len(rep.Chains) != 2 || rep.Chains[0].HeadSeq != 1 || rep.Chains[1].HeadSeq != 1 {
		t.Fatalf("report = %+v", rep)
	}

	if rr := auditDo(t, r, admin, http.MethodGet, "/api/audit/verify?chain=security&seq=1&hash=zz", ""); rr.Code != http.StatusBadRequest {
		t.Fatalf("malformed checkpoint = %d, want 400", rr.Code)
	}
	cp := "/api/audit/verify?chain=security&seq=1&hash=" + rep.Chains[0].HeadHash
	rr = auditDo(t, r, admin, http.MethodGet, cp, "")
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil || rr.Code != http.StatusOK || rep.Checkpoint == nil || !rep.Checkpoint.OK {
		t.Fatalf("checkpoint verify = %d %s", rr.Code, rr.Body)
	}
}

func TestAuditList_NamesTheActorForAViewer(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	seedUserWithProjectRole(t, d, "viewer", "shop", db.ProjectRoleViewer)
	if _, err := d.ExecContext(ctx, `
INSERT INTO "User" (id, username, email, password, "twoFaEnabled", "isActive", provider, image, "createdAt", "updatedAt")
VALUES ('cm1teammate', 'ana', 'ana@secret.example', 'h', false, true, 'local', 'https://img/ana.png', NOW(), NOW())`); err != nil {
		t.Fatal(err)
	}
	svc := &audit.Service{DB: d, Enabled: true}
	svc.Log(ctx, audit.Entry{User: "cm1teammate", Action: "service.restart", Pipeline: "shop", App: "web", Phase: "production", Message: "m"})
	seedUserNoGroup(t, d, "cm1bo")
	if _, err := d.ExecContext(ctx, `UPDATE "User" SET username = 'bo' WHERE id = 'cm1bo'`); err != nil {
		t.Fatal(err)
	}
	svc.Log(ctx, audit.Entry{User: "bo", Action: "service.terminal", Pipeline: "shop", App: "web", Phase: "production", Message: "m"})
	svc.Log(ctx, audit.Entry{User: "ana", Action: "service.terminal", Pipeline: "shop", App: "web", Phase: "production", Message: "m"})
	svc.Log(ctx, audit.Entry{User: "gone-user", Action: "service.restart", Pipeline: "shop", App: "web", Phase: "production", Message: "m"})

	r := chi.NewRouter()
	(&AuditHandler{Svc: svc, DB: d, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Mount(r)
	viewer := &auth.Claims{UserID: "viewer", Permissions: []string{string(auth.PermProjectRead)}}
	for _, path := range []string{"/api/audit?project=shop", "/api/audit/app/shop/*/web"} {
		rr := auditDo(t, r, viewer, http.MethodGet, path, "")
		if rr.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", path, rr.Code, rr.Body)
		}
		if strings.Contains(rr.Body.String(), "secret.example") {
			t.Fatalf("%s leaks an email: %s", path, rr.Body)
		}
		var resp struct {
			Audit []struct {
				User      string `json:"user"`
				UserName  string `json:"userName"`
				UserImage string `json:"userImage"`
			} `json:"audit"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		names := map[string]string{}
		for _, row := range resp.Audit {
			names[row.User] = row.UserName
			if row.User == "cm1teammate" && row.UserImage != "https://img/ana.png" {
				t.Fatalf("%s: image = %q", path, row.UserImage)
			}
		}
		if names["cm1teammate"] != "ana" || names["ana"] != "ana" || names["bo"] != "bo" || names["gone-user"] != "" || len(names) != 4 {
			t.Fatalf("%s: names = %v", path, names)
		}
	}
}
