package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func runDocsTest(args ...string) outcome {
	var stdout, stderr strings.Builder
	code := run(context.Background(), args, &stdout, &stderr)
	return outcome{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

func TestDocsList(t *testing.T) {
	out := runDocsTest("docs", "list")
	if out.code != 0 || out.stderr != "" {
		t.Fatalf("docs list: exit %d, stderr %q", out.code, out.stderr)
	}
	for _, topic := range []string{"workflow", "report", "troubleshooting"} {
		listed := false
		for _, line := range strings.Split(out.stdout, "\n") {
			if fields := strings.Fields(line); len(fields) > 1 && fields[0] == topic {
				listed = true
				break
			}
		}
		if !listed {
			t.Errorf("docs list missing %s and its description:\n%s", topic, out.stdout)
		}
	}
	if !strings.Contains(out.stdout, "gokaiju docs show workflow.ja") {
		t.Errorf("docs list missing Japanese invocation:\n%s", out.stdout)
	}
}

func TestDocsShow(t *testing.T) {
	for _, topic := range []string{"workflow", "workflow.ja", "report", "report.ja", "troubleshooting", "troubleshooting.ja"} {
		t.Run(topic, func(t *testing.T) {
			want, err := os.ReadFile("docs/" + topic + ".md")
			if err != nil {
				t.Fatal(err)
			}
			out := runDocsTest("docs", "show", topic)
			if out.code != 0 || out.stderr != "" || out.stdout != string(want) {
				t.Errorf("docs show %s: exit %d, stderr %q, matches Markdown: %t", topic, out.code, out.stderr, out.stdout == string(want))
			}
		})
	}
}

func TestDocsInvalidInput(t *testing.T) {
	for _, args := range [][]string{
		{"docs"}, {"docs", "unknown"}, {"docs", "list", "workflow"}, {"docs", "--help", "extra"},
		{"docs", "show"}, {"docs", "show", "report", "workflow"}, {"docs", "show", "unknown"},
		{"docs", "show", "../docs/workflow"}, {"docs", "show", "how-it-works"},
	} {
		out := runDocsTest(args...)
		if out.code != 1 || out.stdout != "" || out.stderr == "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, out.code, out.stdout, out.stderr)
		}
	}
}

func TestDocsHelp(t *testing.T) {
	out := runDocsTest("docs", "--help")
	if out.code != 0 || !strings.Contains(out.stdout, "gokaiju docs show TOPIC") {
		t.Errorf("docs --help: %+v", out)
	}
	out = runDocsTest("--help")
	if out.code != 0 || !strings.Contains(out.stderr, "gokaiju docs list") {
		t.Errorf("--help: %+v", out)
	}
}

func TestRedBaselineHint(t *testing.T) {
	out := gokaiju(t, 60*time.Second, "./testdata/redbaseline")
	if out.code != 2 || !strings.Contains(out.stderr, "go test -count=1 .") || !strings.Contains(out.stderr, "gokaiju docs show troubleshooting") {
		t.Errorf("baseline failure: exit %d, stderr %q", out.code, out.stderr)
	}
}
