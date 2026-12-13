# Reading a gokaiju report

English | [日本語](report.ja.md)

From your Go module, run gokaiju with `-o` to save a gremlins-compatible JSON report. This example uses `jq` to list surviving mutants and their locations:

```sh
gokaiju -o report.json ./... &&
  jq -r '.files[] | .file_name as $file | .mutations[] | select(.status == "LIVED") | "\($file):\(.line):\(.column) \(.type)"' report.json
```

`file_name` is relative to the module root. `line` and `column` locate the operator; `type` identifies the [mutation](../README.md#mutations). Results apply only to the [scope you scanned](workflow.md).

For example, the [basic fixture](../testdata/basic/basic.go) has `IsAdult(age)` return `age >= 18`. The report lists two mutations at the same position: `CONDITIONALS_NEGATION` is `KILLED`, but `CONDITIONALS_BOUNDARY` is `LIVED`. The latter replaces `>=` with `>`. Ages 5 and 20 cannot distinguish the two; a test expecting `IsAdult(18)` to return true can. Use the mutation type as well as the location when choosing an assertion.

## Mutation statuses

| Status | Meaning | What to check |
| --- | --- | --- |
| `LIVED` | The tests passed with the mutation enabled. | Read the indicated operator and check whether a test asserts behavior that the mutation would change. Some mutations are equivalent and do not warrant a new test. |
| `NOT COVERED` | No test reached the operator. | Add or find a test in the same package that exercises the path. |
| `KILLED` | A test failed with the mutation enabled. | The tests detected the change. |
| `TIMED OUT` | The mutant run exceeded its time limit. | Check whether the mutation prevents termination or the result depends on timing. |
| `NOT VIABLE` | The mutated code did not compile. | This is not a test gap. |

## Summary and exit status

- `test_efficacy` is the percentage killed out of killed plus lived.
- `mutations_coverage` is the percentage killed or lived out of killed, lived and not covered.
- `TIMED OUT` and `NOT VIABLE` are excluded from both percentages. Both percentages are zero if no mutant was killed or lived. Use `files[].mutations[]` to count all statuses: `mutants_total` only counts killed, lived and not viable.

Exit status `0` means the run completed, even if some mutants survived. If CI should fail on survivors, check `mutants_lived` in the JSON after a successful run. For a failed run, see [Troubleshooting](troubleshooting.md).
