package tools

import (
	"path/filepath"
	"testing"
)

func TestJournalRefusesSecondWriterUntilClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	first, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := OpenJournal(path)
	if err == nil {
		second.Close()
		first.Close()
		t.Fatal("two writers opened the same audit journal")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
}
