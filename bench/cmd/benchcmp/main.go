// Command benchcmp is the comparison half of bench/compare.sh: it reads the
// gremlins-style JSON reports of several mutation testing tools, matches their
// mutants by (file, line, column, type), arbitrates the verdicts gokaiju and
// another tool disagree on by running the real tests, and computes the median
// of wall-clock times.
//
// Usage:
//
//	benchcmp compare -dir MODULE_DIR -pkg PACKAGE [-out FILE] [-history FILE] -ref NAME=FILE -other NAME=FILE...
//	benchcmp oracle -dir MODULE_DIR -pkg PACKAGE [-out FILE] [-runs N] [-history FILE] -ref NAME=FILE
//	benchcmp median SECONDS_FILE
//	benchcmp history-context -dir MODULE_DIR -pkg PACKAGE
//	benchcmp history-import -dir MODULE_DIR -pkg PACKAGE -history FILE -evidence FILE
//	benchcmp cache-compare -ref FILE -other FILE -ref-exit N -other-exit N
//	benchcmp cache-state -dir CACHE_ROOT
//	benchcmp cache-packages -gokaiju BINARY -out NEW_WORK_DIR [-workers N]
//	benchcmp survivor-list -dir SRC -target NAME -commit SHA -out FILE -report FILE...
//	benchcmp survivor-check -dir SRC -pkg PACKAGE -file FILE -line N -col N -type TYPE -test TESTFILE -run REGEX -out NEW_DIR [-timeout DURATION]
//	benchcmp external-normalize -tool avito|gomu|ooze|ooze-log -raw PATH -dir SRC -pkg PACKAGE -out JSON -meta JSON [-log LOG] [-generated EARLIER_NORMALIZED.json]
//
// compare prints one status table over all reports, one section per
// (ref, other) pair, one line per arbitrated mutant (also written to -out),
// then the lines arbitrated, unstable, other_tool_wrong (with a per-tool
// breakdown) and verdict_mismatches. For each other tool it also prints
// "decided_<tool>: N of M" (mutants it decided, of those that are not NOT
// COVERED) and, when N is under half of M, "insufficient_<tool>: N of M".
// It exits 1 when any pair matched no
// mutant with a KILLED or LIVED verdict on both sides, so that an empty
// comparison can never look like agreement.
//
// oracle checks every mutant in the -ref report against the real tests
// (default 1 go test run each, -runs N to change; a mutant that disagrees with
// the report is tested three times). It prints a table of the report's status
// by the tests' verdict, one line per disagreement (also written to -out), and
// oracle_checked, oracle_unstable and oracle_mismatches. It exits 1 when
// oracle_mismatches is not 0, and 2 when the checks cannot be carried out.
//
// With -history FILE, compare and oracle also record each mutant's outcomes in
// FILE, keyed by the module contents, git revision, toolchain settings, and
// package that produced them. A mutant whose outcomes disagree with an earlier
// run in the same context is UNSTABLE, even when the current runs agree.
// history-context prints the context of a module; history-import merges
// externally measured observations into FILE. Only one process may write FILE
// at a time, and FILE must not be inside MODULE_DIR.
//
// external-normalize maps another tool's native result onto this tool's
// identities (see external.go). -tool ooze-log reads only Ooze's native log,
// which prints just the surviving mutants: each survivor's diff is applied to
// the baseline and mapped exactly, and the KILLED identities are inferred as
// the earlier-run identities in -generated minus the mapped survivors. It exits
// 2, and emits no inferred KILLED rows, unless every count in the log agrees.
//
// All commands exit 2 on a wrong command line or an error.
package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, newGoTest))
}

func run(args []string, stdout, stderr io.Writer, newRunner runnerFactory) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: benchcmp compare|oracle|median|history-context|history-import|cache-compare|cache-state|cache-packages|survivor-list|survivor-check|external-normalize|external-test ...")
		return 2
	}
	switch args[0] {
	case "compare":
		return runCompare(args[1:], stdout, stderr, newRunner(0))
	case "oracle":
		return runOracle(args[1:], stdout, stderr, newRunner)
	case "cache-compare":
		return runCacheCompare(args[1:], stdout, stderr)
	case "cache-state":
		return runCacheState(args[1:], stdout, stderr)
	case "cache-packages":
		return runCachePackages(args[1:], stdout, stderr)
	case "survivor-list":
		return runSurvivorList(args[1:], stdout, stderr)
	case "survivor-check":
		return runSurvivorCheck(args[1:], stdout, stderr)
	case "median":
		return runMedian(args[1:], stdout, stderr)
	case "history-context":
		return runHistoryContext(args[1:], stdout, stderr)
	case "history-import":
		return runHistoryImport(args[1:], stdout, stderr)
	case "external-normalize":
		return runExternalNormalize(args[1:], stdout, stderr)
	case "external-test":
		return runExternalTest(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "benchcmp: unknown command %q\n", args[0])
		return 2
	}
}

type namedFile struct{ name, path string }

func parseNamedFile(s string) (namedFile, error) {
	name, path, ok := strings.Cut(s, "=")
	if !ok || name == "" || path == "" {
		return namedFile{}, fmt.Errorf("want NAME=FILE, got %q", s)
	}
	return namedFile{name, path}, nil
}

func runCompare(args []string, stdout, stderr io.Writer, runTests testRunner) int {
	var ref *namedFile
	var others []namedFile
	var dir, pkg, outFile string
	var histPath string
	for i := 0; i < len(args); i++ {
		flag := args[i]
		switch flag {
		case "-ref", "-other", "-dir", "-pkg", "-out", "-history":
		default:
			fmt.Fprintf(stderr, "benchcmp compare: bad argument %q\n", flag)
			return 2
		}
		if i+1 >= len(args) {
			fmt.Fprintf(stderr, "benchcmp compare: %s needs a value\n", flag)
			return 2
		}
		i++
		switch flag {
		case "-dir":
			dir = args[i]
		case "-pkg":
			pkg = args[i]
		case "-out":
			outFile = args[i]
		case "-history":
			histPath = args[i]
		default:
			nf, err := parseNamedFile(args[i])
			if err != nil {
				fmt.Fprintf(stderr, "benchcmp compare: %v\n", err)
				return 2
			}
			if flag == "-ref" {
				ref = &nf
			} else {
				others = append(others, nf)
			}
		}
	}
	if ref == nil || len(others) == 0 || dir == "" || pkg == "" {
		fmt.Fprintln(stderr, "benchcmp compare: need -dir, -pkg, -ref and at least one -other")
		return 2
	}

	refSet, err := loadSet(ref.path, pkg)
	if err != nil {
		fmt.Fprintf(stderr, "benchcmp: %s: %v\n", ref.name, err)
		return 2
	}
	sets := []namedSet{{ref.name, refSet}}
	for _, o := range others {
		s, err := loadSet(o.path, pkg)
		if err != nil {
			fmt.Fprintf(stderr, "benchcmp: %s: %v\n", o.name, err)
			return 2
		}
		sets = append(sets, namedSet{o.name, s})
	}

	writeStatusTable(stdout, sets)
	writeDecided(stdout, sets[1:])

	failed := false
	for _, o := range sets[1:] {
		c := compareSets(refSet, o.set)
		writePair(stdout, ref.name, o.name, c)
		if c.Matched == 0 {
			fmt.Fprintf(stderr, "benchcmp: no mutant has a KILLED/LIVED verdict from both %s and %s\n", ref.name, o.name)
			failed = true
		}
	}

	cands := candidates(refSet, sets[1:])
	var store *historyStore
	if histPath != "" {
		store, err = openHistory(histPath, dir, pkg, 0)
		if err != nil {
			fmt.Fprintf(stderr, "benchcmp: %v\n", err)
			return 2
		}
	}
	var arbs []Arbitration
	for i, c := range cands {
		fmt.Fprintf(stderr, "benchcmp: arbitrating %d/%d: %s\n", i+1, len(cands), c.Key)
		a, err := arbitrate(c, dir, pkg, runTests, arbitrationRuns)
		if err != nil {
			fmt.Fprintf(stderr, "benchcmp: %v\n", err)
			return 2
		}
		if store != nil {
			a.History = store.observe(c.Key, a.Runs)
			a.Verdict = decide(a.Runs, a.History)
		}
		arbs = append(arbs, a)
	}
	if err := store.save(); err != nil {
		fmt.Fprintf(stderr, "benchcmp: %v\n", err)
		return 2
	}
	var lines strings.Builder
	writeArbitrations(&lines, ref.name, arbs)
	fmt.Fprint(stdout, lines.String())
	if outFile != "" {
		if err := os.WriteFile(outFile, []byte(lines.String()), 0o644); err != nil {
			fmt.Fprintf(stderr, "benchcmp: %v\n", err)
			return 2
		}
	}
	writeSummary(stdout, summarize(arbs), others)
	if failed {
		return 1
	}
	return 0
}

func runMedian(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: benchcmp median SECONDS_FILE")
		return 2
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "benchcmp: %v\n", err)
		return 2
	}
	var xs []float64
	for _, f := range strings.Fields(string(data)) {
		x, err := strconv.ParseFloat(f, 64)
		if err != nil {
			fmt.Fprintf(stderr, "benchcmp: %s: %v\n", args[0], err)
			return 2
		}
		xs = append(xs, x)
	}
	if len(xs) == 0 {
		fmt.Fprintf(stderr, "benchcmp: %s: no values\n", args[0])
		return 2
	}
	fmt.Fprintf(stdout, "%.3f\n", median(xs))
	return 0
}
