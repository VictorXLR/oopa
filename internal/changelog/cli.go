package changelog

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// Run handles a changelog command without initializing the todo store or model.
func Run(args []string, stdout, stderr io.Writer) error {
	const usage = "Usage: oopa changelog <add|log|check> [flags]\nRun a command with -h for options."
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}
	command := args[0]
	flags := flag.NewFlagSet("oopa changelog "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	var entry Entry
	var asJSON bool
	var limit int
	switch command {
	case "add":
		flags.StringVar(&entry.Kind, "kind", "changed", "added, changed, fixed, or removed")
		flags.StringVar(&entry.Summary, "summary", "", "required one-line summary")
		flags.StringVar(&entry.Agent, "agent", "", "agent or contributor name")
		flags.StringVar(&entry.Details, "details", "", "one-line reason or handoff")
		flags.StringVar(&entry.Verified, "verified", "", "checks actually run, or what is unverified")
		flags.StringVar(&entry.Ref, "ref", "", "related commit, PR, or issue")
	case "log":
		flags.BoolVar(&asJSON, "json", false, "output JSON instead of Markdown")
		flags.IntVar(&limit, "limit", 0, "show at most N of the newest changes (0 for all)")
	case "check":
		flags.BoolVar(&asJSON, "json", false, "output a machine-readable validation report")
	default:
		return fmt.Errorf("unknown changelog command %q (try add, log, or check)", command)
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments; use -h for flags")
	}
	if limit < 0 {
		return errors.New("limit must be nonnegative")
	}
	rootPath, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return fmt.Errorf("changelog requires Git and a working tree: %w", err)
	}
	root, err := os.OpenRoot(strings.TrimSuffix(string(rootPath), "\n"))
	if err != nil {
		return err
	}
	defer root.Close()
	if command == "add" {
		saved, err := Add(root, entry)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(struct {
			Entry
			File string `json:"file"`
		}{saved, saved.Filename()})
	}
	if command == "check" {
		count, err := Check(root)
		if asJSON {
			report := struct {
				OK     bool     `json:"ok"`
				Valid  int      `json:"valid"`
				Errors []string `json:"errors"`
			}{err == nil, count, []string{}}
			if err != nil {
				var joined interface{ Unwrap() []error }
				problems := []error{err}
				if errors.As(err, &joined) {
					problems = joined.Unwrap()
				}
				for _, problem := range problems {
					report.Errors = append(report.Errors, problem.Error())
				}
			}
			if writeErr := json.NewEncoder(stdout).Encode(report); writeErr != nil {
				return writeErr
			}
			if err != nil {
				return errors.New("invalid changelog (see JSON report)")
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("invalid changelog: %w", err)
		}
		_, err = fmt.Fprintf(stdout, "Changelog OK: %d valid fragment(s).\n", count)
		return err
	}
	entries, err := List(root)
	if err != nil {
		return err
	}
	if limit > 0 && limit < len(entries) {
		entries = entries[:limit]
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(entries)
	}
	_, err = io.WriteString(stdout, Markdown(entries))
	return err
}
