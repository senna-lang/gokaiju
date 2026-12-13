# Troubleshooting gokaiju

English | [日本語](troubleshooting.ja.md)

## Exit status and missing reports

| Exit status | What it means | What to do |
| --- | --- | --- |
| `0` | The scan completed. A JSON report is written only if you passed `-o`. | [Read the report](report.md) to find survivors. |
| `1` | The invocation failed. Causes include invalid flags, build or internal errors, tests that fail only in the instrumented binary, and an interruption (`SIGINT` or `SIGTERM`). | Read standard error. If only the instrumented binary failed, see [differences from `go test`](../README.md#limits) and use the failing output to isolate the test. |
| `2` | `baseline tests fail`: a package's tests already fail without any mutant. | Enter the affected package directory and run `go test -count=1 .`. Fix the baseline failure before checking for test gaps. |

A baseline failure or an interrupted scan does not write a report. A file left at the `-o` path by an earlier run can still look valid. After a nonzero exit, report the failing package, exit status and diagnostic from standard error rather than quoting mutation counts from that file.

## No mutants selected by `--diff`

If the summary says `0 of … mutants`, no mutable operator was found on an added or changed line. Edits to test files alone and deletions alone select nothing. `--diff` also won't catch a change to a test that lets a mutant on an unchanged line survive. Rerun without `--diff` to check those mutants:

```sh
# From the affected package directory:
gokaiju -o report.json .
```

If the command instead reports a Git error, check that the target is inside a Git worktree and that the chosen base ref and its common ancestor with `HEAD` are available locally. For example, run `git merge-base origin/main HEAD` from the target module; a shallow checkout may need more history.

## Results vary between runs

Rerun the affected package with `--workers 1` and without `--cache`. This removes parallel mutant execution and result reuse from the comparison. If that changes the result, check for tests that rely on timing or resources shared by parallel runs, such as fixed ports or paths in the system temp directory. See the [cache limitations](../README.md#package-result-cache) if the difference appears only with `--cache`.
