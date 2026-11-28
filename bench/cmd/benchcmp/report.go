// This file loads and normalises the JSON reports and compares them.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
)

// key identifies a mutant across tools. File is module-relative with forward
// slashes; Column is the 1-based byte column of the operator token, which all
// three tools agree on.
type key struct {
	File         string
	Line, Column int
	Type         string
}

func (k key) String() string {
	return fmt.Sprintf("%s:%d:%d %s", k.File, k.Line, k.Column, k.Type)
}

const conflict = "CONFLICT"

// mutantSet maps a mutant to its normalised status. Dups counts reports of a
// key beyond the first; when duplicates disagree the status is conflict.
type mutantSet struct {
	Status map[key]string
	Dups   int
}

type namedSet struct {
	name string
	set  mutantSet
}

type jsonReport struct {
	GoModule string `json:"go_module"`
	Files    []struct {
		FileName  string `json:"file_name"`
		Mutations []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		} `json:"mutations"`
	} `json:"files"`
}

func loadSet(file, pkg string) (mutantSet, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return mutantSet{}, err
	}
	return parseSet(data, pkg)
}

func parseSet(data []byte, pkg string) (mutantSet, error) {
	var rep jsonReport
	if err := json.Unmarshal(data, &rep); err != nil {
		return mutantSet{}, err
	}
	set := mutantSet{Status: map[key]string{}}
	for _, f := range rep.Files {
		name := normalizeFile(f.FileName, rep.GoModule, pkg)
		for _, m := range f.Mutations {
			k := key{File: name, Line: m.Line, Column: m.Column, Type: strings.ToUpper(strings.TrimSpace(m.Type))}
			st := normalizeStatus(m.Status)
			if old, ok := set.Status[k]; ok {
				set.Dups++
				if old != st {
					st = conflict
				}
			}
			set.Status[k] = st
		}
	}
	return set, nil
}

// normalizeFile makes file names comparable: forward slashes, no "./", and no
// module path prefix. Gremlins and gomutants write names relative to the
// package directory they ran in, while gokaiju writes module-relative names.
// For a package other than the module root (pkg, e.g. "./internal/report"), a
// name not already under that package is joined under it so both key alike.
func normalizeFile(name, module, pkg string) string {
	name = path.Clean(strings.ReplaceAll(name, `\`, "/"))
	if module != "" {
		name = strings.TrimPrefix(name, module+"/")
	}
	dir := path.Clean(strings.TrimPrefix(pkg, "./"))
	if dir != "." && dir != "" && !strings.HasPrefix(name, dir+"/") {
		name = path.Join(dir, name)
	}
	return name
}

// normalizeStatus upper-cases a status and turns underscores into spaces so
// "NOT_COVERED" and "NOT COVERED" are the same.
func normalizeStatus(s string) string {
	return strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(s)), "_", " ")
}

func decided(s string) bool { return s == "KILLED" || s == "LIVED" }

// Mismatch is one mutant both tools decided on, with different verdicts.
type Mismatch struct {
	Key        key
	Ref, Other string
}

// Comparison is the result of matching two sets.
type Comparison struct {
	Matched    int // KILLED/LIVED in both
	Mismatches []Mismatch
	Undecided  int // present in both, but at least one side is not KILLED/LIVED
	OnlyRef    []key
	OnlyOther  []key
}

func compareSets(ref, other mutantSet) Comparison {
	var c Comparison
	for k, rs := range ref.Status {
		os, ok := other.Status[k]
		switch {
		case !ok:
			c.OnlyRef = append(c.OnlyRef, k)
		case !decided(rs) || !decided(os):
			c.Undecided++
		default:
			c.Matched++
			if rs != os {
				c.Mismatches = append(c.Mismatches, Mismatch{k, rs, os})
			}
		}
	}
	for k := range other.Status {
		if _, ok := ref.Status[k]; !ok {
			c.OnlyOther = append(c.OnlyOther, k)
		}
	}
	sortKeys(c.OnlyRef)
	sortKeys(c.OnlyOther)
	sort.Slice(c.Mismatches, func(i, j int) bool { return lessKey(c.Mismatches[i].Key, c.Mismatches[j].Key) })
	return c
}

func lessKey(a, b key) bool {
	if a.File != b.File {
		return a.File < b.File
	}
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	if a.Column != b.Column {
		return a.Column < b.Column
	}
	return a.Type < b.Type
}

func sortKeys(ks []key) {
	sort.Slice(ks, func(i, j int) bool { return lessKey(ks[i], ks[j]) })
}

func median(xs []float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// countDecided counts a tool's mutants: those it decided (KILLED or LIVED),
// all of them, and those it left NOT COVERED.
func countDecided(set mutantSet) (decidedN, total, notCovered int) {
	for _, st := range set.Status {
		total++
		switch {
		case decided(st):
			decidedN++
		case st == "NOT COVERED":
			notCovered++
		}
	}
	return decidedN, total, notCovered
}

// enoughDecided says whether a tool decided at least half of the mutants it
// could have decided, that is of those that are not NOT COVERED. A tool that
// timed out on most of them (gremlins on a loaded machine or with a too tight
// time limit) did not measure anything, and neither did its running time.
func enoughDecided(decided, total, notCovered int) bool {
	return 2*decided >= total-notCovered
}
