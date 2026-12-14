package changelog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testRoot(t *testing.T) (string, *os.Root) {
	t.Helper()
	cwd := t.TempDir()
	root, err := os.OpenRoot(cwd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return cwd, root
}

func TestConcurrentAddAndRead(t *testing.T) {
	_, root := testRoot(t)
	const writers = 24
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			_, err := Add(root, Entry{Kind: "fixed", Summary: fmt.Sprintf("Fix %d", i)})
			if err != nil {
				t.Error(err)
			}
		})
	}
	// A read while writes are still in flight must not see partial JSON.
	if _, err := List(root); err != nil {
		t.Error(err)
	}
	wg.Wait()
	entries, err := List(root)
	if err != nil || len(entries) != writers {
		t.Fatalf("got %d entries, want %d; %v", len(entries), writers, err)
	}
	ids := make(map[string]bool)
	for i, entry := range entries {
		if ids[entry.ID] || i > 0 && entry.Time.After(entries[i-1].Time) {
			t.Fatalf("duplicate or unsorted entry: %+v", entry)
		}
		ids[entry.ID] = true
	}
}

func TestRejectInvalidEntryWithoutCreatingStorage(t *testing.T) {
	_, root := testRoot(t)
	for _, entry := range []Entry{
		{Kind: "other", Summary: "bad kind"},
		{Kind: "changed", Summary: "   "},
		{Kind: "changed", Summary: "bad\nheading"},
		{Kind: "changed", Summary: strings.Repeat("x", 241)},
		{Kind: "changed", Summary: "ok", Agent: "bad\u202e"},
	} {
		if _, err := Add(root, entry); err == nil {
			t.Errorf("unexpectedly accepted %+v", entry)
		}
	}
	if _, err := root.Lstat(".oopa"); !os.IsNotExist(err) {
		t.Fatalf("invalid input must not create a directory: %v", err)
	}
	if entries, err := List(root); err != nil || entries == nil || len(entries) != 0 {
		t.Fatalf("empty project: %v, %v", entries, err)
	}
}

func TestListReportsCorruptFragment(t *testing.T) {
	cwd, root := testRoot(t)
	if err := os.MkdirAll(filepath.Join(cwd, dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, dir, "bad.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := List(root); err == nil || !strings.Contains(err.Error(), "bad.json") {
		t.Fatalf("expected path in error, got %v", err)
	}
}

func TestRejectSymlinkedStorage(t *testing.T) {
	cwd, root := testRoot(t)
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(cwd, ".oopa")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Add(root, Entry{Kind: "added", Summary: "test"}); err == nil {
		t.Fatal("followed symlink while writing")
	}
	if _, err := List(root); err == nil {
		t.Fatal("followed symlink while reading")
	}
	files, err := os.ReadDir(target)
	if err != nil || len(files) != 0 {
		t.Fatalf("outside folder changed: %v, %v", files, err)
	}
}

func TestMarkdownGroupsByUTCDateAndEscapesEntryText(t *testing.T) {
	timestamp := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)
	contents := Markdown([]Entry{
		{Time: timestamp, Kind: "fixed", Summary: "<tag> *x*", Agent: "codex", Verified: "go test ./..."},
		{Time: timestamp, Kind: "added", Summary: "Another"},
		{Time: timestamp.Add(-2 * time.Hour), Kind: "changed", Summary: "[docs](example.com)"},
	})
	if strings.Count(contents, "## 2026-12-13") != 1 || !strings.Contains(contents, "## 2026-12-12") {
		t.Fatalf("wrong groups: %s", contents)
	}
	for _, want := range []string{`&lt;tag&gt; \*x\*`, `\[docs\](example.com)`, "Verified: go test ./...", "Agent: codex"} {
		if !strings.Contains(contents, want) {
			t.Errorf("missing %q in %s", want, contents)
		}
	}
}

func TestEntryRoundTrip(t *testing.T) {
	_, root := testRoot(t)
	want, err := Add(root, Entry{
		Kind: "changed", Summary: " Trim summary ", Agent: "codex", Details: "why", Verified: "test", Ref: "#42",
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := root.ReadFile(want.Filename())
	if err != nil {
		t.Fatal(err)
	}
	var got Entry
	if err := json.Unmarshal(b, &got); err != nil || got != want || got.Summary != "Trim summary" {
		t.Fatalf("got %+v, want %+v: %v", got, want, err)
	}
}

func TestCheckReportsAllInvalidFragments(t *testing.T) {
	_, root := testRoot(t)
	if count, err := Check(root); count != 0 || err != nil {
		t.Fatalf("empty tree: got %d, %v", count, err)
	}
	if _, err := root.Lstat(".oopa"); !os.IsNotExist(err) {
		t.Fatalf("check must not create storage: %v", err)
	}
	if _, err := Add(root, Entry{Kind: "fixed", Summary: "Keep good entry"}); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"a.json":           "{",
		"b.json":           "{}",
		".in-progress.tmp": "{",
	} {
		if err := root.WriteFile(dir+"/"+name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	count, err := Check(root)
	if count != 1 || err == nil {
		t.Fatalf("got %d, %v, want one valid entry and errors", count, err)
	}
	got := err.Error()
	a, b := strings.Index(got, "a.json"), strings.Index(got, "b.json")
	if a < 0 || b <= a || strings.Contains(got, ".in-progress.tmp") {
		t.Fatalf("unexpected fragment diagnostics: %s", got)
	}
}
