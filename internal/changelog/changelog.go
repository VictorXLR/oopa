// Package changelog keeps a repository's work history as one JSON file per change.
package changelog

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const dir = ".oopa/changes"
const maxEntryBytes = 16 << 10

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

type Entry struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Kind     string    `json:"kind"`
	Summary  string    `json:"summary"`
	Agent    string    `json:"agent,omitempty"`
	Details  string    `json:"details,omitempty"`
	Verified string    `json:"verified,omitempty"`
	Ref      string    `json:"ref,omitempty"`
}

func (e Entry) validate() error {
	if !idPattern.MatchString(e.ID) || e.Time.IsZero() {
		return errors.New("invalid entry ID or timestamp")
	}
	switch e.Kind {
	case "added", "changed", "fixed", "removed":
	default:
		return errors.New("kind must be added, changed, fixed, or removed")
	}
	if strings.TrimSpace(e.Summary) == "" {
		return errors.New("summary is required")
	}
	for _, field := range []struct {
		name, value string
		max         int
	}{
		{"summary", e.Summary, 240}, {"agent", e.Agent, 80}, {"details", e.Details, 500},
		{"verified", e.Verified, 240}, {"ref", e.Ref, 200},
	} {
		if !utf8.ValidString(field.value) || utf8.RuneCountInString(field.value) > field.max ||
			strings.ContainsFunc(field.value, func(r rune) bool {
				return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
			}) {
			return fmt.Errorf("%s must be one line of at most %d characters without control characters", field.name, field.max)
		}
	}
	return nil
}

func (e Entry) Filename() string { return path.Join(dir, e.ID+".json") }

// ensureDir refuses symlinked storage. All file operations remain inside root.
func ensureDir(root *os.Root, create bool) error {
	for _, name := range []string{".oopa", dir} {
		if create {
			if err := root.Mkdir(name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
		}
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s must be a directory, not a symlink or file", name)
		}
	}
	return nil
}

// Add publishes a complete fragment with a rename; concurrent writers use separate files.
func Add(root *os.Root, e Entry) (Entry, error) {
	var id [16]byte
	rand.Read(id[:])
	e.ID, e.Time = hex.EncodeToString(id[:]), time.Now().UTC()
	e.Summary = strings.TrimSpace(e.Summary)
	if err := e.validate(); err != nil {
		return Entry{}, err
	}
	if err := ensureDir(root, true); err != nil {
		return Entry{}, err
	}
	tmp := path.Join(dir, "."+e.ID+".tmp")
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return Entry{}, err
	}
	defer root.Remove(tmp)
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	writeErr := enc.Encode(e)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return Entry{}, err
	}
	if err := root.Rename(tmp, e.Filename()); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// Check validates every fragment without changing the working tree.
func Check(root *os.Root) (int, error) {
	count := 0
	var problems []error
	err := visit(root, func(name string, entry Entry, err error) error {
		if err != nil {
			problems = append(problems, fragmentError(name, err))
		} else {
			count++
		}
		return nil
	})
	return count, errors.Join(append(problems, err)...)
}

func fragmentError(name string, err error) error {
	return fmt.Errorf("%q: %w", name, err)
}

func List(root *os.Root) ([]Entry, error) {
	entries := []Entry{}
	err := visit(root, func(name string, entry Entry, err error) error {
		if err != nil {
			return fragmentError(name, err)
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Time.Equal(entries[j].Time) {
			return entries[i].ID < entries[j].ID
		}
		return entries[i].Time.After(entries[j].Time)
	})
	return entries, nil
}

func visit(root *os.Root, handle func(string, Entry, error) error) error {
	if err := ensureDir(root, false); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	files, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return err
	}
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		name := path.Join(dir, file.Name())
		entry, err := read(root, name, file)
		if err := handle(name, entry, err); err != nil {
			return err
		}
	}
	return nil
}

func read(root *os.Root, name string, file fs.DirEntry) (Entry, error) {
	var e Entry
	if !file.Type().IsRegular() {
		return e, errors.New("entry must be a regular file")
	}
	f, err := root.Open(name)
	if err != nil {
		return e, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxEntryBytes+1))
	if err != nil {
		return e, err
	}
	if len(b) > maxEntryBytes || !utf8.Valid(b) {
		return e, errors.New("entry is too large or not UTF-8")
	}
	if err := json.Unmarshal(b, &e); err != nil {
		return e, err
	}
	if e.Filename() != name {
		return e, errors.New("filename does not match entry ID")
	}
	return e, e.validate()
}

func Markdown(entries []Entry) string {
	var b strings.Builder
	b.WriteString("# Project changelog\n")
	if len(entries) == 0 {
		b.WriteString("\nNo changes recorded.\n")
	}
	escape := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\\", "\\\\",
		"`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "~", "\\~", "@", "&#64;")
	lastDay := ""
	for _, e := range entries {
		day := e.Time.UTC().Format(time.DateOnly)
		if day != lastDay {
			fmt.Fprintf(&b, "\n## %s\n\n", day)
			lastDay = day
		}
		fmt.Fprintf(&b, "- **%s**: %s\n", e.Kind, escape.Replace(e.Summary))
		for _, field := range []struct{ label, value string }{
			{"Details", e.Details}, {"Verified", e.Verified}, {"Agent", e.Agent}, {"Ref", e.Ref},
		} {
			if field.value != "" {
				fmt.Fprintf(&b, "  - %s: %s\n", field.label, escape.Replace(field.value))
			}
		}
	}
	return b.String()
}
