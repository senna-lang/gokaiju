// Package gitdiff asks git which lines of a directory's files differ from a
// reference: the lines a branch added or changed, in the numbering of the files
// as they are now.
package gitdiff

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// Lines is the set of changed lines of the files below one directory.
type Lines struct {
	files map[string]*fileLines
}

// fileLines is the changed lines of one file.
type fileLines struct {
	// all is set for a file git does not track: every line of it is new.
	all   bool
	lines map[int]bool
}

// Has reports whether line (1-based) of file is added or changed. file is the
// slash-separated path relative to the directory Changed was asked about.
func (l *Lines) Has(file string, line int) bool {
	f := l.files[file]
	return f != nil && (f.all || f.lines[line])
}

// Changed returns the lines of the files below dir that differ from ref: what
// was committed since the current branch left ref (the merge base of ref and
// HEAD), what is staged, what is only in the working tree, and every line of
// the files git does not track yet (ignored files are left out). Deleted lines
// have no line in the files as they are and are not in the set. dir must be
// inside a git repository; it need not be its root.
func Changed(ctx context.Context, dir, ref string) (*Lines, error) {
	// git would read a reference that starts with "-" as an option.
	if ref == "" || strings.HasPrefix(ref, "-") {
		return nil, fmt.Errorf("%q is not a git reference", ref)
	}
	l := &Lines{files: map[string]*fileLines{}}

	// The options pin down what the user's configuration could change: the
	// prefixes of the file names, their quoting, colours, an external diff
	// program, rename detection. --relative leaves out what is outside dir and
	// names the files from dir. No context lines are needed.
	diff, err := git(ctx, dir, "-c", "core.quotePath=false", "diff", "--merge-base",
		"--unified=0", "--no-color", "--no-ext-diff", "--find-renames",
		"--src-prefix=a/", "--dst-prefix=b/", "--relative", ref, "--")
	if err != nil {
		return nil, err
	}
	if err := l.parse(diff); err != nil {
		return nil, fmt.Errorf("git diff %s: %w", ref, err)
	}

	untracked, err := git(ctx, dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	for _, name := range bytes.Split(untracked, []byte{0}) {
		if len(name) > 0 {
			l.file(string(name)).all = true
		}
	}
	return l, nil
}

// git runs git in dir and returns its standard output.
func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("git %s: %s", args[0], firstLine(stderr.String()))
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

// firstLine is the first non-empty line of s, which is where git says what is
// wrong; the rest is usage text.
func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return "failed without a message"
}

func (l *Lines) file(name string) *fileLines {
	f := l.files[name]
	if f == nil {
		f = &fileLines{lines: map[int]bool{}}
		l.files[name] = f
	}
	return f
}

// parse adds the added lines of a unified diff to l. Inside a hunk it counts
// the lines the header announces, so that an added line that looks like a
// header ("++ b/x" is written "+++ b/x") is not read as one.
func (l *Lines) parse(out []byte) error {
	var (
		cur     *fileLines // file of the hunks that follow; nil for a deleted file
		named   bool       // a "+++" line was seen since the last "diff --git"
		oldLeft int        // lines of the old file left in the current hunk
		newLeft int        // lines of the new file left in the current hunk
		lineNo  int        // number, in the new file, of the next new line
	)
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if oldLeft > 0 || newLeft > 0 {
			switch {
			case strings.HasPrefix(line, "+") && newLeft > 0:
				if cur != nil {
					cur.lines[lineNo] = true
				}
				lineNo++
				newLeft--
			case strings.HasPrefix(line, "-") && oldLeft > 0:
				oldLeft--
			case strings.HasPrefix(line, " ") && oldLeft > 0 && newLeft > 0:
				lineNo++
				oldLeft--
				newLeft--
			case strings.HasPrefix(line, `\`):
				// "\ No newline at end of file" belongs to the line before it.
			default:
				return fmt.Errorf("unexpected line inside a hunk: %q", line)
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			cur, named = nil, false
		case strings.HasPrefix(line, "+++ "):
			name, ok, err := newName(line[len("+++ "):])
			if err != nil {
				return err
			}
			named = true
			cur = nil
			if ok {
				cur = l.file(name)
			}
		case strings.HasPrefix(line, "@@ "):
			if !named {
				return fmt.Errorf("hunk before any file name: %q", line)
			}
			var err error
			if oldLeft, lineNo, newLeft, err = hunkHeader(line); err != nil {
				return err
			}
		}
	}
	if oldLeft > 0 || newLeft > 0 {
		return errors.New("the last hunk is cut short")
	}
	return nil
}

// newName reads the file name of a "+++" line (without the "+++ "). ok is false
// for a deleted file, whose new name is /dev/null.
func newName(s string) (name string, ok bool, err error) {
	// git ends a name that contains a space with a tab.
	s = strings.TrimSuffix(s, "\t")
	if strings.HasPrefix(s, `"`) {
		// A name with a quote, a backslash or a control character is written
		// as a C string.
		unquoted, err := strconv.Unquote(s)
		if err != nil {
			return "", false, fmt.Errorf("file name %s: %w", s, err)
		}
		s = unquoted
	}
	if s == "/dev/null" {
		return "", false, nil
	}
	name, found := strings.CutPrefix(s, "b/")
	if !found {
		return "", false, fmt.Errorf("file name %q does not start with b/", s)
	}
	return name, true, nil
}

// hunkHeader reads "@@ -a[,b] +c[,d] @@ ...": b lines of the old file and d
// lines of the new one follow, the new ones starting at line c. A count that
// is left out is 1.
func hunkHeader(line string) (oldCount, newStart, newCount int, err error) {
	fields := strings.Fields(line)
	if len(fields) < 4 || fields[0] != "@@" || fields[3] != "@@" ||
		!strings.HasPrefix(fields[1], "-") || !strings.HasPrefix(fields[2], "+") {
		return 0, 0, 0, fmt.Errorf("hunk header %q", line)
	}
	if _, oldCount, err = startCount(fields[1][1:]); err != nil {
		return 0, 0, 0, fmt.Errorf("hunk header %q: %w", line, err)
	}
	if newStart, newCount, err = startCount(fields[2][1:]); err != nil {
		return 0, 0, 0, fmt.Errorf("hunk header %q: %w", line, err)
	}
	return oldCount, newStart, newCount, nil
}

// startCount reads "start" or "start,count".
func startCount(s string) (start, count int, err error) {
	first, second, hasCount := strings.Cut(s, ",")
	if start, err = strconv.Atoi(first); err != nil || start < 0 {
		return 0, 0, fmt.Errorf("line number %q", first)
	}
	count = 1
	if hasCount {
		if count, err = strconv.Atoi(second); err != nil || count < 0 {
			return 0, 0, fmt.Errorf("line count %q", second)
		}
	}
	return start, count, nil
}
