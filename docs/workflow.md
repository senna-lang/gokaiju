# Choosing what to scan

English | [日本語](workflow.ja.md)

Choose the scope from the question you need to answer. `--diff` selects **operators on changed lines**, not tests affected by a change.

| Question | Command | Scope |
| --- | --- | --- |
| Do tests catch mutations on the lines changed by this PR? | `gokaiju --diff origin/main -o report.json ./...` | Run from the module root. Replace `origin/main` with the PR's actual base ref. |
| Did a test-only edit weaken this package's tests? | `gokaiju -o report.json .` | Run from the affected package directory, without `--diff`. A change confined to `_test.go` selects no mutants in a diff scan. |
| Where are the gaps across this module? | `gokaiju -o report.json ./...` | Run from the module root without a diff filter. Each package's mutants are checked against that package's own tests. |

## Comparing a test change

To claim a regression or improvement, scan the same package before and after the change. Keep separate reports and use the same Go toolchain and flags; omit `--cache` for a fresh measurement. With only tests changed, match mutations by `file_name`, `line`, `column` and `type`. A shift from `KILLED` to `LIVED` means the new tests did not detect a change that the old tests detected. Without a before report, describe the current result, not a regression.

If you added a test for a survivor, first run `go test -count=1 .` in the affected package. Then repeat the package scan and check that the **same mutation** is now `KILLED`. A missing entry or an empty diff does not establish that the test detected it.

After a successful scan, [read the report](report.md). If the scan failed, [diagnose the failure](troubleshooting.md) before reading any JSON.
