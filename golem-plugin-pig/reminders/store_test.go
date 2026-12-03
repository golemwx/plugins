package reminders

import (
	"testing"
	"time"
)

func TestStorePersistsAndRestrictsCancellation(t *testing.T) {
	root := t.TempDir()
	store, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	item, err := store.Add("alice", "该睡觉了", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Add() error = %v", err)
	}
	reopened, err := NewStore(root)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if got := reopened.List("alice"); len(got) != 1 || got[0].ID != item.ID {
		t.Fatalf("List() = %+v, want the persisted reminder", got)
	}
	if cancelled, err := reopened.Cancel(item.ID, "bob"); err != nil || cancelled {
		t.Fatal("Cancel() allowed another user to cancel this reminder")
	}
	if cancelled, err := reopened.Cancel(item.ID, "alice"); err != nil || !cancelled || len(reopened.List("alice")) != 0 {
		t.Fatal("Cancel() did not remove the owner's reminder")
	}
}

func TestStoreRetryEventuallyMarksFailure(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	item, err := store.Add("alice", "到点提醒", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for range MaxSendAttempts {
		if err := store.Retry(item.ID, time.Now()); err != nil {
			t.Fatalf("Retry() error = %v", err)
		}
	}
	items := store.List("alice")
	if len(items) != 1 || !items[0].Failed || items[0].Attempts != MaxSendAttempts {
		t.Fatalf("failed reminder = %+v", items)
	}
	if due := store.Due(time.Now().Add(2 * time.Hour)); len(due) != 0 {
		t.Fatalf("failed reminder became sendable again: %+v", due)
	}
}
