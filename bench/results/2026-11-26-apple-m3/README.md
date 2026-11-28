# 2026-11-26, Apple M3 (superseded)

**Superseded by `../2026-11-26-apple-m2`.** This measurement did not turn the
`go test` result cache off. gremlins sets its time limits from a first
`go test` run, and a run served from the cache makes those limits far too
short. On uuid gremlins reported 15 to 20 of 123 mutants `TIMED OUT` here (2
with the cache off), most likely for that reason, which made its time look
shorter. The README no longer uses these numbers; they are kept as a record.

Raw output of `bench/compare.sh` (timed runs of the three tools, the verdict
comparison and the arbitration) and of `bench/compare.sh --oracle` for cobra and
uuid, copied from `bench/work/results/`: `times-<tool>.txt` (seconds per run),
`compare.txt`, `arbitration.txt`, `oracle.txt`; `env.txt` has the settings of
the timed runs.

The timed runs were made on 2026-11-26 with a development build shortly before
commit `c0ed898`. The `oracle*` files are from a later run on `c0ed898`. Paths in
the files are those of the machine that made them.

Not in these files, measured by hand on 2026-11-27: gomutants with
`-workers 1` on cobra (25 of the 26
disputed mutants become LIVED), 8 unmutated cobra test processes in one
directory (14 of 24 fail), the oracle on five of gokaiju's own packages (178
mutants, 0 differences), and `--diff` on cobra (317 mutants agree with the full
run; 1.8 s for one changed line).
