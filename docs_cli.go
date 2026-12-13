package main

import (
	"embed"
	"fmt"
	"io"
)

//go:embed docs/workflow.md docs/workflow.ja.md docs/report.md docs/report.ja.md docs/troubleshooting.md docs/troubleshooting.ja.md
var docsFS embed.FS

const docsUsage = `usage: gokaiju docs list
       gokaiju docs show TOPIC`

const docsList = `workflow         Choose which packages and changes to scan.
report           Read mutation results and identify gaps in your tests.
troubleshooting  Diagnose failed scans and unexpected results.

Run gokaiju docs show TOPIC to read a guide. For Japanese, append .ja (for example, gokaiju docs show workflow.ja).`

func runDocs(args []string, stdout, stderr io.Writer) int {
	var err error
	switch {
	case len(args) == 1 && args[0] == "--help":
		_, err = fmt.Fprintln(stdout, docsUsage)
	case len(args) == 1 && args[0] == "list":
		_, err = fmt.Fprintln(stdout, docsList)
	case len(args) == 2 && args[0] == "show":
		guide, err := docsFS.Open("docs/" + args[1] + ".md")
		if err != nil {
			fmt.Fprintf(stderr, "gokaiju: unknown documentation topic %q; run gokaiju docs list\n", args[1])
			return exitError
		}
		defer guide.Close()
		if _, err := io.Copy(stdout, guide); err != nil {
			fmt.Fprintf(stderr, "gokaiju: %v\n", err)
			return exitError
		}
	default:
		fmt.Fprintln(stderr, docsUsage)
		return exitError
	}
	if err != nil {
		fmt.Fprintf(stderr, "gokaiju: %v\n", err)
		return exitError
	}
	return exitOK
}
