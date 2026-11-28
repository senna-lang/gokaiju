// This file is the oracle mode: every mutant in gokaiju's own report is
// checked against the real tests, not only the ones another tool disputes.
// Each mutant is applied through an overlay and tested once (more when
// asked); one whose result differs from gokaiju's status is tested again
// three times, and a verdict that still splits is left out as unstable.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// cannotApply is the oracle verdict of a mutant whose operator is not at the
// reported position.
const cannotApply = "CANNOT APPLY"

// oracleMatches says whether gokaiju's status agrees with the verdict of the
// real tests. A mutant no test reaches survives, so NOT COVERED agrees with
// LIVED; TIMED OUT agrees only when go test ran into its own time limit.
func oracleMatches(gokaiju, verdict string) bool {
	switch gokaiju {
	case "KILLED", "LIVED", notViable, timedOut:
		return gokaiju == verdict
	case "NOT COVERED":
		return verdict == "LIVED"
	}
	return false
}

// oracleTimeout is the time limit for a mutated run: ten times the time of
// the unmutated tests plus five seconds, in whole seconds.
func oracleTimeout(base time.Duration) time.Duration {
	limit := 10*base + 5*time.Second
	return ((limit + time.Second - 1) / time.Second) * time.Second
}

// OracleResult is one mutant of gokaiju's report with the verdict of the
// real tests.
type OracleResult struct {
	Key     key
	Gokaiju string
	Verdict string
	Runs    []Outcome
	History []Outcome
	Retried bool   // tested again three times after a first disagreement
	Detail  string // why the mutation could not be applied
}

func (r OracleResult) mismatch() bool {
	return r.Verdict != unstable && !oracleMatches(r.Gokaiju, r.Verdict)
}

// oracleCounts are the three numbers compare.sh prints.
type oracleCounts struct{ Checked, Unstable, Mismatches int }

func countOracle(results []OracleResult) oracleCounts {
	c := oracleCounts{Checked: len(results)}
	for _, r := range results {
		switch {
		case r.Verdict == unstable:
			c.Unstable++
		case r.mismatch():
			c.Mismatches++
		}
	}
	return c
}

// checkMutant tests one mutant of gokaiju's report. The first verdict comes
// from the first runs test runs; when it disagrees with gokaiju and runs is
// below three, the mutant is tested three more times and all runs are decided
// together, so a mutant whose runs disagree is UNSTABLE.
func checkMutant(k key, status, dir, pkg string, run testRunner, runs int) (OracleResult, error) {
	c := Candidate{Key: k, Reference: status}
	res := OracleResult{Key: k, Gokaiju: status}
	a, err := arbitrate(c, dir, pkg, run, runs)
	var ae *applyError
	if errors.As(err, &ae) {
		res.Verdict, res.Detail = cannotApply, ae.Error()
		return res, nil
	}
	if err != nil {
		return OracleResult{}, err
	}
	if a.Verdict != unstable && !oracleMatches(status, a.Verdict) && runs < arbitrationRuns {
		again, err := arbitrate(c, dir, pkg, run, arbitrationRuns)
		if err != nil {
			return OracleResult{}, err
		}
		a.Runs = append(a.Runs, again.Runs...)
		a.Verdict = decide(a.Runs)
		res.Retried = true
	}
	res.Verdict, res.Runs = a.Verdict, a.Runs
	return res, nil
}

var oracleStatuses = []string{"KILLED", "LIVED", "NOT COVERED", notViable, timedOut}
var oracleVerdicts = []string{"KILLED", "LIVED", notViable, timedOut, unstable, cannotApply}

// writeOracleTable prints the count of mutants for every pair of gokaiju
// status (rows) and oracle verdict (columns).
func writeOracleTable(w io.Writer, results []OracleResult) {
	counts := map[[2]string]int{}
	rows := map[string]bool{}
	for _, r := range results {
		counts[[2]string{r.Gokaiju, r.Verdict}]++
		rows[r.Gokaiju] = true
	}
	var names []string
	for _, s := range oracleStatuses {
		if rows[s] {
			names = append(names, s)
			delete(rows, s)
		}
	}
	var rest []string
	for s := range rows {
		rest = append(rest, s)
	}
	sort.Strings(rest)
	names = append(names, rest...)

	fmt.Fprintf(w, "%-14s", "gokaiju\\oracle")
	for _, v := range oracleVerdicts {
		fmt.Fprintf(w, " %12s", v)
	}
	fmt.Fprintln(w)
	for _, n := range names {
		fmt.Fprintf(w, "%-14s", n)
		for _, v := range oracleVerdicts {
			fmt.Fprintf(w, " %12d", counts[[2]string{n, v}])
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w)
}

func writeOracleMismatches(w io.Writer, results []OracleResult) {
	for _, r := range results {
		if !r.mismatch() {
			continue
		}
		var runs []string
		for _, o := range r.Runs {
			runs = append(runs, string(o))
		}
		extra := ""
		if r.Retried {
			extra = " (tested again)"
		}
		if r.Detail != "" {
			extra = "  " + r.Detail
		}
		fmt.Fprintf(w, "ORACLE MISMATCH %s  gokaiju=%s oracle=%s  runs=%s%s\n",
			r.Key, r.Gokaiju, r.Verdict, strings.Join(runs, ","), extra)
	}
}

// writeOracleUnstable prints one line per mutant whose outcomes disagree, with
// the outcomes recorded in -history when there are any.
func writeOracleUnstable(w io.Writer, results []OracleResult) {
	for _, r := range results {
		if r.Verdict != unstable {
			continue
		}
		hist := ""
		if len(r.History) > 0 {
			hist = "  history=" + joinOutcomes(r.History)
		}
		fmt.Fprintf(w, "UNSTABLE %s  gokaiju=%s  runs=%s%s\n",
			r.Key, r.Gokaiju, joinOutcomes(r.Runs), hist)
	}
}

func runOracle(args []string, stdout, stderr io.Writer, newRunner runnerFactory) int {
	var ref *namedFile
	var dir, pkg, outFile string
	var histPath string
	runs := 1
	for i := 0; i < len(args); i++ {
		flag := args[i]
		switch flag {
		case "-ref", "-dir", "-pkg", "-out", "-runs", "-history":
		default:
			fmt.Fprintf(stderr, "benchcmp oracle: bad argument %q\n", flag)
			return 2
		}
		if i+1 >= len(args) {
			fmt.Fprintf(stderr, "benchcmp oracle: %s needs a value\n", flag)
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
		case "-runs":
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 {
				fmt.Fprintf(stderr, "benchcmp oracle: -runs must be a positive integer, got %q\n", args[i])
				return 2
			}
			runs = n
		case "-history":
			histPath = args[i]
		case "-ref":
			nf, err := parseNamedFile(args[i])
			if err != nil {
				fmt.Fprintf(stderr, "benchcmp oracle: %v\n", err)
				return 2
			}
			ref = &nf
		}
	}
	if ref == nil || dir == "" || pkg == "" {
		fmt.Fprintln(stderr, "benchcmp oracle: need -dir, -pkg and -ref")
		return 2
	}
	set, err := loadSet(ref.path, pkg)
	if err != nil {
		fmt.Fprintf(stderr, "benchcmp: %s: %v\n", ref.name, err)
		return 2
	}
	if len(set.Status) == 0 {
		fmt.Fprintf(stderr, "benchcmp: %s reports no mutants\n", ref.name)
		return 2
	}

	// The time limit comes from the unmutated tests: one run to warm the
	// build cache, one to time.
	plain := newRunner(0)
	var base time.Duration
	for i := 0; i < 2; i++ {
		start := time.Now()
		o, err := plain(dir, pkg, "")
		if err != nil {
			fmt.Fprintf(stderr, "benchcmp: %v\n", err)
			return 2
		}
		if o != outcomePass {
			fmt.Fprintf(stderr, "benchcmp: the unmutated tests of %s do not pass (%s)\n", pkg, o)
			return 2
		}
		base = time.Since(start)
	}
	timeout := oracleTimeout(base)
	// The history is keyed by the time limit of the mutated runs, so it opens here.
	var store *historyStore
	if histPath != "" {
		store, err = openHistory(histPath, dir, pkg, timeout)
		if err != nil {
			fmt.Fprintf(stderr, "benchcmp: %v\n", err)
			return 2
		}
	}
	run := newRunner(timeout)

	var keys []key
	for k := range set.Status {
		keys = append(keys, k)
	}
	sortKeys(keys)
	results := make([]OracleResult, 0, len(keys))
	for i, k := range keys {
		fmt.Fprintf(stderr, "benchcmp: oracle %d/%d: %s\n", i+1, len(keys), k)
		r, err := checkMutant(k, set.Status[k], dir, pkg, run, runs)
		if err != nil {
			fmt.Fprintf(stderr, "benchcmp: %v\n", err)
			return 2
		}
		if store != nil && r.Verdict != cannotApply {
			r.History = store.observe(k, r.Runs)
			r.Verdict = decide(r.Runs, r.History)
		}
		results = append(results, r)
	}
	if err := store.save(); err != nil {
		fmt.Fprintf(stderr, "benchcmp: %v\n", err)
		return 2
	}

	var text strings.Builder
	fmt.Fprintf(&text, "unmutated tests: %.3fs, time limit for mutated runs: %s, runs per mutant: %d\n\n", base.Seconds(), timeout, runs)
	writeOracleTable(&text, results)
	writeOracleMismatches(&text, results)
	writeOracleUnstable(&text, results)
	c := countOracle(results)
	fmt.Fprintf(&text, "oracle_checked: %d\noracle_unstable: %d\noracle_mismatches: %d\n", c.Checked, c.Unstable, c.Mismatches)
	fmt.Fprint(stdout, text.String())
	if outFile != "" {
		if err := os.WriteFile(outFile, []byte(text.String()), 0o644); err != nil {
			fmt.Fprintf(stderr, "benchcmp: %v\n", err)
			return 2
		}
	}
	if c.Mismatches != 0 {
		return 1
	}
	return 0
}
