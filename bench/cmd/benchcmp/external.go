package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type externalEntry struct {
	ID             string          `json:"id"`
	SourceFile     string          `json:"source_file,omitempty"`
	NativeType     string          `json:"native_type,omitempty"`
	Line           int             `json:"line,omitempty"`
	Column         int             `json:"column,omitempty"`
	Original       string          `json:"original,omitempty"`
	Mutated        string          `json:"mutated,omitempty"`
	NativeStatus   string          `json:"native_status"`
	Status         string          `json:"status"`
	ObservedStatus string          `json:"observed_status,omitempty"`
	Key            *key            `json:"key,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	Raw            json.RawMessage `json:"raw"`
}

// externalGenerated records the earlier-run identity set an Ooze log is
// reconciled against, and how many KILLED rows were inferred from it.
type externalGenerated struct {
	Path           string `json:"path"`
	SHA256         string `json:"sha256"`
	Identities     int    `json:"identities"`
	KilledInferred int    `json:"killed_inferred"`
}

type externalMeta struct {
	Tool                   string             `json:"tool"`
	RawPath                string             `json:"raw_path"`
	LogPath                string             `json:"log_path,omitempty"`
	NativeTotal            int                `json:"native_total"`
	NativeRecords          int                `json:"native_records"`
	NativeTotalDiscrepancy int                `json:"native_total_discrepancy"`
	NativeStatuses         map[string]int     `json:"native_statuses"`
	NativeSummary          json.RawMessage    `json:"native_summary,omitempty"`
	Generated              *externalGenerated `json:"generated,omitempty"`
	Mapped                 int                `json:"mapped"`
	Unmapped               int                `json:"unmapped"`
	Entries                []externalEntry    `json:"entries"`
	Errors                 []string           `json:"errors"`
	Limitations            []string           `json:"limitations"`
}

type avitoExternalMutant struct {
	Mutator struct {
		Name     string `json:"mutatorName"`
		Original string `json:"originalSourceCode"`
		Mutated  string `json:"mutatedSourceCode"`
		File     string `json:"originalFilePath"`
		Line     int    `json:"originalStartLine"`
	} `json:"mutator"`
}

type gomuExternalMutant struct {
	ID       string `json:"id"`
	File     string `json:"filePath"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Type     string `json:"type"`
	Original string `json:"original"`
	Mutated  string `json:"mutated"`
}

func runExternalNormalize(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("external-normalize", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tool := fs.String("tool", "", "avito, gomu, ooze or ooze-log")
	raw := fs.String("raw", "", "native report, Ooze records directory, or (ooze-log) the Ooze native log")
	dir := fs.String("dir", "", "original module root")
	pkg := fs.String("pkg", "", "single target package")
	out := fs.String("out", "", "normalized JSON path")
	metaPath := fs.String("meta", "", "metadata JSON path")
	logPath := fs.String("log", "", "native log path (kept in the metadata; used as the native summary by ooze)")
	generated := fs.String("generated", "", "earlier Ooze run's normalized report whose identities are the generated set (ooze-log only)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	valid := *tool == "avito" || *tool == "gomu" || *tool == "ooze" || *tool == "ooze-log"
	if fs.NArg() != 0 || !valid || *raw == "" || *dir == "" || *pkg == "" || *out == "" || *metaPath == "" ||
		(*tool == "ooze-log") != (*generated != "") {
		fmt.Fprintln(stderr, "external-normalize: need -tool avito|gomu|ooze|ooze-log -raw PATH -dir ROOT -pkg PACKAGE -out JSON -meta JSON [-log LOG] [-generated EARLIER_NORMALIZED.json, required by and only for ooze-log]")
		return 2
	}
	meta := externalMeta{Tool: *tool, RawPath: *raw, LogPath: *logPath, NativeStatuses: map[string]int{}, Entries: []externalEntry{}, Errors: []string{}, Limitations: []string{}}
	sources, err := loadExternalSources(*dir, *pkg)
	if err == nil {
		switch *tool {
		case "avito":
			err = normalizeAvito(*raw, sources, &meta)
		case "gomu":
			err = normalizeGomu(*raw, sources, &meta)
		case "ooze":
			err = normalizeOoze(*raw, *logPath, sources, &meta)
		case "ooze-log":
			err = normalizeOozeLog(*raw, *generated, *pkg, sources, &meta)
		}
	}
	if err != nil {
		meta.Errors = append(meta.Errors, err.Error())
	}
	meta.NativeRecords = len(meta.Entries)
	meta.NativeTotalDiscrepancy = meta.NativeTotal - meta.NativeRecords
	if meta.NativeTotalDiscrepancy != 0 {
		meta.Limitations = append(meta.Limitations, fmt.Sprintf("native total %d differs from %d detailed records by %+d; missing identities cannot be reconstructed", meta.NativeTotal, meta.NativeRecords, meta.NativeTotalDiscrepancy))
	}
	var report jsonReport
	report.Files = make([]struct {
		FileName  string `json:"file_name"`
		Mutations []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		} `json:"mutations"`
	}, 0)
	// Keep every row, including duplicate identities and conflicting statuses.
	// Existing parseSet owns conflict arbitration, not this adapter.
	for _, entry := range meta.Entries {
		if entry.Key == nil {
			meta.Unmapped++
			continue
		}
		meta.Mapped++
		report.Files = append(report.Files, struct {
			FileName  string `json:"file_name"`
			Mutations []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
				Line   int    `json:"line"`
				Column int    `json:"column"`
			} `json:"mutations"`
		}{FileName: entry.Key.File})
		i := len(report.Files) - 1
		report.Files[i].Mutations = append(report.Files[i].Mutations, struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		}{entry.Key.Type, entry.Status, entry.Key.Line, entry.Key.Column})
	}
	if writeErr := writeExternalJSON(*out, report); writeErr != nil {
		fmt.Fprintf(stderr, "external-normalize: %v\n", writeErr)
		return 2
	}
	if writeErr := writeExternalJSON(*metaPath, meta); writeErr != nil {
		fmt.Fprintf(stderr, "external-normalize: %v\n", writeErr)
		return 2
	}
	fmt.Fprintf(stdout, "%s: native_total=%d native_records=%d mapped=%d unmapped=%d\n", *tool, meta.NativeTotal, meta.NativeRecords, meta.Mapped, meta.Unmapped)
	if len(meta.Errors) > 0 {
		fmt.Fprintf(stderr, "external-normalize: %s\n", strings.Join(meta.Errors, "; "))
		return 2
	}
	return 0
}

func writeExternalJSON(filename string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filename, append(data, '\n'), 0o644)
}

func externalStatus(native string) string {
	switch normalizeStatus(native) {
	case "KILLED":
		return "KILLED"
	case "SURVIVED", "ESCAPED", "LIVED":
		return "LIVED"
	case "TIMED OUT", "TIMEOUT", "TIMEOUTED":
		return timedOut
	case "NOT VIABLE":
		return notViable
	case "ERROR", "ERRORED":
		return "ERROR"
	default:
		return "UNKNOWN"
	}
}

func finishExternalEntry(entry *externalEntry, k key, err error) {
	if err != nil {
		entry.Reason = err.Error()
		return
	}
	entry.Key = &k
}

func normalizeAvito(filename string, sources *externalSources, meta *externalMeta) error {
	data, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	var raw struct {
		Stats     json.RawMessage   `json:"stats"`
		Escaped   []json.RawMessage `json:"escaped"`
		Timeouted []json.RawMessage `json:"timeouted"`
		Killed    []json.RawMessage `json:"killed"`
		Errored   []json.RawMessage `json:"errored"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var stats struct {
		Total      *int `json:"totalMutantsCount"`
		Killed     int  `json:"killedCount"`
		NotCovered int  `json:"notCoveredCount"`
		Escaped    int  `json:"escapedCount"`
		Error      int  `json:"errorCount"`
		Skipped    int  `json:"skippedCount"`
		Timeout    int  `json:"timeOutCount"`
	}
	if err := json.Unmarshal(raw.Stats, &stats); err != nil {
		return fmt.Errorf("Avito stats: %w", err)
	}
	if stats.Total == nil {
		return fmt.Errorf("Avito stats missing totalMutantsCount")
	}
	meta.NativeTotal = *stats.Total
	meta.NativeSummary = raw.Stats
	meta.NativeStatuses = map[string]int{"KILLED": stats.Killed, "ESCAPED": stats.Escaped, "ERRORED": stats.Error, "SKIPPED": stats.Skipped, "TIMEOUTED": stats.Timeout, "NOT COVERED": stats.NotCovered}
	meta.Limitations = append(meta.Limitations, "Avito v2.3.1 omits SKIP and deduplicated identities from report arrays; native TotalCount also omits timeout/not-covered counters", "Avito built-in runner treats go test exit 1 as KILLED, including compilation/test timeout failures; detailed processOutput is a verdict summary, not raw go test output")
	for _, group := range []struct {
		status string
		rows   []json.RawMessage
	}{{"ESCAPED", raw.Escaped}, {"TIMEOUTED", raw.Timeouted}, {"KILLED", raw.Killed}, {"ERRORED", raw.Errored}} {
		for i, row := range group.rows {
			entry := externalEntry{ID: fmt.Sprintf("%s[%d]", strings.ToLower(group.status), i), NativeStatus: group.status, Status: externalStatus(group.status), Raw: row}
			var native avitoExternalMutant
			if err := json.Unmarshal(row, &native); err != nil {
				entry.Reason = "invalid native record: " + err.Error()
			} else {
				m := native.Mutator
				entry.SourceFile, entry.NativeType, entry.Line = m.File, m.Name, m.Line
				entry.Original, entry.Mutated = m.Original, m.Mutated
				rel, mapErr := sources.sourcePath(m.File, "avito")
				if mapErr != nil {
					entry.Reason = mapErr.Error()
				} else {
					k, mapErr := exactExternalMutation(rel, sources.files[rel], []byte(m.Original), []byte(m.Mutated))
					finishExternalEntry(&entry, k, mapErr)
				}
			}
			meta.Entries = append(meta.Entries, entry)
		}
	}
	return nil
}

func normalizeGomu(filename string, sources *externalSources, meta *externalMeta) error {
	data, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	var raw struct {
		Total      *int              `json:"totalMutants"`
		Statistics json.RawMessage   `json:"statistics"`
		Results    []json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw.Total == nil {
		return fmt.Errorf("Gomu report missing totalMutants")
	}
	meta.NativeTotal = *raw.Total
	meta.NativeSummary = raw.Statistics
	meta.Limitations = append(meta.Limitations, "Gomu native node-start positions are resolved against the baseline AST; ambiguous nodes and non-operator edits remain unmapped", "Gomu supplies original/mutated operator text rather than the full executed mutated source")
	for i, row := range raw.Results {
		entry := externalEntry{ID: fmt.Sprintf("results[%d]", i), NativeStatus: "UNKNOWN", Status: "UNKNOWN", Raw: row}
		var native struct {
			Mutant gomuExternalMutant `json:"mutant"`
			Status string             `json:"status"`
		}
		if err := json.Unmarshal(row, &native); err != nil {
			entry.Reason = "invalid native record: " + err.Error()
		} else {
			m := native.Mutant
			if m.ID != "" {
				entry.ID = m.ID
			}
			entry.SourceFile, entry.NativeType, entry.Line, entry.Column = m.File, m.Type, m.Line, m.Column
			entry.Original, entry.Mutated = m.Original, m.Mutated
			entry.NativeStatus, entry.Status = native.Status, externalStatus(native.Status)
			rel, mapErr := sources.sourcePath(m.File, "gomu")
			if mapErr != nil {
				entry.Reason = mapErr.Error()
			} else {
				k, mapErr := mapGomuMutation(rel, sources.files[rel], m)
				finishExternalEntry(&entry, k, mapErr)
			}
		}
		meta.NativeStatuses[entry.NativeStatus]++
		meta.Entries = append(meta.Entries, entry)
	}
	return nil
}

var externalANSI = regexp.MustCompile(`\x1b\[[0-9;]*m`)
var oozeNativeCount = regexp.MustCompile(`┃ • (Total|Killed|Survived):\s+([0-9]+)`)

func normalizeOoze(dir, logPath string, sources *externalSources, meta *externalMeta) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	meta.Limitations = append(meta.Limitations, "Ooze counts any unsuccessful configured test command as KILLED; independent observed_status retains build/timeout/error evidence", "external-test source observation and JSON/output recording overhead is included in Ooze wall time; only target-package immediate non-test sources are observed")
	for _, file := range entries {
		if file.IsDir() || !strings.HasPrefix(file.Name(), "execution-") || !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		filename := filepath.Join(dir, file.Name())
		data, err := os.ReadFile(filename)
		entry := externalEntry{ID: file.Name(), NativeStatus: "UNKNOWN", Status: "ERROR", Raw: json.RawMessage("null")}
		if err != nil {
			entry.Reason = fmt.Sprintf("read execution record: %v", err)
			meta.Errors = append(meta.Errors, filename+": "+entry.Reason)
			meta.NativeStatuses[entry.NativeStatus]++
			meta.Entries = append(meta.Entries, entry)
			continue
		}
		entry.Raw = data
		var record externalTestRecord
		if err := json.Unmarshal(data, &record); err != nil {
			entry.Raw, _ = json.Marshal(string(data))
			entry.Reason = fmt.Sprintf("invalid execution record: %v", err)
			meta.Errors = append(meta.Errors, filename+": "+entry.Reason)
			meta.NativeStatuses[entry.NativeStatus]++
			meta.Entries = append(meta.Entries, entry)
			continue
		}
		entry.NativeStatus = record.NativeStatus
		entry.Status = externalStatus(record.NativeStatus)
		entry.ObservedStatus = record.ObservedStatus
		if !record.Complete {
			meta.Errors = append(meta.Errors, filename+": incomplete execution record")
		}
		for _, failure := range record.Errors {
			meta.Errors = append(meta.Errors, filename+": "+failure)
		}
		if record.ObservedStatus == "ERROR" || record.ObservedStatus == "INTERRUPTED" {
			meta.Errors = append(meta.Errors, filename+": observed execution status "+record.ObservedStatus)
		}
		// A failed adapter is not evidence that the target's tests killed a
		// mutant. Preserve Ooze's native failing-command verdict separately.
		if !record.Complete || len(record.Errors) > 0 || record.ObservedStatus == "ERROR" || record.ObservedStatus == "INTERRUPTED" {
			entry.Status = "ERROR"
		}
		if record.Package != sourcesPackage(sources) {
			entry.Reason = fmt.Sprintf("record package %q does not match target %q", record.Package, sourcesPackage(sources))
			meta.Errors = append(meta.Errors, filename+": "+entry.Reason)
		} else if len(record.Errors) > 0 {
			entry.Reason = "observer errors: " + strings.Join(record.Errors, "; ")
		} else if len(record.Changes) != 1 {
			entry.Reason = fmt.Sprintf("execution changes %d source files, want exactly one", len(record.Changes))
		} else {
			change := record.Changes[0]
			entry.SourceFile, entry.Original, entry.Mutated = change.File, change.Original, change.Mutated
			rel, mapErr := sources.sourcePath(change.File, "ooze")
			if mapErr != nil {
				entry.Reason = mapErr.Error()
			} else {
				k, mapErr := exactExternalMutation(rel, sources.files[rel], []byte(change.Original), []byte(change.Mutated))
				finishExternalEntry(&entry, k, mapErr)
			}
		}
		meta.NativeStatuses[entry.NativeStatus]++
		meta.Entries = append(meta.Entries, entry)
	}
	meta.NativeTotal = len(meta.Entries)
	if logPath == "" {
		meta.Limitations = append(meta.Limitations, "no native Ooze log supplied; native total is execution-record count, not independently confirmed")
		return nil
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for _, match := range oozeNativeCount.FindAllStringSubmatch(externalANSI.ReplaceAllString(string(data), ""), -1) {
		n, err := strconv.Atoi(match[2])
		if err != nil {
			return err
		}
		counts[match[1]] = n
	}
	if len(counts) != 3 {
		meta.Errors = append(meta.Errors, "Ooze native summary missing/incomplete; execution count is not proof of a completed native run")
		return fmt.Errorf("Ooze native log does not contain Total, Killed and Survived summary counts")
	}
	meta.NativeTotal = counts["Total"]
	meta.NativeSummary, err = json.Marshal(counts)
	if err != nil {
		return err
	}
	observedKilled, observedSurvived := meta.NativeStatuses["KILLED"], meta.NativeStatuses["SURVIVED"]
	if observedKilled != counts["Killed"] || observedSurvived != counts["Survived"] {
		meta.Limitations = append(meta.Limitations, fmt.Sprintf("Ooze native summary KILLED=%d SURVIVED=%d differs from execution records KILLED=%d SURVIVED=%d", counts["Killed"], counts["Survived"], observedKilled, observedSurvived))
	}
	meta.NativeStatuses = map[string]int{"KILLED": counts["Killed"], "SURVIVED": counts["Survived"]}
	return nil
}

func sourcesPackage(s *externalSources) string {
	if s.pkgDir == "." {
		return "."
	}
	return "./" + s.pkgDir
}
