package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Ooze prints a unified diff for every surviving mutant and only a Total,
// Killed and Survived summary for the rest. This file turns such a native log
// into the gremlins-style report the other adapters produce:
//
//   - Each survivor block is applied to the baseline file to recover the mutated
//     source, which then goes through the same exactExternalMutation rule as
//     every other tool. A block that cannot be applied or mapped stays a visible
//     unmapped row with its reason; nothing is guessed.
//   - Killed identities are not in the log. They are inferred as the identities an
//     earlier Ooze run generated for the same commit and package, minus the mapped
//     survivors. The inference is only emitted when every count in the log
//     agrees with it.
//
// Ooze logs the whole diff through a printf-style call with no arguments, so a
// `%` in any printed line is rewritten (`%d` becomes `%!d(MISSING)`). Lines
// copied from the baseline are compared in that rewritten form; an added line
// that contains `%` cannot be recovered exactly and is therefore unmapped.

const (
	oozeLogPrefix   = "┃ "
	oozeLogSurvived = "┃ 🧬 Mutant survived: "
)

var (
	oozeLogHunkHeader = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@$`)
	oozeLogOldHeader  = regexp.MustCompile(`^--- (.+) \(original\)$`)
	oozeLogNewHeader  = regexp.MustCompile(`^\+\+\+ (.+) \(mutated with '(.*)'\)$`)
)

// oozePrintf is fmt.Sprintf behind a variable on purpose: Ooze's reporter hands
// the diff text to Logf as the format, and the adapter must reproduce exactly
// that rewriting to compare printed lines with the baseline.
var oozePrintf = fmt.Sprintf

type oozeLogBlock struct {
	label string
	lines []string // diff lines without the log prefix
	err   string   // set when the block itself is malformed
}

type oozeHunkLine struct {
	op   byte // ' ', '-' or '+'
	text string
}

type oozeHunk struct {
	oldStart, newStart int
	oldCount, newCount int
	oldCountPresent    bool
	newCountPresent    bool
	lines              []oozeHunkLine
}

func parseOozeLog(text string) (map[string]int, []oozeLogBlock, error) {
	text = externalANSI.ReplaceAllString(text, "")
	counts := map[string]int{}
	seen := map[string]int{}
	for _, match := range oozeNativeCount.FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(match[2])
		if err != nil {
			return nil, nil, err
		}
		counts[match[1]] = n
		seen[match[1]]++
	}
	if len(counts) != 3 || seen["Total"] != 1 || seen["Killed"] != 1 || seen["Survived"] != 1 {
		return nil, nil, fmt.Errorf("Ooze native log must contain exactly one Total, Killed and Survived summary (found %v)", seen)
	}
	var blocks []oozeLogBlock
	var current *oozeLogBlock
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, oozeLogSurvived) {
			if current != nil {
				current.err = "block ended without its closing border"
				blocks = append(blocks, *current)
			}
			current = &oozeLogBlock{label: strings.TrimPrefix(line, oozeLogSurvived)}
			continue
		}
		if current == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "┠"):
			// separator between the label and the diff
		case strings.HasPrefix(line, "┏"):
			// a new box opened before this block's closing border
			current.err = "block ended without its closing border"
			blocks = append(blocks, *current)
			current = nil
		case strings.HasPrefix(line, "┗"):
			// The reporter splits the diff text on newlines, so its trailing
			// newline appears as one empty content line.
			if n := len(current.lines); n > 0 && current.lines[n-1] == "" {
				current.lines = current.lines[:n-1]
			}
			blocks = append(blocks, *current)
			current = nil
		case line == strings.TrimSuffix(oozeLogPrefix, " "):
			current.lines = append(current.lines, "")
		case strings.HasPrefix(line, oozeLogPrefix):
			current.lines = append(current.lines, strings.TrimPrefix(line, oozeLogPrefix))
		default:
			if current.err == "" {
				current.err = fmt.Sprintf("unexpected line inside survivor block: %q", line)
			}
		}
	}
	if current != nil {
		current.err = "log ended inside a survivor block"
		blocks = append(blocks, *current)
	}
	return counts, blocks, nil
}

func parseOozeHunks(block oozeLogBlock) (file, virus string, hunks []oozeHunk, err error) {
	if block.err != "" {
		return "", "", nil, fmt.Errorf("%s", block.err)
	}
	label, labelVirus, ok := strings.Cut(block.label, " → ")
	if !ok {
		return "", "", nil, fmt.Errorf("survivor label %q is not FILE → INFECTION", block.label)
	}
	if len(block.lines) < 2 {
		return "", "", nil, fmt.Errorf("survivor block has no diff headers")
	}
	oldMatch := oozeLogOldHeader.FindStringSubmatch(block.lines[0])
	newMatch := oozeLogNewHeader.FindStringSubmatch(block.lines[1])
	if oldMatch == nil || newMatch == nil {
		return "", "", nil, fmt.Errorf("survivor diff headers are not '--- FILE (original)' / '+++ FILE (mutated with ...)': %q, %q", block.lines[0], block.lines[1])
	}
	if oldMatch[1] != label || newMatch[1] != label || newMatch[2] != labelVirus {
		return "", "", nil, fmt.Errorf("survivor label %q disagrees with its diff headers", block.label)
	}
	var h *oozeHunk
	for _, line := range block.lines[2:] {
		if m := oozeLogHunkHeader.FindStringSubmatch(line); m != nil {
			hunks = append(hunks, oozeHunk{})
			h = &hunks[len(hunks)-1]
			h.oldStart, _ = strconv.Atoi(m[1])
			h.newStart, _ = strconv.Atoi(m[3])
			if m[2] != "" {
				h.oldCount, _ = strconv.Atoi(m[2])
				h.oldCountPresent = true
			}
			if m[4] != "" {
				h.newCount, _ = strconv.Atoi(m[4])
				h.newCountPresent = true
			}
			continue
		}
		if h == nil {
			return "", "", nil, fmt.Errorf("diff line before the first hunk header: %q", line)
		}
		if line == "" {
			return "", "", nil, fmt.Errorf("empty diff line without a marker")
		}
		switch line[0] {
		case ' ', '-', '+':
			h.lines = append(h.lines, oozeHunkLine{op: line[0], text: line[1:]})
		case '\\':
			return "", "", nil, fmt.Errorf("no-newline-at-end-of-file marker is not supported: %q", line)
		default:
			return "", "", nil, fmt.Errorf("diff line has no unified-diff marker: %q", line)
		}
	}
	if len(hunks) == 0 {
		return "", "", nil, fmt.Errorf("survivor block has no hunk")
	}
	return label, labelVirus, hunks, nil
}

// applyOozeHunks rebuilds the mutated file: lines outside the hunks are the
// baseline's, the old side of every hunk must equal the baseline as Ooze prints
// it, and the line numbers and counts in the headers must be consistent.
func applyOozeHunks(baseline []byte, hunks []oozeHunk) ([]byte, error) {
	lines := bytes.SplitAfter(baseline, []byte("\n"))
	if n := len(lines); n > 0 && len(lines[n-1]) == 0 {
		lines = lines[:n-1]
	}
	if n := len(lines); n > 0 && !bytes.HasSuffix(lines[n-1], []byte("\n")) {
		return nil, fmt.Errorf("baseline source has no final newline")
	}
	var out bytes.Buffer
	outLines := 0
	pos := 0
	for i, h := range hunks {
		var oldN, newN int
		for _, l := range h.lines {
			if l.op != '+' {
				oldN++
			}
			if l.op != '-' {
				newN++
			}
		}
		if oldN == 0 {
			return nil, fmt.Errorf("hunk %d has no old-side line", i+1)
		}
		if (h.oldCountPresent && h.oldCount != oldN) || (!h.oldCountPresent && oldN != 1) {
			return nil, fmt.Errorf("hunk %d header old count does not match its %d old-side lines", i+1, oldN)
		}
		if (h.newCountPresent && h.newCount != newN) || (!h.newCountPresent && newN > 1) {
			return nil, fmt.Errorf("hunk %d header new count does not match its %d new-side lines", i+1, newN)
		}
		start := h.oldStart - 1
		if start < pos || start > len(lines) {
			return nil, fmt.Errorf("hunk %d starts at old line %d, outside the unconsumed baseline", i+1, h.oldStart)
		}
		for _, line := range lines[pos:start] {
			out.Write(line)
			outLines++
		}
		if h.newStart != outLines+1 {
			return nil, fmt.Errorf("hunk %d new-side line %d, want %d", i+1, h.newStart, outLines+1)
		}
		idx := start
		for _, l := range h.lines {
			if l.op == '+' {
				if strings.Contains(l.text, "%") {
					return nil, fmt.Errorf("hunk %d added line contains '%%'; Ooze printed it through a format string, so the real mutated line cannot be recovered exactly: %q", i+1, l.text)
				}
				out.WriteString(l.text)
				out.WriteByte('\n')
				outLines++
				continue
			}
			if idx >= len(lines) {
				return nil, fmt.Errorf("hunk %d runs past the end of the baseline", i+1)
			}
			real := strings.TrimSuffix(string(lines[idx]), "\n")
			if oozePrintf(real) != l.text {
				return nil, fmt.Errorf("hunk %d old-side line %d does not match the baseline: printed %q, baseline prints %q", i+1, idx+1, l.text, oozePrintf(real))
			}
			idx++
			if l.op == ' ' {
				out.Write(lines[idx-1])
				outLines++
			}
		}
		pos = idx
	}
	for _, line := range lines[pos:] {
		out.Write(line)
	}
	return out.Bytes(), nil
}

// loadOozeGenerated reads the identity set an earlier Ooze run generated for
// the same commit and package. Statuses in that report are ignored.
func loadOozeGenerated(filename, pkg string, sources *externalSources) ([]key, *externalGenerated, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, nil, err
	}
	set, err := parseSet(data, pkg)
	if err != nil {
		return nil, nil, fmt.Errorf("generated identities %s: %w", filename, err)
	}
	sum := sha256.Sum256(data)
	info := &externalGenerated{Path: filename, SHA256: hex.EncodeToString(sum[:]), Identities: len(set.Status)}
	if set.Dups != 0 {
		return nil, info, fmt.Errorf("generated identities %s contain %d duplicate identities; they cannot be reconciled with Ooze's native total", filename, set.Dups)
	}
	keys := make([]key, 0, len(set.Status))
	for k := range set.Status {
		keys = append(keys, k)
	}
	sortKeys(keys)
	var bad []string
	for _, k := range keys {
		src, ok := sources.files[k.File]
		if !ok {
			bad = append(bad, k.String()+" (file is not an immediate target-package source)")
			continue
		}
		if _, err := mutate(k.File, src, k.Line, k.Column, k.Type); err != nil {
			bad = append(bad, k.String()+" ("+err.Error()+")")
		}
	}
	if len(bad) > 0 {
		if len(bad) > 3 {
			bad = append(bad[:3], fmt.Sprintf("... and %d more", len(bad)-3))
		}
		return nil, info, fmt.Errorf("generated identities are not mutations of this baseline: %s", strings.Join(bad, "; "))
	}
	return keys, info, nil
}

func normalizeOozeLog(logPath, generatedPath, pkg string, sources *externalSources, meta *externalMeta) error {
	data, err := os.ReadFile(logPath)
	if err != nil {
		return err
	}
	counts, blocks, err := parseOozeLog(string(data))
	if err != nil {
		return err
	}
	meta.NativeTotal = counts["Total"]
	meta.NativeStatuses = map[string]int{"KILLED": counts["Killed"], "SURVIVED": counts["Survived"]}
	if meta.NativeSummary, err = json.Marshal(counts); err != nil {
		return err
	}
	meta.Limitations = append(meta.Limitations,
		"Ooze's log prints only surviving mutants (as unified diffs); KILLED identities are inferred as the earlier-run generated identities minus the mapped survivors, and are emitted only when every count in the log agrees",
		"Ooze counts any unsuccessful configured test command as KILLED, so inferred KILLED rows include build failures and timeouts; this log cannot separate them",
		"survivor sources are reconstructed by applying the printed hunks to the baseline; lines outside the hunks are assumed to equal the baseline, and Ooze printf-rewrites '%' in printed lines")
	generated, info, genErr := loadOozeGenerated(generatedPath, pkg, sources)
	meta.Generated = info
	if genErr != nil {
		meta.Errors = append(meta.Errors, genErr.Error())
	}
	inGenerated := make(map[key]bool, len(generated))
	for _, k := range generated {
		inGenerated[k] = true
	}

	survivors := map[key]string{}
	for i, block := range blocks {
		entry := externalEntry{ID: fmt.Sprintf("survivor[%d]", i), NativeStatus: "SURVIVED", Status: "LIVED"}
		entry.Raw, _ = json.Marshal(strings.Join(append([]string{block.label}, block.lines...), "\n"))
		file, virus, hunks, parseErr := parseOozeHunks(block)
		if parseErr != nil {
			entry.Reason = parseErr.Error()
		} else {
			entry.SourceFile, entry.NativeType = file, virus
			rel, mapErr := sources.sourcePath(file, "ooze")
			if mapErr != nil {
				entry.Reason = mapErr.Error()
			} else if mutated, applyErr := applyOozeHunks(sources.files[rel], hunks); applyErr != nil {
				entry.Reason = applyErr.Error()
			} else {
				k, mapErr := exactExternalMutation(rel, sources.files[rel], sources.files[rel], mutated)
				finishExternalEntry(&entry, k, mapErr)
			}
		}
		if entry.Key != nil {
			if first, dup := survivors[*entry.Key]; dup {
				meta.Errors = append(meta.Errors, fmt.Sprintf("%s and %s both map to %s; one identity cannot have two survivors", first, entry.ID, entry.Key))
			}
			survivors[*entry.Key] = entry.ID
			if genErr == nil && !inGenerated[*entry.Key] {
				meta.Errors = append(meta.Errors, fmt.Sprintf("%s maps to %s, which the earlier Ooze run did not generate", entry.ID, entry.Key))
			}
		}
		meta.Entries = append(meta.Entries, entry)
	}

	for _, entry := range meta.Entries {
		if entry.Key == nil {
			meta.Errors = append(meta.Errors, fmt.Sprintf("%s is not mapped: %s", entry.ID, entry.Reason))
		}
	}
	if counts["Total"] != counts["Killed"]+counts["Survived"] {
		meta.Errors = append(meta.Errors, fmt.Sprintf("log Total %d != Killed %d + Survived %d", counts["Total"], counts["Killed"], counts["Survived"]))
	}
	if len(blocks) != counts["Survived"] {
		meta.Errors = append(meta.Errors, fmt.Sprintf("log prints %d survivor blocks but reports Survived %d", len(blocks), counts["Survived"]))
	}
	if genErr != nil {
		return nil
	}
	if len(generated) != counts["Total"] {
		meta.Errors = append(meta.Errors, fmt.Sprintf("earlier run generated %d identities but the log's Total is %d", len(generated), counts["Total"]))
	}
	killed := len(generated) - len(survivors)
	if killed != counts["Killed"] {
		meta.Errors = append(meta.Errors, fmt.Sprintf("generated minus mapped survivors is %d, but the log reports Killed %d", killed, counts["Killed"]))
	}
	if len(meta.Errors) > 0 {
		// An inference that disagrees with the log is not evidence of any verdict.
		meta.Limitations = append(meta.Limitations, "inferred KILLED rows withheld because a consistency check failed")
		return nil
	}
	info.KilledInferred = killed
	i := 0
	for _, k := range generated {
		if _, survived := survivors[k]; survived {
			continue
		}
		k := k
		meta.Entries = append(meta.Entries, externalEntry{
			ID:           fmt.Sprintf("inferred-killed[%d]", i),
			SourceFile:   k.File,
			NativeType:   k.Type,
			Line:         k.Line,
			Column:       k.Column,
			NativeStatus: "KILLED (inferred)",
			Status:       "KILLED",
			Key:          &k,
			Reason:       "not printed as surviving in the log; identity taken from the earlier run's generated set",
			Raw:          json.RawMessage("null"),
		})
		i++
	}
	return nil
}
