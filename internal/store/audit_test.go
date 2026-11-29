package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestAuditLog(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "ade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	alice := WithAuditActor(ctx, AuditActor{Kind: ActorUser, Name: "alice", IP: "192.0.2.1"})
	old := &AuditEntry{TS: time.Now().AddDate(-2, 0, 0), ActorKind: ActorSystem, Action: "workspace.discard", ProjectID: "p1"}
	if err := s.AddAudit(ctx, old); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		ctx                     context.Context
		action, object, project string
	}{
		{alice, "workspace.merge", "workspace:w1", "p1"},
		{alice, "credential.set", "credential:anthropic", ""},
		{ctx, "approval.decide", "approval:a1", "p2"},
	} {
		if err := s.Audit(c.ctx, c.action, c.object, c.project, map[string]string{"k": "v"}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ListAudit(ctx, AuditFilter{})
	if err != nil || len(all) != 4 || all[0].Action != "approval.decide" || all[0].ActorKind != ActorSystem || all[2].Actor != "alice" || all[2].IP != "192.0.2.1" {
		t.Fatalf("ListAudit = %v, %v", all, err)
	}
	if string(all[0].Details) != `{"k":"v"}` || string(all[3].Details) != "{}" {
		t.Errorf("details %s / %s", all[0].Details, all[3].Details)
	}
	for _, c := range []struct {
		f    AuditFilter
		want int
	}{
		{AuditFilter{ProjectIDs: []string{"p1"}}, 2},
		{AuditFilter{ProjectIDs: []string{}}, 0},
		{AuditFilter{Actor: "alice"}, 2},
		{AuditFilter{Action: "workspace."}, 2},
		{AuditFilter{Action: "workspace"}, 0},
		{AuditFilter{Action: "credential.set"}, 1},
		{AuditFilter{Since: time.Now().Add(-time.Hour)}, 3},
		{AuditFilter{Before: all[1].ID}, 2},
		{AuditFilter{Limit: 1}, 1},
	} {
		if got, err := s.ListAudit(ctx, c.f); err != nil || len(got) != c.want {
			t.Errorf("%+v: %d entries, %v; want %d", c.f, len(got), err, c.want)
		}
	}
	n, err := s.DeleteAuditBefore(ctx, time.Now().AddDate(-1, 0, 0))
	if err != nil || n != 1 {
		t.Fatalf("retention: %d, %v", n, err)
	}
}
