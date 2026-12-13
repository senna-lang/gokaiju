package e2e

import (
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/senna-lang/gokaiju/internal/mutant"
	"github.com/senna-lang/gokaiju/internal/report"
)

// gitEnv is the environment for git in the tests of --diff: the user's and the
// system's configuration are left out, and no repository above the temporary
// directory is found.
func gitEnv(dir string) []string {
	return []string{
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir),
	}
}

// copyOfTestdata copies testdata/<name> to a directory of its own, outside
// gokaiju's repository.
func copyOfTestdata(t *testing.T, name string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, name)
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", name))); err != nil {
		t.Fatal(err)
	}
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitEnv(dir)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// committed is copyOfTestdata as a git repository with one commit.
func committed(t *testing.T, name string) string {
	t.Helper()
	dir := copyOfTestdata(t, name)
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "config", "user.name", "test")
	git(t, dir, "config", "user.email", "test@example.com")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	return dir
}

// replaceInFile replaces the one occurrence of old in the file.
func replaceInFile(t *testing.T, path, old, new string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), old) != 1 {
		t.Fatalf("%s: want exactly one %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// runOn runs gokaiju on dir and returns its output and, when it wrote one, its report.
func runOn(t *testing.T, dir string, extra ...string) (outcome, report.Result) {
	t.Helper()
	reportPath := filepath.Join(t.TempDir(), "report.json")
	args := append(append([]string{}, extra...), "-o", reportPath, dir)
	out := gokaijuEnv(t, 90*time.Second, gitEnv(dir), args...)
	if _, err := os.Stat(reportPath); err != nil {
		return out, report.Result{}
	}
	return out, readReport(t, reportPath)
}

func hasLine(s, line string) bool {
	for _, l := range strings.Split(s, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

// --diff runs only the mutants on changed lines, and gives each the verdict
// the run of all mutants gives it.
func TestDiffRunsOnlyTheMutantsOnChangedLines(t *testing.T) {
	dir := committed(t, "basic")
	src := filepath.Join(dir, "basic.go")
	// One line changed (Sum, whose mutant the tests detect), one added (Triple,
	// which no test calls) and one changed in a file that is never mutated.
	replaceInFile(t, src, "func Sum(a, b int) int { return a + b }", "func Sum(a, b int) int { return b + a }")
	replaceInFile(t, src, "func Flip(x int) int { return -x }", "func Flip(x int) int { return -x }\n\nfunc Triple(x int) int { return x * 3 }")
	replaceInFile(t, filepath.Join(dir, "basic_test.go"), "Sum(2, 3) = %d, want 5", "Sum(2, 3) is %d, want 5")
	before := snapshot(t, dir)

	full, all := runOn(t, dir)
	if full.code != 0 {
		t.Fatalf("run of all mutants exited %d\n%s", full.code, full.stderr)
	}
	out, got := runOn(t, dir, "--diff", "HEAD")
	if out.code != 0 {
		t.Fatalf("exit status %d\nstdout:\n%s\nstderr:\n%s", out.code, out.stdout, out.stderr)
	}

	want := map[string]string{
		operatorAt(t, src, "func Sum(", "+") + ":ARITHMETIC_BASE":    string(mutant.Killed),
		operatorAt(t, src, "func Triple(", "*") + ":ARITHMETIC_BASE": string(mutant.NotCovered),
	}
	statuses := statusOf(got)
	if len(statuses) != len(want) {
		t.Errorf("report has %d mutants, want %d: %v", len(statuses), len(want), statuses)
	}
	allStatuses := statusOf(all)
	for key, status := range want {
		if statuses[key] != status {
			t.Errorf("%s = %q, want %q", key, statuses[key], status)
		}
		if allStatuses[key] != status {
			t.Errorf("%s in the run of all mutants = %q, want %q", key, allStatuses[key], status)
		}
	}
	if got.MutantsKilled != 1 || got.MutantsNotCovered != 1 || got.MutantsLived != 0 {
		t.Errorf("report counts %d killed, %d lived, %d not covered; want 1, 0, 1", got.MutantsKilled, got.MutantsLived, got.MutantsNotCovered)
	}

	total := len(allStatuses)
	if total <= len(want) {
		t.Fatalf("the run of all mutants has only %d", total)
	}
	if line := "diff HEAD: 2 of " + strconv.Itoa(total) + " mutants"; !hasLine(out.stdout, line) {
		t.Errorf("standard output has no line %q:\n%s", line, out.stdout)
	}
	if hasLine(full.stdout, "diff HEAD: 2 of "+strconv.Itoa(total)+" mutants") || strings.Contains(full.stdout, "diff ") {
		t.Errorf("the run without --diff talks about a diff:\n%s", full.stdout)
	}
	if line := lastLine(out.stdout); line != "builds: 1 embedded + 0 fallback" {
		t.Errorf("last line = %q, want %q", line, "builds: 1 embedded + 0 fallback")
	}
	if after := snapshot(t, dir); !sameFiles(before, after) {
		t.Error("the module was changed by the runs")
	}
}

// Without a changed line nothing is built or run, not even the tests.
func TestDiffWithoutChangedLinesBuildsNothing(t *testing.T) {
	dir := committed(t, "redbaseline")

	out, got := runOn(t, dir, "--diff", "HEAD")
	if out.code != 0 {
		t.Fatalf("exit status %d\nstdout:\n%s\nstderr:\n%s", out.code, out.stdout, out.stderr)
	}
	if len(got.Files) != 0 || got.MutantsTotal != 0 {
		t.Errorf("report has %d files and %d mutants, want none", len(got.Files), got.MutantsTotal)
	}
	if !strings.Contains(out.stdout, "diff HEAD: 0 of ") {
		t.Errorf("standard output does not say that no mutant was chosen:\n%s", out.stdout)
	}
	if line := lastLine(out.stdout); line != "builds: 0 embedded + 0 fallback" {
		t.Errorf("last line = %q, want %q", line, "builds: 0 embedded + 0 fallback")
	}

	// The same module without --diff: its tests fail.
	if full, _ := runOn(t, dir); full.code != 2 {
		t.Errorf("without --diff: exit status %d, want 2 (failing tests)", full.code)
	}
}

// A mutant that needs a build of its own is chosen like any other.
func TestDiffChoosesMutantsBuiltOnTheirOwn(t *testing.T) {
	dir := committed(t, "const")
	full, all := runOn(t, dir)
	if full.code != 0 {
		t.Fatalf("run of all mutants exited %d\n%s", full.code, full.stderr)
	}
	// Every line of a file git does not know is new.
	git(t, dir, "rm", "-q", "--cached", "const.go")

	out, got := runOn(t, dir, "--diff", "HEAD")
	if out.code != 0 {
		t.Fatalf("exit status %d\nstdout:\n%s\nstderr:\n%s", out.code, out.stdout, out.stderr)
	}
	want, statuses := statusOf(all), statusOf(got)
	if len(want) == 0 || len(statuses) != len(want) {
		t.Fatalf("report has %d mutants, want the %d of the run of all mutants", len(statuses), len(want))
	}
	for key, status := range want {
		if statuses[key] != status {
			t.Errorf("%s = %q, want %q", key, statuses[key], status)
		}
	}
	if lastLine(out.stdout) != lastLine(full.stdout) || !strings.Contains(lastLine(out.stdout), " fallback") || strings.HasSuffix(lastLine(out.stdout), "+ 0 fallback") {
		t.Errorf("builds: %q with --diff and %q without, want the same and at least one fallback build", lastLine(out.stdout), lastLine(full.stdout))
	}
}

func TestDiffErrors(t *testing.T) {
	dir := committed(t, "basic")
	tests := []struct {
		name string
		dir  string
		ref  string
		want string
	}{
		{"unknown reference", dir, "no-such-ref", "--diff no-such-ref"},
		{"reference that looks like an option", dir, "--output=x", "--diff --output=x"},
		{"not a repository", copyOfTestdata(t, "basic"), "HEAD", "--diff HEAD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, got := runOn(t, tt.dir, "--diff="+tt.ref)
			if out.code != 1 {
				t.Errorf("exit status = %d, want 1\nstdout:\n%s\nstderr:\n%s", out.code, out.stdout, out.stderr)
			}
			if !strings.Contains(out.stderr, tt.want) {
				t.Errorf("standard error does not name the flag (%q):\n%s", tt.want, out.stderr)
			}
			if len(got.Files) != 0 || out.stdout != "" {
				t.Errorf("a report or a summary was written:\n%s", out.stdout)
			}
		})
	}
}

// operatorAt is "file:line:column" of the first op on the line of the file that
// contains marker, as the report names a mutant.
func operatorAt(t *testing.T, path, marker, op string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(data), "\n") {
		if !strings.Contains(line, marker) {
			continue
		}
		col := strings.Index(line, op)
		if col < 0 {
			break
		}
		return filepath.Base(path) + ":" + strconv.Itoa(i+1) + ":" + strconv.Itoa(col+1)
	}
	t.Fatalf("%s: no line with %q and %q", path, marker, op)
	return ""
}

// sameFiles compares two snapshots, leaving out git's own files.
func sameFiles(a, b map[string]string) bool {
	for name := range b {
		if _, ok := a[name]; !ok && !strings.Contains(filepath.ToSlash(name), "/.git/") {
			return false
		}
	}
	for name, content := range a {
		if strings.Contains(filepath.ToSlash(name), "/.git/") {
			continue
		}
		if other, ok := b[name]; !ok || other != content {
			return false
		}
	}
	return true
}

// timingsLineRe is the --timings line: every phase key, six decimal places.
var timingsLineRe = regexp.MustCompile(
	`^timings: other=(\d+\.\d{6})s build=(\d+\.\d{6})s list=(\d+\.\d{6})s ` +
		`suite=(\d+\.\d{6})s solo=(\d+\.\d{6})s mutants=(\d+\.\d{6})s total=(\d+\.\d{6})s$`)

func parseTimingsLine(t *testing.T, stderr string) map[string]float64 {
	t.Helper()
	var found []map[string]float64
	keys := []string{"other", "build", "list", "suite", "solo", "mutants", "total"}
	for _, line := range strings.Split(stderr, "\n") {
		m := timingsLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		got := map[string]float64{}
		for i, key := range keys {
			v, err := strconv.ParseFloat(m[i+1], 64)
			if err != nil {
				t.Fatalf("timings %s: %v", key, err)
			}
			got[key] = v
		}
		found = append(found, got)
	}
	if len(found) != 1 {
		t.Fatalf("want one timings line, got %d\n%s", len(found), stderr)
	}
	return found[0]
}

// --timings is opt-in. On a nonempty fixture the line has every phase to six
// decimals, the subprocess phases are positive, the phases sum to total within
// rounding, total matches the report elapsed time, and the builds line and
// verdicts match the run without it. An empty --diff does not build, list, or
// run the suite or solo tests. A failed scan prints no timings line.
func TestTimingsOptIn(t *testing.T) {
	plain, plainReport := mutate(t, "basic")
	timed, timedReport := mutate(t, "basic", "--timings")
	if strings.Contains(plain.stderr, "timings:") {
		t.Errorf("timings line without --timings:\n%s", plain.stderr)
	}
	if lastLine(plain.stdout) != lastLine(timed.stdout) {
		t.Errorf("last builds line = %q with --timings, %q without", lastLine(timed.stdout), lastLine(plain.stdout))
	}
	plainStatus, timedStatus := statusOf(plainReport), statusOf(timedReport)
	if len(timedStatus) == 0 {
		t.Fatal("basic has no mutants")
	}
	if !maps.Equal(plainStatus, timedStatus) {
		t.Errorf("coordinate/type/verdict differ with --timings:\nwithout: %v\nwith: %v", plainStatus, timedStatus)
	}
	phases := parseTimingsLine(t, timed.stderr)
	for _, key := range []string{"build", "list", "suite", "solo", "mutants"} {
		if phases[key] <= 0 {
			t.Errorf("basic timings %s = %.6f, want > 0", key, phases[key])
		}
	}
	sum := phases["other"] + phases["build"] + phases["list"] + phases["suite"] + phases["solo"] + phases["mutants"]
	// Six values each rounded to 1e-6. The residual is at most 3e-6; 4e-6
	// leaves room for the float64 boundary.
	if d := math.Abs(sum - phases["total"]); d > 4e-6 {
		t.Errorf("phase sum %.6f, total %.6f", sum, phases["total"])
	}
	if d := math.Abs(phases["total"] - timedReport.ElapsedTime); d > 1e-6 {
		t.Errorf("timings total %.6f, elapsed_time %v", phases["total"], timedReport.ElapsedTime)
	}

	dir := committed(t, "redbaseline")
	out, got := runOn(t, dir, "--timings", "--diff", "HEAD")
	if out.code != 0 {
		t.Fatalf("empty diff exit %d\nstdout:\n%s\nstderr:\n%s", out.code, out.stdout, out.stderr)
	}
	if got.MutantsTotal != 0 || len(got.Files) != 0 {
		t.Fatalf("empty diff report has mutants: %d files, total %d", len(got.Files), got.MutantsTotal)
	}
	empty := parseTimingsLine(t, out.stderr)
	for _, key := range []string{"build", "list", "suite", "solo"} {
		if empty[key] != 0 {
			t.Errorf("empty diff timings %s = %.6f, want 0", key, empty[key])
		}
	}

	// The same module without --diff: its tests fail, and no timings line is printed.
	failed, _ := runOn(t, dir, "--timings")
	if failed.code != 2 {
		t.Fatalf("failed scan exit %d, want 2\nstdout:\n%s\nstderr:\n%s", failed.code, failed.stdout, failed.stderr)
	}
	if strings.Contains(failed.stderr, "timings:") {
		t.Errorf("failed scan printed timings:\n%s", failed.stderr)
	}
}
