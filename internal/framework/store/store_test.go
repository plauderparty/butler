// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/spaces"

	_ "github.com/plauderparty/butler/migrations"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	return New(app)
}

func TestFeatureSettingsUpsertAndScope(t *testing.T) {
	st := newTestStore(t)
	space := id.RoomID("!space:test")
	room := id.RoomID("!room:test")
	if _, ok, err := st.Get("probe", spaces.KindSpace, space); err != nil || ok {
		t.Fatalf("unexpected initial setting: ok=%v err=%v", ok, err)
	}
	if err := st.Set("probe", spaces.KindSpace, space, true, map[string]any{"x": 1}, id.UserID("@owner:test")); err != nil {
		t.Fatal(err)
	}
	if err := st.Set("probe", spaces.KindSpace, space, false, nil, id.UserID("@owner:test")); err != nil {
		t.Fatal(err)
	}
	if err := st.Set("other", spaces.KindRoom, room, true, nil, id.UserID("@owner:test")); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.Get("probe", spaces.KindSpace, space)
	if err != nil || !ok || got.Enabled {
		t.Fatalf("setting=%+v ok=%v err=%v", got, ok, err)
	}
	if got.ChangedBy != "@owner:test" || len(got.Config) == 0 {
		t.Fatalf("setting metadata lost: %+v", got)
	}
	all, err := st.List("probe")
	if err != nil || len(all) != 1 {
		t.Fatalf("list=%+v err=%v", all, err)
	}
	enabled, err := st.Enabled("other")
	if err != nil || len(enabled) != 1 || !enabled[0].Enabled {
		t.Fatalf("enabled=%+v err=%v", enabled, err)
	}
}

func TestPolicyStoreRoundTrip(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	room := id.RoomID("!room:test")
	if _, ok, err := st.GetPolicy(ctx, "probe", room); err != nil || ok {
		t.Fatalf("initial policy ok=%v err=%v", ok, err)
	}
	policy := Policy{
		Feature: "probe", RoomID: room, Allowed: true, Commands: []string{"show", "run"},
		Chat: "deny", ChangedBy: id.UserID("@owner:test"),
	}
	if err := st.SetPolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.GetPolicy(ctx, "probe", room)
	if err != nil || !ok || !got.Allowed || got.Chat != "deny" || len(got.Commands) != 2 {
		t.Fatalf("policy=%+v ok=%v err=%v", got, ok, err)
	}
	policy.Allowed = false
	policy.Commands = nil
	policy.Chat = "allow"
	if err := st.SetPolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	got, _, err = st.GetPolicy(ctx, "probe", room)
	if err != nil || got.Allowed || len(got.Commands) != 0 || got.Chat != "allow" {
		t.Fatalf("updated policy=%+v err=%v", got, err)
	}
	if list, err := st.ListPolicies(ctx, "probe"); err != nil || len(list) != 1 {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	if err := st.DeletePolicy(ctx, "probe", room); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.GetPolicy(ctx, "probe", room); err != nil || ok {
		t.Fatalf("deleted policy still present: ok=%v err=%v", ok, err)
	}
	if err := st.DeletePolicy(ctx, "probe", room); err != nil {
		t.Fatalf("idempotent delete failed: %v", err)
	}
}

func TestUpdateDocumentAndPolicyPreserveConcurrentFields(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	var doc struct {
		Count int  `json:"count"`
		Flag  bool `json:"flag"`
	}
	if err := st.UpdateDocument(ctx, "feature", "ns", "k", func(raw json.RawMessage, exists bool) (any, bool, error) {
		if exists {
			t.Fatal("update reported existing document for new key")
		}
		return map[string]any{"count": 1, "flag": false}, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateDocument(ctx, "feature", "ns", "k", func(raw json.RawMessage, exists bool) (any, bool, error) {
		if !exists || json.Unmarshal(raw, &doc) != nil {
			t.Fatalf("existing document malformed: %s", raw)
		}
		doc.Flag = true
		return doc, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateDocument(ctx, "feature", "ns", "k", func(raw json.RawMessage, exists bool) (any, bool, error) {
		doc.Count = 2
		return doc, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, _, _ := st.GetDocument(ctx, "feature", "ns", "k")
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Count != 2 || !doc.Flag {
		t.Fatalf("document = %+v err=%v", doc, err)
	}
	if deleted, err := st.DeleteDocumentIf(ctx, "feature", "ns", "k", func(json.RawMessage) (bool, error) {
		return false, nil
	}); err != nil || deleted {
		t.Fatalf("rejected conditional delete = %v, %v", deleted, err)
	}
	if _, ok, _ := st.GetDocument(ctx, "feature", "ns", "k"); !ok {
		t.Fatal("rejected conditional delete removed document")
	}
	if deleted, err := st.DeleteDocumentIf(ctx, "feature", "ns", "k", func(json.RawMessage) (bool, error) {
		return true, nil
	}); err != nil || !deleted {
		t.Fatalf("conditional delete = %v, %v", deleted, err)
	}

	room := id.RoomID("!room:test")
	initial := Policy{Feature: "probe", RoomID: room, Allowed: false, Chat: "inherit"}
	if _, err := st.UpdatePolicy(ctx, "probe", room, initial, func(policy *Policy) error {
		policy.Chat = "deny"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := st.UpdatePolicy(ctx, "probe", room, initial, func(policy *Policy) error {
		policy.Allowed = true
		policy.Commands = []string{"show"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.Allowed || updated.Chat != "deny" || len(updated.Commands) != 1 {
		t.Fatalf("updated policy = %+v", updated)
	}
}

func TestDocumentsAndJobsUsePocketBaseState(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.PutDocument(ctx, "feature", "ns", "k1", map[string]any{"value": "one"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutDocument(ctx, "feature", "ns", "k1", map[string]any{"value": "two"}); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Value string `json:"value"`
	}
	raw, ok, err := st.GetDocument(ctx, "feature", "ns", "k1")
	if err != nil || !ok {
		t.Fatalf("document missing: ok=%v err=%v", ok, err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Value != "two" {
		t.Fatalf("document=%+v err=%v", doc, err)
	}
	docs, err := st.ListDocuments(ctx, "feature", "ns")
	if err != nil || len(docs) != 1 || docs[0].Key != "k1" {
		t.Fatalf("documents=%+v err=%v", docs, err)
	}
	if err := st.DeleteDocument(ctx, "feature", "ns", "k1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.GetDocument(ctx, "feature", "ns", "k1"); err != nil || ok {
		t.Fatalf("document not deleted: ok=%v err=%v", ok, err)
	}

	q := st.Jobs("feature", "queue")
	if _, err := q.Enqueue(ctx, "key", map[string]any{"room": "!r:test"}, 0); err != nil {
		t.Fatal(err)
	}
	// Dedupe by (feature, queue, key).
	if _, err := q.Enqueue(ctx, "key", map[string]any{"room": "!other:test"}, 0); err != nil {
		t.Fatal(err)
	}
	jobs, err := q.List(ctx)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs=%+v err=%v", jobs, err)
	}
	due, err := q.Due(ctx, time.Now().Add(time.Second), 10)
	if err != nil || len(due) != 1 {
		t.Fatalf("due=%+v err=%v", due, err)
	}
	job := due[0]
	job.Status = "failed"
	job.Attempts = 1
	job.LastError = "temporary"
	job.NextAttemptAt = time.Now().Add(-time.Second)
	job.Result = []byte(`{"mode":"invite"}`)
	if err := q.Save(ctx, job); err != nil {
		t.Fatal(err)
	}
	due, err = q.Due(ctx, time.Now(), 10)
	if err != nil || len(due) != 1 || due[0].Status != "failed" || due[0].Attempts != 1 {
		t.Fatalf("updated due=%+v err=%v", due, err)
	}
	if err := q.Delete(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if jobs, err := q.List(ctx); err != nil || len(jobs) != 0 {
		t.Fatalf("jobs after delete=%+v err=%v", jobs, err)
	}
}
