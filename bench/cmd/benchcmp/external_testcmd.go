package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/senna-lang/gokaiju/internal/procgroup"
)

type externalSourceChange struct {
	File            string `json:"file"`
	Original        string `json:"original"`
	Mutated         string `json:"mutated"`
	OriginalPresent bool   `json:"original_present"`
	MutatedPresent  bool   `json:"mutated_present"`
	Key             *key   `json:"key,omitempty"`
	MappingError    string `json:"mapping_error,omitempty"`
}

type externalTestRecord struct {
	Complete         bool                   `json:"complete"`
	Baseline         string                 `json:"baseline"`
	Directory        string                 `json:"directory"`
	Package          string                 `json:"package"`
	Command          []string               `json:"command"`
	Environment      map[string]string      `json:"environment"`
	Timeout          string                 `json:"timeout"`
	Started          time.Time              `json:"started"`
	Finished         time.Time              `json:"finished"`
	Elapsed          float64                `json:"elapsed_seconds"`
	ProcessStarted   bool                   `json:"process_started"`
	ExitCode         int                    `json:"exit_code"`
	Signal           string                 `json:"signal,omitempty"`
	SignalNumber     int                    `json:"signal_number,omitempty"`
	NativeStatus     string                 `json:"native_status"`
	ObservedStatus   string                 `json:"observed_status"`
	StdoutPath       string                 `json:"stdout_path"`
	StderrPath       string                 `json:"stderr_path"`
	CleanupGroupGone bool                   `json:"cleanup_group_gone"`
	Changes          []externalSourceChange `json:"changes"`
	Errors           []string               `json:"errors"`
}

func observeExternalChanges(baseline *externalSources, cwd, pkg string) ([]externalSourceChange, error) {
	current, err := loadExternalSourcesWithBaseline(cwd, pkg, baseline)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for name := range baseline.files {
		names[name] = true
	}
	for name := range current.files {
		names[name] = true
	}
	var ordered []string
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	changes := []externalSourceChange{}
	for _, name := range ordered {
		before, beforeOK := baseline.files[name]
		after, afterOK := current.files[name]
		if beforeOK == afterOK && bytes.Equal(before, after) {
			continue
		}
		change := externalSourceChange{File: name, Original: string(before), Mutated: string(after), OriginalPresent: beforeOK, MutatedPresent: afterOK}
		k, err := exactExternalMutation(name, before, before, after)
		if !beforeOK || !afterOK {
			change.MappingError = "source file added or removed"
		} else if err != nil {
			change.MappingError = err.Error()
		} else {
			change.Key = &k
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func runExternalTest(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("external-test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	baselinePath := fs.String("baseline", "", "unmodified module root")
	pkg := fs.String("pkg", "", "single package")
	outDir := fs.String("out", "", "execution records directory")
	timeout := fs.Duration("timeout", 0, "go test timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *baselinePath == "" || *pkg == "" || *outDir == "" || *timeout <= 0 {
		fmt.Fprintln(stderr, "external-test: need -baseline ROOT -pkg PACKAGE -out RECORDS_DIR -timeout DURATION (positive)")
		return 2
	}
	started := time.Now()
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	baseline, err := loadExternalSources(*baselinePath, *pkg)
	if err != nil {
		fmt.Fprintf(stderr, "external-test: %v\n", err)
		return 2
	}
	out, err := filepath.Abs(*outDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// Reserve an execution identity before starting the command. If externally
	// killed, an incomplete input record remains rather than disappearing.
	reserved, err := os.CreateTemp(out, "execution-*.json")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	filename := reserved.Name()
	if err := reserved.Close(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	command := []string{"go", "test", "-count=1", "-failfast", "-timeout", timeout.String(), sourcesPackage(baseline)}
	record := externalTestRecord{Baseline: baseline.root, Directory: cwd, Package: sourcesPackage(baseline), Command: command, Timeout: timeout.String(), Started: started.UTC(), ExitCode: -1, NativeStatus: "UNKNOWN", ObservedStatus: "ERROR", Environment: map[string]string{}, Changes: []externalSourceChange{}, Errors: []string{}}
	for _, name := range []string{"GOTOOLCHAIN", "GOFLAGS", "GOMAXPROCS", "GOOS", "GOARCH", "CGO_ENABLED"} {
		if value, ok := os.LookupEnv(name); ok {
			record.Environment[name] = value
		}
	}
	changes, observationErr := observeExternalChanges(baseline, cwd, record.Package)
	if observationErr != nil {
		record.Errors = append(record.Errors, "source observation: "+observationErr.Error())
	} else {
		record.Changes = changes
	}
	record.StdoutPath = strings.TrimSuffix(filename, ".json") + ".stdout"
	record.StderrPath = strings.TrimSuffix(filename, ".json") + ".stderr"
	if err := writeExternalJSON(filename, record); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	outFile, err := os.OpenFile(record.StdoutPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	defer outFile.Close()
	errFile, err := os.OpenFile(record.StderrPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	defer errFile.Close()

	ctx, cancel := context.WithTimeout(context.Background(), *timeout+time.Minute)
	defer cancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	stopSignals := make(chan struct{})
	received := make(chan os.Signal, 1)
	go func() {
		select {
		case sig := <-signals:
			received <- sig
			cancel()
		case <-stopSignals:
		}
	}()
	defer close(stopSignals)
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = cwd
	cmd.Stdout, cmd.Stderr = io.MultiWriter(outFile, stdout), io.MultiWriter(errFile, stderr)
	procgroup.Configure(cmd, nil)
	startErr := cmd.Start()
	waitErr := startErr
	if startErr == nil {
		record.ProcessStarted = true
		waitErr = cmd.Wait()
		gone, cleanupErr := procgroup.KillAndWait(cmd.Process, 2*time.Second)
		record.CleanupGroupGone = gone
		if cleanupErr != nil {
			record.Errors = append(record.Errors, "process cleanup: "+cleanupErr.Error())
		}
		if !gone {
			record.Errors = append(record.Errors, "owned go test process group remains after bounded cleanup")
		}
	}
	if err := outFile.Close(); err != nil {
		record.Errors = append(record.Errors, "stdout close: "+err.Error())
	}
	if err := errFile.Close(); err != nil {
		record.Errors = append(record.Errors, "stderr close: "+err.Error())
	}
	var exitSignal syscall.Signal
	if startErr != nil {
		record.ExitCode = 2
		record.Errors = append(record.Errors, "start go test: "+startErr.Error())
	} else {
		record.ExitCode = 0
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				record.ExitCode = exitErr.ExitCode()
				if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
					exitSignal = status.Signal()
					record.Signal = exitSignal.String()
					record.SignalNumber = int(exitSignal)
				}
			} else {
				record.ExitCode = 2
				record.Errors = append(record.Errors, "wait go test: "+waitErr.Error())
			}
		}
		if record.ExitCode == 0 {
			record.NativeStatus = "SURVIVED"
		} else {
			record.NativeStatus = "KILLED"
		}
		select {
		case sig := <-received:
			record.ObservedStatus = "INTERRUPTED"
			record.Errors = append(record.Errors, "observer interrupted by "+sig.String())
		default:
			if waitErr == nil {
				record.ObservedStatus = "LIVED"
			} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				record.ObservedStatus = timedOut
			} else {
				outData, outErr := os.ReadFile(record.StdoutPath)
				errData, errErr := os.ReadFile(record.StderrPath)
				if outErr != nil || errErr != nil {
					record.Errors = append(record.Errors, fmt.Sprintf("read command output: %v", errors.Join(outErr, errErr)))
				} else {
					outcome, classifyErr := classifyFailure(string(outData) + "\n" + string(errData))
					if classifyErr != nil {
						record.Errors = append(record.Errors, classifyErr.Error())
					} else {
						record.ObservedStatus = decide([]Outcome{outcome})
					}
				}
			}
		}
	}
	record.Complete = true
	record.Finished = time.Now().UTC()
	record.Elapsed = time.Since(started).Seconds()
	if err := saveExternalExecution(filename, record); err != nil {
		// Once the test command started its exit code belongs to that command,
		// even if recording fails. The reserved incomplete input plus stderr
		// exposes the evidence failure without rewriting the test verdict.
		fmt.Fprintf(stderr, "external-test: save record: %v\n", err)
	}
	if exitSignal != 0 {
		// Evidence and owned-descendant cleanup must precede reproducing the
		// child's signal termination. This applies only to external-test.
		signal.Stop(signals)
		signal.Reset(exitSignal)
		signalErr := syscall.Kill(os.Getpid(), exitSignal)
		if signalErr == nil {
			time.Sleep(time.Second)
			signalErr = fmt.Errorf("wrapper remained alive after self-signal %s", exitSignal)
		}
		record.Errors = append(record.Errors, "signal propagation failed; using numeric exit fallback: "+signalErr.Error())
		record.ExitCode = 128 + int(exitSignal)
		if err := saveExternalExecution(filename, record); err != nil {
			fmt.Fprintf(stderr, "external-test: save signal failure: %v\n", err)
		}
		fmt.Fprintf(stderr, "external-test: %v\n", signalErr)
	}
	return record.ExitCode
}

func saveExternalExecution(filename string, record externalTestRecord) error {
	tmp, err := os.CreateTemp(filepath.Dir(filename), ".execution-update-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := writeExternalJSON(name, record); err != nil {
		return err
	}
	return os.Rename(name, filename)
}
