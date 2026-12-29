// Command provider-access-audit compares two offline snapshots of configured
// endpoints and bindings. It never calls a provider, never edits configuration
// and never changes routing, ranking, dispatch or billing.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "provider-access-audit:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("provider-access-audit", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	snapshotPath := flags.String("snapshot", "", "write the current catalog as a snapshot JSON file and exit")
	beforePath := flags.String("before", "", "earlier snapshot JSON file")
	afterPath := flags.String("after", "", "later snapshot JSON file")
	jsonOutput := flags.Bool("json", false, "emit the diff report as JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	if *snapshotPath != "" {
		if *beforePath != "" || *afterPath != "" {
			return fmt.Errorf("-snapshot cannot be combined with -before or -after")
		}
		return writeSnapshot(*snapshotPath, exportCatalogSnapshot(time.Now()))
	}
	if *beforePath == "" || *afterPath == "" {
		return fmt.Errorf("provide -snapshot PATH, or both -before PATH and -after PATH")
	}
	before, err := loadSnapshot(*beforePath)
	if err != nil {
		return err
	}
	after, err := loadSnapshot(*afterPath)
	if err != nil {
		return err
	}
	report := audit(before, after)
	if *jsonOutput {
		payload, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		_, err = stdout.Write(append(payload, '\n'))
		return err
	}
	_, err = io.WriteString(stdout, report.text())
	return err
}

func writeSnapshot(path string, doc snapshot) error {
	payload, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(payload, '\n'), 0o600)
}
