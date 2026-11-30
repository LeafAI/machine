package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSyncJournalGateCancellationAndScope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	first, e := openSyncJournal(ctx, "LeafAI/test", false)
	if e != nil {
		t.Fatal(e)
	}
	defer first.close()
	if e = first.set("F1", "42"); e != nil {
		t.Fatal(e)
	}
	wait, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if j, e := openSyncJournal(wait, "leafai/TEST", true); e == nil {
		j.close()
		t.Fatal("same-key dry run bypassed the journal lock")
	} else if githubErrorDetails(e, "").Code != "cancelled" {
		t.Fatal(e)
	}
	other, e := openSyncJournal(ctx, "LeafAI/other", false)
	if e != nil {
		t.Fatal("unrelated scope blocked:", e)
	}
	other.close()
	first.close()
	next, e := openSyncJournal(ctx, "leafai/test", true)
	if e != nil {
		t.Fatal(e)
	}
	if next.states["F1"] != "42" {
		t.Fatal("committed journal state missing")
	}
	next.close()
	syncJournalGates.Lock()
	defer syncJournalGates.Unlock()
	if len(syncJournalGates.gates) != 0 {
		t.Fatal("journal gates leaked")
	}
}

func TestSyncJournalGateReleasesAfterFailureAndDryRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ctx := context.Background()
	j, e := openSyncJournal(ctx, "LeafAI/test", true)
	if e != nil {
		t.Fatal(e)
	}
	j.close()
	if _, e = os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(e) {
		t.Fatal("dry run wrote journal directory")
	}
	dir := filepath.Join(home, ".config", "machine-github-sync")
	if e = os.MkdirAll(dir, 0755); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(dir, 0755); e != nil {
		t.Fatal(e)
	}
	if j, e = openSyncJournal(ctx, "LeafAI/test", false); e == nil {
		j.close()
		t.Fatal("insecure journal accepted")
	}
	if e = os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	j, e = openSyncJournal(wait, "LeafAI/test", false)
	if e != nil {
		t.Fatal("gate was not released after failure:", e)
	}
	j.close()
}
