// This file is the survivor mode, which checks whether the mutants gokaiju
// left LIVED point at real test gaps. survivor-list turns gokaiju reports into
// a list of surviving mutants (and says which survived every report);
// survivor-check runs one added test against the unmodified source and against
// one mutant of it. Both runs go through a go build overlay, so no source
// tree is written: the added test is overlaid into the package, and the
// mutant is the mutated source overlaid over the original file. A survivor is
// a demonstrated gap only when the added test passes on the original and fails
// on the mutant.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/senna-lang/gokaiju/internal/procgroup"
)

// survivorDirNote is written to the survivor list: the source directory it was
// built from is not part of the list, because it is a path on one machine.
const survivorDirNote = "source path is informational"

// Stability of a surviving mutant over the reports given to survivor-list.
const (
	survivorStable   = "stable"   // LIVED in every report
	survivorUnstable = "unstable" // LIVED in some reports, not in all
)

// survivorMutant is one mutant that was LIVED in at least one report.
type survivorMutant struct {
	ID          string `json:"id"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Column      int    `json:"column"`
	Type        string `json:"type"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
	SourceLine  string `json:"source_line"`
	MutatedLine string `json:"mutated_line"`
	LivedIn     int    `json:"lived_in"`
	Of          int    `json:"of"`
	Stability   string `json:"stability"`
}

// survivorList is the file survivor-list writes.
type survivorList struct {
	Target  string           `json:"target"`
	Commit  string           `json:"commit"`
	DirNote string           `json:"dir_note"`
	Reports []string         `json:"reports"`
	Mutants []survivorMutant `json:"mutants"`
}

// survivorID names a mutant: the target, the file with its slashes replaced by
// dashes, and the position and type.
func survivorID(target string, k key) string {
	return fmt.Sprintf("%s/%s-L%d-C%d-%s", target, strings.ReplaceAll(k.File, "/", "-"), k.Line, k.Column, k.Type)
}

// lineStart returns the byte offset where the 1-based line begins.
func lineStart(src []byte, line int) (int, bool) {
	if line < 1 {
		return 0, false
	}
	off := 0
	for i := 1; i < line; i++ {
		n := bytes.IndexByte(src[off:], '\n')
		if n < 0 {
			return 0, false
		}
		off += n + 1
	}
	return off, true
}

// lineText returns the 1-based line of src without surrounding space.
func lineText(src []byte, line int) string {
	start, ok := lineStart(src, line)
	if !ok {
		return ""
	}
	end := len(src)
	if n := bytes.IndexByte(src[start:], '\n'); n >= 0 {
		end = start + n
	}
	return strings.TrimSpace(string(src[start:end]))
}

// describeMutation says which operator the mutation replaced and with what.
// mutated is the output of mutate for the same position: it has the token
// stream of src with one operator changed, so the token at the same index is
// the replacement.
func describeMutation(src, mutated []byte, line, col int) (original, replacement string, err error) {
	start, ok := lineStart(src, line)
	if !ok {
		return "", "", fmt.Errorf("no line %d", line)
	}
	offset := start + col - 1
	before, _ := scanTokens(src)
	after, _ := scanTokens(mutated)
	if len(before) != len(after) {
		return "", "", fmt.Errorf("%d:%d: the mutated source has %d tokens, want %d", line, col, len(after), len(before))
	}
	for i := range before {
		if before[i].off == offset {
			return before[i].tok.String(), after[i].tok.String(), nil
		}
	}
	return "", "", fmt.Errorf("%d:%d: no token at the operator position", line, col)
}

// buildSurvivorList reads the reports and describes every mutant that is LIVED
// in at least one of them. srcDir holds the module the reports were made on.
func buildSurvivorList(srcDir, target, commit string, reports []string) (survivorList, error) {
	seen := map[string]bool{}
	lived := map[key]int{}
	names := make([]string, 0, len(reports))
	for _, r := range reports {
		abs, err := filepath.Abs(r)
		if err != nil {
			return survivorList{}, err
		}
		if seen[abs] {
			return survivorList{}, fmt.Errorf("report %s given twice: it would count as two independent runs", r)
		}
		seen[abs] = true
		set, err := loadSet(r, "")
		if err != nil {
			return survivorList{}, fmt.Errorf("%s: %w", r, err)
		}
		for k, st := range set.Status {
			if st == "LIVED" {
				lived[k]++
			}
		}
		names = append(names, filepath.Base(r))
	}
	keys := make([]key, 0, len(lived))
	for k := range lived {
		keys = append(keys, k)
	}
	sortKeys(keys)

	list := survivorList{Target: target, Commit: commit, DirNote: survivorDirNote, Reports: names, Mutants: []survivorMutant{}}
	sources := map[string][]byte{}
	for _, k := range keys {
		srcPath := filepath.Join(srcDir, filepath.FromSlash(k.File))
		src, ok := sources[k.File]
		if !ok {
			var err error
			if src, err = os.ReadFile(srcPath); err != nil {
				return survivorList{}, err
			}
			sources[k.File] = src
		}
		mutated, err := mutate(srcPath, src, k.Line, k.Column, k.Type)
		if err != nil {
			return survivorList{}, fmt.Errorf("mutant %s: %w", k, err)
		}
		from, to, err := describeMutation(src, mutated, k.Line, k.Column)
		if err != nil {
			return survivorList{}, fmt.Errorf("mutant %s: %w", k, err)
		}
		m := survivorMutant{
			ID: survivorID(target, k), File: k.File, Line: k.Line, Column: k.Column, Type: k.Type,
			Original: from, Replacement: to,
			SourceLine: lineText(src, k.Line), MutatedLine: lineText(mutated, k.Line),
			LivedIn: lived[k], Of: len(reports), Stability: survivorUnstable,
		}
		if m.LivedIn == m.Of {
			m.Stability = survivorStable
		}
		list.Mutants = append(list.Mutants, m)
	}
	return list, nil
}

// createNew writes data to a file that must not exist yet.
func createNew(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// repeatedFlag collects every use of a flag that may be given more than once.
type repeatedFlag []string

func (r *repeatedFlag) String() string { return strings.Join(*r, ",") }
func (r *repeatedFlag) Set(v string) error {
	*r = append(*r, v)
	return nil
}

func runSurvivorList(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("benchcmp survivor-list", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "module directory the reports were made on")
	target := flags.String("target", "", "target name used in mutant ids")
	commit := flags.String("commit", "", "commit of the target the reports were made on")
	out := flags.String("out", "", "survivor list to write; must not exist")
	var reports repeatedFlag
	flags.Var(&reports, "report", "gokaiju report; repeat for every run")
	if flags.Parse(args) != nil {
		return 2
	}
	if flags.NArg() != 0 || *dir == "" || *target == "" || *commit == "" || *out == "" || len(reports) == 0 {
		fmt.Fprintln(stderr, "benchcmp survivor-list: need -dir, -target, -commit, -out and at least one -report")
		return 2
	}
	if st, err := os.Stat(*dir); err != nil || !st.IsDir() {
		fmt.Fprintf(stderr, "benchcmp survivor-list: -dir %s is not a directory\n", *dir)
		return 2
	}
	if _, err := os.Lstat(*out); err == nil {
		fmt.Fprintf(stderr, "benchcmp survivor-list: %s exists; it is never overwritten\n", *out)
		return 2
	}
	list, err := buildSurvivorList(*dir, *target, *commit, reports)
	if err != nil {
		fmt.Fprintf(stderr, "benchcmp survivor-list: %v\n", err)
		return 2
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err == nil {
		err = createNew(*out, append(data, '\n'))
	}
	if err != nil {
		fmt.Fprintf(stderr, "benchcmp survivor-list: %v\n", err)
		return 2
	}
	stable := 0
	for _, m := range list.Mutants {
		if m.Stability == survivorStable {
			stable++
		}
	}
	fmt.Fprintf(stdout, "survivors: %d (stable %d, unstable %d) in %d reports\n", len(list.Mutants), stable, len(list.Mutants)-stable, len(reports))
	return 0
}

// survivorRun is what one go test run left behind.
type survivorRun struct {
	Command     []string `json:"command"`
	Exit        int      `json:"exit"` // -1 when go test was killed by a signal
	Seconds     float64  `json:"seconds"`
	Log         string   `json:"log"`
	PassedTests []string `json:"passed_tests"`
	FailedTests []string `json:"failed_tests"`
	BuildFailed bool     `json:"build_failed"`
	TimedOut    bool     `json:"timed_out"`
}

var (
	reSurvivorResult  = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL): (\S+) \(`)
	reSurvivorStarted = regexp.MustCompile(`(?m)^\s*=== RUN `)
)

// readSurvivorRun fills in what the output of `go test -v` shows: which tests
// passed and failed (subtests included), and whether the package failed to
// build or ran into a time limit. A package that failed to build either says
// so ([build failed], [setup failed]) or shows compiler messages although no
// test started.
func readSurvivorRun(r *survivorRun, out string, killed bool) {
	r.PassedTests, r.FailedTests = []string{}, []string{}
	for _, m := range reSurvivorResult.FindAllStringSubmatch(out, -1) {
		if m[1] == "PASS" {
			r.PassedTests = append(r.PassedTests, m[2])
		} else {
			r.FailedTests = append(r.FailedTests, m[2])
		}
	}
	r.BuildFailed = r.Exit != 0 && (reBuildFailed.MatchString(out) || (!reSurvivorStarted.MatchString(out) && reCompileLoc.MatchString(out)))
	r.TimedOut = killed || reTimedOut.MatchString(out)
}

// runSurvivorGoTest runs `go <args>` in dir, writes its output to logPath and
// reads the result. The go command runs in a process group of its own that is
// killed a minute after the time limit as a backstop and once more when go
// test is done, so nothing it started outlives the run. An error means the run
// cannot be trusted: go test did not start, or something it started remains.
func runSurvivorGoTest(dir string, args []string, timeout time.Duration, logPath string) (survivorRun, error) {
	run := survivorRun{Command: append([]string{"go"}, args...), Log: filepath.Base(logPath)}
	ctx, cancel := context.WithTimeout(context.Background(), timeout+time.Minute)
	defer cancel()
	var killed atomic.Bool
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	procgroup.Configure(cmd, func() { killed.Store(true) })
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return run, err
	}
	waitErr := cmd.Wait()
	run.Seconds = time.Since(start).Seconds()
	gone, err := procgroup.KillAndWait(cmd.Process, 2*time.Second)
	if err != nil {
		return run, fmt.Errorf("stop the process group: %w", err)
	}
	if !gone {
		return run, errors.New("the go test process group did not exit")
	}
	var exitErr *exec.ExitError
	if waitErr != nil && !killed.Load() && !errors.As(waitErr, &exitErr) && !errors.Is(waitErr, exec.ErrWaitDelay) {
		return run, waitErr
	}
	if cmd.ProcessState == nil {
		return run, fmt.Errorf("wait: %w", waitErr)
	}
	run.Exit = cmd.ProcessState.ExitCode()
	if err := os.WriteFile(logPath, out.Bytes(), 0o644); err != nil {
		return run, err
	}
	readSurvivorRun(&run, out.String(), killed.Load())
	return run, nil
}

// survivorEvidence is NEWDIR/evidence.json. The operator text is named
// original_operator and replacement_operator because original and mutant are
// the two runs.
type survivorEvidence struct {
	File             string      `json:"file"`
	Line             int         `json:"line"`
	Column           int         `json:"column"`
	Type             string      `json:"type"`
	OriginalOperator string      `json:"original_operator"`
	ReplacementOp    string      `json:"replacement_operator"`
	TestFile         string      `json:"test_file"`
	TestSHA256       string      `json:"test_sha256"`
	RunRegex         string      `json:"run_regex"`
	Pkg              string      `json:"pkg"`
	GoVersion        string      `json:"go_version"`
	GoFlags          string      `json:"goflags"`
	GoToolchain      string      `json:"gotoolchain"`
	Original         survivorRun `json:"original"`
	Mutant           survivorRun `json:"mutant"`
	Demonstrated     bool        `json:"demonstrated"`
	Reason           string      `json:"reason"`
}

// judgeSurvivor says whether the two runs demonstrate a test gap: the added
// test passes on the original source and fails on the mutant. Otherwise the
// reason says what is missing.
func judgeSurvivor(orig, mut survivorRun) (bool, string) {
	describe := func(r survivorRun) string {
		switch {
		case r.TimedOut:
			return "timed out"
		case r.BuildFailed:
			return "did not build"
		}
		return fmt.Sprintf("exit %d", r.Exit)
	}
	switch {
	case orig.Exit != 0:
		return false, fmt.Sprintf("the added test does not pass on the original source (%s)", describe(orig))
	case len(orig.PassedTests) == 0:
		return false, "no test passed on the original source: -run selected nothing"
	case len(orig.FailedTests) > 0:
		return false, fmt.Sprintf("tests failed on the original source: %s", strings.Join(orig.FailedTests, ", "))
	case mut.Exit == 0:
		return false, "the mutant passes the added test: it does not detect the mutant"
	case mut.BuildFailed:
		return false, "the mutant did not build: a compile error is not a test failure"
	case mut.TimedOut:
		return false, "the mutant run timed out: a time limit is not a test failure"
	}
	passed := map[string]bool{}
	for _, name := range orig.PassedTests {
		passed[name] = true
	}
	var detected []string
	for _, name := range mut.FailedTests {
		if passed[name] {
			detected = append(detected, name)
		}
	}
	if len(detected) == 0 {
		return false, fmt.Sprintf("the mutant run failed (%s) but no test that passes on the original source failed", describe(mut))
	}
	return true, fmt.Sprintf("passes on the original source, fails on the mutant: %s", strings.Join(detected, ", "))
}

// survivorCheckSpec is the command line of survivor-check.
type survivorCheckSpec struct {
	Dir, Pkg, File string
	Line, Col      int
	Type           string
	TestFile, Run  string
	Out            string
	Timeout        time.Duration
}

func runSurvivorCheck(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("benchcmp survivor-check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var spec survivorCheckSpec
	flags.StringVar(&spec.Dir, "dir", "", "module directory of the source; never written")
	flags.StringVar(&spec.Pkg, "pkg", "", "package to test")
	flags.StringVar(&spec.File, "file", "", "mutated file, relative to -dir")
	flags.IntVar(&spec.Line, "line", 0, "line of the mutated operator")
	flags.IntVar(&spec.Col, "col", 0, "byte column of the mutated operator")
	flags.StringVar(&spec.Type, "type", "", "mutation type")
	flags.StringVar(&spec.TestFile, "test", "", "added test file, overlaid next to the mutated file")
	flags.StringVar(&spec.Run, "run", "", "go test -run expression selecting the added test")
	flags.StringVar(&spec.Out, "out", "", "new directory for the evidence; must not exist")
	flags.DurationVar(&spec.Timeout, "timeout", 120*time.Second, "go test time limit of each run")
	if flags.Parse(args) != nil {
		return 2
	}
	if flags.NArg() != 0 || spec.Dir == "" || spec.Pkg == "" || spec.File == "" || spec.Line < 1 || spec.Col < 1 ||
		spec.Type == "" || spec.TestFile == "" || spec.Run == "" || spec.Out == "" || spec.Timeout <= 0 {
		fmt.Fprintln(stderr, "benchcmp survivor-check: need -dir, -pkg, -file, -line, -col, -type, -test, -run, -out and a positive -timeout")
		return 2
	}
	ev, err := survivorCheck(spec)
	if err != nil {
		fmt.Fprintf(stderr, "benchcmp survivor-check: %v\n", err)
		return 2
	}
	fmt.Fprintf(stdout, "demonstrated: %t\nreason: %s\nevidence: %s\n", ev.Demonstrated, ev.Reason, filepath.Join(spec.Out, "evidence.json"))
	if !ev.Demonstrated {
		return 1
	}
	return 0
}

// inside reports whether name is dir or below it. Both must be absolute.
func inside(dir, name string) bool {
	rel, err := filepath.Rel(dir, name)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolveBelowExisting resolves the symlinks of the part of name that exists
// and keeps the rest as it is, so a directory that is not there yet still gets
// the path it would have.
func resolveBelowExisting(name string) (string, error) {
	var rest []string
	for {
		real, err := filepath.EvalSymlinks(name)
		if err == nil {
			return filepath.Join(append([]string{real}, rest...)...), nil
		}
		parent := filepath.Dir(name)
		if !errors.Is(err, os.ErrNotExist) || parent == name {
			return "", err
		}
		rest = append([]string{filepath.Base(name)}, rest...)
		name = parent
	}
}

// survivorCheck runs the added test on the original source and on the mutant
// and writes the evidence to spec.Out. All arguments are checked before the
// output directory is created. An error means the check could not be carried
// out; a test that does not demonstrate the gap is not an error.
func survivorCheck(spec survivorCheckSpec) (survivorEvidence, error) {
	var ev survivorEvidence
	absDir, err := filepath.Abs(spec.Dir)
	if err != nil {
		return ev, err
	}
	if st, err := os.Stat(absDir); err != nil || !st.IsDir() {
		return ev, fmt.Errorf("-dir %s is not a directory", spec.Dir)
	}
	if strings.HasPrefix(spec.Pkg, "-") {
		return ev, fmt.Errorf("-pkg %q looks like a flag", spec.Pkg)
	}
	file := path.Clean(filepath.ToSlash(spec.File))
	if path.IsAbs(file) || file == "." || file == ".." || strings.HasPrefix(file, "../") {
		return ev, fmt.Errorf("-file %q must be a path below -dir", spec.File)
	}
	srcPath := filepath.Join(absDir, filepath.FromSlash(file))
	testBase := filepath.Base(spec.TestFile)
	if !strings.HasSuffix(testBase, "_test.go") || strings.HasPrefix(testBase, "_") || strings.HasPrefix(testBase, ".") {
		return ev, fmt.Errorf("-test %s: go only builds files named *_test.go that do not start with _ or .", spec.TestFile)
	}
	testDest := filepath.Join(filepath.Dir(srcPath), testBase)
	if _, err := os.Lstat(testDest); err == nil {
		return ev, fmt.Errorf("%s exists: the added test would shadow it", testDest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return ev, err
	}
	testSrc, err := os.ReadFile(spec.TestFile)
	if err != nil {
		return ev, err
	}
	src, err := os.ReadFile(srcPath)
	if err != nil {
		return ev, err
	}
	mutated, err := mutate(srcPath, src, spec.Line, spec.Col, spec.Type)
	if err != nil {
		return ev, err
	}
	from, to, err := describeMutation(src, mutated, spec.Line, spec.Col)
	if err != nil {
		return ev, err
	}

	absOut, err := filepath.Abs(spec.Out)
	if err != nil {
		return ev, err
	}
	if _, err := os.Lstat(absOut); err == nil {
		return ev, fmt.Errorf("-out %s exists; evidence is never replaced", spec.Out)
	}
	realDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return ev, err
	}
	realOut, err := resolveBelowExisting(absOut)
	if err != nil {
		return ev, err
	}
	if inside(realDir, realOut) {
		return ev, fmt.Errorf("-out %s is inside -dir: the source tree is never written", spec.Out)
	}
	verCmd := exec.Command("go", "version")
	verCmd.Dir = absDir
	version, err := verCmd.Output()
	if err != nil {
		return ev, fmt.Errorf("go version: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
		return ev, err
	}
	if err := os.Mkdir(absOut, 0o755); err != nil {
		return ev, err
	}
	// Stored as text: a *_test.go under bench/results would join the repository's own go test ./... run.
	testCopy := filepath.Join(absOut, testBase+".txt")
	mutatedCopy := filepath.Join(absOut, "mutated_source.go.txt")
	overlays := [2]string{filepath.Join(absOut, "overlay-original.json"), filepath.Join(absOut, "overlay-mutant.json")}
	if err := os.WriteFile(testCopy, testSrc, 0o644); err != nil {
		return ev, err
	}
	if err := os.WriteFile(mutatedCopy, mutated, 0o644); err != nil {
		return ev, err
	}
	for i, replace := range []map[string]string{
		{testDest: testCopy},
		{testDest: testCopy, srcPath: mutatedCopy},
	} {
		data, err := json.Marshal(map[string]map[string]string{"Replace": replace})
		if err != nil {
			return ev, err
		}
		if err := os.WriteFile(overlays[i], data, 0o644); err != nil {
			return ev, err
		}
	}

	sum := sha256.Sum256(testSrc)
	ev = survivorEvidence{
		File: file, Line: spec.Line, Column: spec.Col, Type: spec.Type,
		OriginalOperator: from, ReplacementOp: to,
		TestFile: testBase, TestSHA256: hex.EncodeToString(sum[:]), RunRegex: spec.Run, Pkg: spec.Pkg,
		GoVersion: strings.TrimSpace(string(version)), GoFlags: os.Getenv("GOFLAGS"), GoToolchain: os.Getenv("GOTOOLCHAIN"),
	}
	for i, name := range []string{"original", "mutant"} {
		goArgs := []string{"test", "-overlay=" + overlays[i], "-count=1", "-v", "-run", spec.Run, "-timeout", spec.Timeout.String(), spec.Pkg}
		run, err := runSurvivorGoTest(absDir, goArgs, spec.Timeout, filepath.Join(absOut, name+".log"))
		if err != nil {
			return ev, fmt.Errorf("%s run: %w", name, err)
		}
		if i == 0 {
			ev.Original = run
		} else {
			ev.Mutant = run
		}
	}
	ev.Demonstrated, ev.Reason = judgeSurvivor(ev.Original, ev.Mutant)
	data, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		return ev, err
	}
	if err := createNew(filepath.Join(absOut, "evidence.json"), append(data, '\n')); err != nil {
		return ev, err
	}
	return ev, nil
}
