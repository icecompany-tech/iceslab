// Command iceslab-migration-preview validates a local rehearsal from standard input.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/migrationpreview"
)

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, in io.Reader, out, diagnostics io.Writer) int {
	fail := func(message string) int {
		// The command still exits with an error if the diagnostic cannot be written.
		_, _ = fmt.Fprintln(diagnostics, message)
		return 2
	}
	if len(args) != 0 {
		return fail("usage: iceslab-migration-preview < rehearsal.json")
	}
	report, err := migrationpreview.Preview(in)
	if err != nil {
		return fail(err.Error())
	}
	if err = json.NewEncoder(out).Encode(report); err != nil {
		return fail("migration preview: failed to write report")
	}
	if report.Blocked != 0 {
		return 1
	}
	return 0
}
