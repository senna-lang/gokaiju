// This file formats the comparison for people.
package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

func writeStatusTable(w io.Writer, sets []namedSet) {
	statusSet := map[string]bool{}
	counts := make([]map[string]int, len(sets))
	for i, s := range sets {
		counts[i] = map[string]int{}
		for _, st := range s.set.Status {
			counts[i][st]++
			statusSet[st] = true
		}
	}
	var statuses []string
	for st := range statusSet {
		statuses = append(statuses, st)
	}
	sort.Strings(statuses)

	fmt.Fprintf(w, "%-12s %8s", "tool", "mutants")
	for _, st := range statuses {
		fmt.Fprintf(w, " %12s", st)
	}
	fmt.Fprintln(w)
	for i, s := range sets {
		fmt.Fprintf(w, "%-12s %8d", s.name, len(s.set.Status))
		for _, st := range statuses {
			fmt.Fprintf(w, " %12d", counts[i][st])
		}
		fmt.Fprintln(w)
		if s.set.Dups > 0 {
			fmt.Fprintf(w, "  note: %s reports %d mutant(s) with a key already seen\n", s.name, s.set.Dups)
		}
	}
	fmt.Fprintln(w)
}

func writePair(w io.Writer, ref, other string, c Comparison) {
	fmt.Fprintf(w, "== %s vs %s ==\n", ref, other)
	fmt.Fprintf(w, "matched (KILLED/LIVED in both): %d\n", c.Matched)
	fmt.Fprintf(w, "raw verdict differences:       %d\n", len(c.Mismatches))
	fmt.Fprintf(w, "in both, not decided by both:   %d\n", c.Undecided)
	fmt.Fprintf(w, "only in %s: %d\n", ref, len(c.OnlyRef))
	fmt.Fprintf(w, "only in %s: %d\n", other, len(c.OnlyOther))
	for _, m := range c.Mismatches {
		fmt.Fprintf(w, "  DIFFERS %s  %s=%s %s=%s\n", m.Key, ref, m.Ref, other, m.Other)
	}
	for _, k := range c.OnlyRef {
		fmt.Fprintf(w, "  only-%s %s\n", ref, k)
	}
	for _, k := range c.OnlyOther {
		fmt.Fprintf(w, "  only-%s %s\n", other, k)
	}
	fmt.Fprintln(w)
}

// joinOutcomes lists outcomes comma-separated, in order.
func joinOutcomes(outs []Outcome) string {
	var s []string
	for _, o := range outs {
		s = append(s, string(o))
	}
	return strings.Join(s, ",")
}

// writeArbitrations prints one line per arbitrated mutant.
func writeArbitrations(w io.Writer, ref string, arbs []Arbitration) {
	fmt.Fprintf(w, "== arbitration (%d mutants) ==\n", len(arbs))
	for _, a := range arbs {
		var names []string
		for n := range a.Others {
			names = append(names, n)
		}
		sort.Strings(names)
		var others []string
		for _, n := range names {
			others = append(others, n+"="+a.Others[n])
		}
		hist := ""
		if len(a.History) > 0 {
			hist = "  history=" + joinOutcomes(a.History)
		}
		fmt.Fprintf(w, "ARBITRATED %s  %s=%s %s  verdict=%s  runs=%s%s\n",
			a.Key, ref, a.Reference, strings.Join(others, " "), a.Verdict, joinOutcomes(a.Runs), hist)
	}
	fmt.Fprintln(w)
}

func writeSummary(w io.Writer, s Summary, others []namedFile) {
	fmt.Fprintf(w, "arbitrated: %d\n", s.Arbitrated)
	fmt.Fprintf(w, "unstable: %d\n", s.Unstable)
	for _, o := range others {
		fmt.Fprintf(w, "other_tool_wrong_%s: %d\n", o.name, s.OtherWrong[o.name])
	}
	fmt.Fprintf(w, "other_tool_wrong: %d\n", s.OtherWrongTotal())
	fmt.Fprintf(w, "verdict_mismatches: %d\n", s.Mismatches)
}

// writeDecided prints how many mutants each tool decided, and an
// "insufficient_<tool>" line for a tool that decided less than half of the
// mutants it could have.
func writeDecided(w io.Writer, sets []namedSet) {
	for _, s := range sets {
		decided, total, notCovered := countDecided(s.set)
		eligible := total - notCovered
		fmt.Fprintf(w, "decided_%s: %d of %d\n", s.name, decided, eligible)
		if !enoughDecided(decided, total, notCovered) {
			fmt.Fprintf(w, "insufficient_%s: %d of %d\n", s.name, decided, eligible)
		}
	}
	fmt.Fprintln(w)
}
