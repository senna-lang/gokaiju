#!/usr/bin/env bash
# Runs gokaiju, gremlins and gomutants on the same targets under the same
# conditions, then reports speed (median wall-clock time) and agreement of the
# verdicts (see bench/cmd/benchcmp).
#
# Usage: bench/compare.sh [--report-only] [TARGET]
#        bench/compare.sh --oracle TARGET
#        bench/compare.sh --rerun TARGET
#        bench/compare.sh --additional [--prepare|--smoke|TARGET]
#        bench/compare.sh --additional-rerun cobra|uuid
#
# TARGET is cobra, uuid, one gokaiju/* target (e.g. gokaiju/report), or gokaiju
# for all of them. Without TARGET every target runs.
#
# --report-only skips the timed runs and uses the JSON reports and times already
# in bench/work/results/<target>/; only the verdict comparison and the
# arbitration run again. The measurement settings recorded in env.txt are
# printed as they were measured; nothing already measured is rewritten.
#
# Verdicts: where gokaiju and another tool both say KILLED or LIVED and
# disagree, the mutant is arbitrated by applying it through a go build overlay
# and running `go test -count=1 -failfast` three times (3 failures = KILLED,
# 3 passes = LIVED, mixed = unstable, compile error = NOT VIABLE). Only a
# stable verdict that differs from gokaiju's counts as a verdict mismatch.
# Every arbitration outcome is also added to bench/work/arbitration-history.json
# (outside results/), so a mutant whose outcomes were mixed under the same
# conditions (commit, source, toolchain, flags) stays unstable in later runs.
#
# --oracle runs gokaiju once (no timing, no other tool) and checks every mutant
# in its report against the real tests: each is applied through an overlay and
# tested ORACLE_RUNS times (default 1); one that differs from gokaiju's status
# is tested three times. KILLED, LIVED and NOT VIABLE must match; NOT COVERED
# must come out LIVED; TIMED OUT must really exceed go test's -timeout (10x the
# unmutated time + 5 s). Exit 0 only when oracle_mismatches is 0. Results go to
# results/<target>/oracle.txt (settings: oracle-env.txt). Its outcomes join the arbitration history.
#
# --rerun TARGET (cobra or uuid) times gokaiju's and gomutants' result caches and
# the diff modes on re-runs, not first runs. It is a separate measurement: it runs
# neither the first-run comparison nor the oracle. It uses two scenarios: nochange
# (the clean tree) and edit (one small uncommitted edit). Results go only to
# bench/work/results/<target>/rerun/; archived bench/results/ is never written.
#
# Environment:
#   RUNS     timed runs per tool and target (default 3); the median is reported
#   ORACLE_RUNS  go test runs per mutant in --oracle mode (default 1)
#   GREMLINS_TIMEOUT_COEFFICIENT  gremlins' --timeout-coefficient (default 10, the
#                       same as gokaiju's; gremlins' own default makes it
#                       time out on most mutants)
#   WORKERS  parallel mutants for all three tools (default: logical cores)
#   TARGET_GOTOOLCHAIN  Go used to build and test the targets (default go1.25.7;
#                       gremlins v0.6.0 is reported to crash on Go 1.26)
#
# Everything it creates lives in bench/work/ (git-ignored): tools in bin/,
# clones in src/, raw results in results/<target>/. It needs network access.
#
# The gokaiju/* targets share one clone, bench/work/src/gokaiju. Before the timed
# runs of a target the clone must be clean: a dirty clone is left over from an
# aborted run, so the target fails and the files are listed. After each timed
# tool run and after the oracle's gokaiju run and benchcmp run, the files a tool
# left in the clone are recorded in results/<target>/left-behind-*.txt and the
# clone is restored (tracked changes reverted, untracked files removed), so the
# next run starts from the same tree. Recorded files do not fail the target; the
# report lists them.
#
# Test caching: go test results are never taken from the test cache. Every go
# command the script starts gets the caller's GOFLAGS unchanged, with -count=1
# appended so it comes last and wins over an earlier -count (Go honors the last
# occurrence). The build cache stays on. The effective GOFLAGS are recorded in
# env.txt and oracle-env.txt and printed with the results.
#
# Exit status: 0 when every selected target passes (cobra: both speedups >= 3.0;
# uuid and gokaiju/*: both speedups > 1.0; verdict_mismatches 0 for all), 1
# otherwise, 2 for a wrong command line.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
case "${1:-}" in
  --additional) shift; exec bash "$ROOT/bench/additional.sh" "$@" ;;
  --additional-rerun) shift; exec bash "$ROOT/bench/additional.sh" --rerun "$@" ;;
esac
WORK="$ROOT/bench/work"
BIN="$WORK/bin"
SRC="$WORK/src"
RESULTS="$WORK/results"

RUNS="${RUNS:-3}"
WORKERS="${WORKERS:-$(getconf _NPROCESSORS_ONLN)}"
TARGET_GOTOOLCHAIN="${TARGET_GOTOOLCHAIN:-go1.25.7}"
GREMLINS_TIMEOUT_COEFFICIENT="${GREMLINS_TIMEOUT_COEFFICIENT:-10}"

# Arbitration outcomes persist across runs here: outside results/ (a measurement
# deletes that) and outside the target clones.
HISTORY="$WORK/arbitration-history.json"

GREMLINS_VERSION=v0.6.0
GOMUTANTS_VERSION=v0.7.3
TOOLS="gokaiju gremlins gomutants"
MUTATORS="ARITHMETIC_BASE,CONDITIONALS_BOUNDARY,CONDITIONALS_NEGATION,INCREMENT_DECREMENT,INVERT_NEGATIVES"

# Re-run edits: name|file|old text|new text. Each rewrites a comparison into an
# equivalent one, so the re-run has a changed file to analyse. The old text must
# occur exactly once in the file.
RERUN_EDITS="
cobra|command.go|if len(missingFlagNames) > 0 {|if 0 < len(missingFlagNames) {
uuid|uuid.go|if len(s) == 36 {|if 36 == len(s) {
"

# Re-run modes, timed in this order (rotated per run). Each cached run restores
# its clean-tree seed first, even when a previous timed run populated the cache.
RERUN_MODES="gokaiju-full gokaiju-diff gokaiju-cache gokaiju-cache-diff gremlins-full gremlins-diff gomutants-cache gomutants-cache-since"

# Keep historical and additional comparisons on exactly the same revisions.
source "$ROOT/bench/targets.sh"

log() { printf '[compare] %s\n' "$*" >&2; }
die() { printf '[compare] error: %s\n' "$*" >&2; exit 1; }


# Prints the caller's GOFLAGS unchanged with -count=1 appended, which turns the
# test cache off. Go honors the last occurrence, so -count=1 wins over an earlier -count.
effective_goflags() { # caller GOFLAGS
  printf '%s\n' "${1:+$1 }-count=1"
}

REPORT_ONLY=0
ORACLE=0
RERUN=0
case "${1:-}" in
  --report-only) REPORT_ONLY=1; shift ;;
  --oracle) ORACLE=1; shift ;;
  --rerun) RERUN=1; shift ;;
esac
usage() {
  printf 'usage: %s [--report-only] [TARGET]\n       %s --oracle TARGET\n       %s --rerun TARGET\n' "$0" "$0" "$0" >&2
  printf 'TARGET is one of: %s; or gokaiju for all gokaiju/* targets.\nWithout TARGET, every target runs.\n' "$(printf '%s\n' "$TARGET_NAMES" | paste -sd' ' -)" >&2
  exit 2
}
[ $# -le 1 ] || usage
if [ "$ORACLE" -eq 1 ] && [ $# -eq 0 ]; then usage; fi
if [ "$RERUN" -eq 1 ]; then
  case "${1:-}" in cobra|uuid) ;; *) echo '--rerun takes cobra or uuid only' >&2; usage ;; esac
fi
SELECTED="$(select_targets "${1:-}")" || usage
ORACLE_RUNS="${ORACLE_RUNS:-1}"
case "$ORACLE_RUNS" in ''|*[!0-9]*|0) die "ORACLE_RUNS must be a positive integer, got '$ORACLE_RUNS'" ;; esac
case "$RUNS" in ''|*[!0-9]*|0) die "RUNS must be a positive integer, got '$RUNS'" ;; esac
case "$GREMLINS_TIMEOUT_COEFFICIENT" in ''|*[!0-9]*|0) die "GREMLINS_TIMEOUT_COEFFICIENT must be a positive integer, got '$GREMLINS_TIMEOUT_COEFFICIENT'" ;; esac
case "$WORKERS" in ''|*[!0-9]*|0) die "WORKERS must be a positive integer, got '$WORKERS'" ;; esac

mkdir -p "$BIN" "$SRC" "$RESULTS"
CALLER_GOFLAGS="$(cd "$WORK" && go env GOFLAGS)"
# Every go command started below, the tools' go test runs included, inherits this.
GOFLAGS="$(effective_goflags "$CALLER_GOFLAGS")"
export GOFLAGS

# --- tools -------------------------------------------------------------------

# Installs a Go tool once; the marker file records the pinned version. The
# install runs outside any module and with the host toolchain.
install_tool() { # name package version
  local name="$1" pkg="$2" version="$3"
  if [ -x "$BIN/$name" ] && [ -f "$BIN/.$name-$version" ]; then
    log "reusing $name $version"
    return
  fi
  log "installing $name $version"
  (cd "$WORK" && env -u GOTOOLCHAIN GOBIN="$BIN" go install "$pkg@$version")
  rm -f "$BIN/.$name-"*
  touch "$BIN/.$name-$version"
}

if [ "$ORACLE" -eq 1 ]; then
  # Only gokaiju is needed. A body that does not build at the moment must not
  # stop the check: the binary from the last good build is used instead.
  log "building gokaiju"
  if (cd "$ROOT" && env -u GOTOOLCHAIN go build -o "$BIN/gokaiju.new" . ) 2>"$WORK/gokaiju-build.log"; then
    mv "$BIN/gokaiju.new" "$BIN/gokaiju"
    GOKAIJU_BINARY="rebuilt from the working tree"
  elif [ -x "$BIN/gokaiju" ]; then
    rm -f "$BIN/gokaiju.new"
    GOKAIJU_BINARY="existing bench/work/bin/gokaiju (build failed: see bench/work/gokaiju-build.log)"
    log "warning: go build failed; using the existing $BIN/gokaiju"
  else
    die "go build failed and there is no existing $BIN/gokaiju: see $WORK/gokaiju-build.log"
  fi
elif [ "$REPORT_ONLY" -eq 0 ]; then
  install_tool gremlins github.com/go-gremlins/gremlins/cmd/gremlins "$GREMLINS_VERSION"
  # gomutants' main package is the module root. Its go.mod asks for a newer Go
  # than the targets use; the host go fetches that toolchain to build it.
  install_tool gomutants github.com/gomutants/gomutants "$GOMUTANTS_VERSION"

  # gokaiju changes with the working tree, so it is always rebuilt.
  log "building gokaiju"
  (cd "$ROOT" && env -u GOTOOLCHAIN go build -o "$BIN/gokaiju" .)
fi

# The comparison program is plain Go in this module.
(cd "$ROOT" && env -u GOTOOLCHAIN go build -o "$BIN/benchcmp" ./bench/cmd/benchcmp)

# --- helpers -----------------------------------------------------------------

now() { perl -MTime::HiRes=time -e 'printf "%.3f\n", time'; }

ensure_clone() { # dir url commit
  local dir="$1" url="$2" commit="$3"
  if [ ! -d "$dir/.git" ]; then
    log "cloning $url"
    git clone -q "$url" "$dir"
  fi
  if [ "$(git -C "$dir" rev-parse HEAD)" != "$commit" ]; then
    git -C "$dir" cat-file -e "$commit^{commit}" 2>/dev/null || git -C "$dir" fetch -q origin "$commit"
    git -C "$dir" checkout -q --detach "$commit"
  fi
}

# Prints the git status lines of a clone: none when it is clean.
dirty_files() { # dir
  git -C "$1" status --porcelain --untracked-files=all
}

# Fails, listing the files, when a clone is dirty before a target's timed runs:
# that is left over from an aborted run, so nothing is cleaned up silently.
require_clean() { # dir name
  local dirty
  dirty="$(dirty_files "$1")" \
    || { echo "cannot read git status in $1" >&2; return 1; }
  [ -z "$dirty" ] && return 0
  echo "FAIL $2: $1 is not clean before the run (left over from an aborted run?); files:" >&2
  printf '%s\n' "$dirty" >&2
  return 1
}

# Records the files a tool left in a clone (porcelain lines in the record file,
# and a warning on stderr), then restores the clone: tracked changes are reverted
# and untracked files removed, ignored files kept. Writes no record when the clone
# is clean. Fails when the clone is still dirty afterwards.
restore_clean() { # dir record label
  local dir="$1" record="$2" label="$3" dirty files
  dirty="$(dirty_files "$dir")" \
    || { echo "cannot read git status in $dir" >&2; return 1; }
  [ -z "$dirty" ] && return 0
  printf '%s\n' "$dirty" > "$record"
  files="$(printf '%s\n' "$dirty" | cut -c4- | paste -sd' ' -)"
  log "$label left files in $dir: $files"
  git -C "$dir" checkout -q -- . \
    || { echo "FAIL $label: cannot revert the changes in $dir" >&2; return 1; }
  git -C "$dir" clean -fdq \
    || { echo "FAIL $label: cannot remove untracked files in $dir" >&2; return 1; }
  dirty="$(dirty_files "$dir")" \
    || { echo "cannot read git status in $dir" >&2; return 1; }
  [ -z "$dirty" ] && return 0
  echo "FAIL $label: $dir is still not clean after restoring; files:" >&2
  printf '%s\n' "$dirty" >&2
  return 1
}

# Prints the GOFLAGS the target's go command uses, or (empty) when none are set.
target_goflags() { # dir
  local v
  v="$(cd "$1" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" go env GOFLAGS)" \
    || { echo "cannot read go env GOFLAGS in $1" >&2; return 1; }
  printf '%s\n' "${v:-(empty)}"
}

# Prints the value of "key: value" from an env.txt, or the fallback when the
# file or the key is missing (measurements made before the key was recorded).
recorded() { # key file fallback
  local value=""
  if [ -f "$2" ]; then
    value="$(awk -v k="$1: " 'index($0, k) == 1 { print substr($0, length(k) + 1); exit }' "$2")"
  fi
  printf '%s\n' "${value:-$3}"
}

# Sets CMD to the command line of a tool, with the report path as $2.
tool_cmd() { # tool report package
  local tool="$1" report="$2" pkg="$3"
  case "$tool" in
    gokaiju) CMD=("$BIN/gokaiju" --workers "$WORKERS" -o "$report" "$pkg") ;;
    gremlins) CMD=("$BIN/gremlins" unleash --workers "$WORKERS" --timeout-coefficient "$GREMLINS_TIMEOUT_COEFFICIENT" --silent --output "$report" "$pkg") ;;
    gomutants) CMD=("$BIN/gomutants" -workers "$WORKERS" --cache=off -quiet "-only=$MUTATORS" -output "$report" "$pkg") ;;
  esac
}

# Rotates the words after the first argument by BY positions, so no word is always
# first or last. Prints them space-separated on one line.
rotated() { # by word...
  local by="$1" i=0 n=0 t out="" list=""
  shift
  for t in "$@"; do n=$((n + 1)); done
  for t in "$@"; do
    if [ $i -ge $((by % n)) ]; then out="$out $t"; else list="$list $t"; fi
    i=$((i + 1))
  done
  printf '%s\n' "$out$list"
}

# Rotates the tool order by $1 positions so no tool is always first or last.
rotated_tools() { rotated "$1" $TOOLS; }

# Warms the build cache, then times every tool RUNS times and keeps the JSON
# reports, logs and times in results/<name>/.
measure_target() { # name url commit package
  local name="$1" url="$2" commit="$3" pkg="$4"
  local dir="$SRC/${name%%/*}" res="$RESULTS/$name" tool run t0 t1 goflags

  ensure_clone "$dir" "$url" "$commit"
  require_clean "$dir" "$name" || return 1
  goflags="$(target_goflags "$dir")" || return 1
  rm -rf "$res"
  mkdir -p "$res"
  {
    echo "target: $name $url @ $commit"
    echo "package: $pkg"
    echo "workers: $WORKERS  runs: $RUNS"
    echo "gremlins timeout coefficient: $GREMLINS_TIMEOUT_COEFFICIENT"
    echo "target go: $(cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" go version)"
    echo "target GOFLAGS: $goflags"
    echo "caller GOFLAGS: ${CALLER_GOFLAGS:-(unset)}"
    echo "mutators: $MUTATORS"
    for tool in $TOOLS; do tool_cmd "$tool" REPORT "$pkg"; echo "$tool: ${CMD[*]}"; done
    echo "gremlins $GREMLINS_VERSION, gomutants $GOMUTANTS_VERSION, host $(uname -sm), $(go version)"
  } > "$res/env.txt"

  # Warm the Go build cache once per tool before anything is timed.
  for tool in $TOOLS; do
    log "$name: warming up for $tool"
    (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" go test -count=1 "$pkg" > "$res/warmup-$tool.log" 2>&1) \
      || { echo "target tests fail on $TARGET_GOTOOLCHAIN, see $res/warmup-$tool.log" >&2; return 1; }
  done

  for tool in $TOOLS; do : > "$res/times-$tool.txt"; done
  run=1
  while [ "$run" -le "$RUNS" ]; do
    for tool in $(rotated_tools $((run - 1))); do
      tool_cmd "$tool" "$res/$tool-run$run.json" "$pkg"
      log "$name: run $run/$RUNS: $tool"
      t0="$(now)"
      if ! (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" "${CMD[@]}" > "$res/$tool-run$run.log" 2>&1); then
        echo "$tool failed on $name (run $run), see $res/$tool-run$run.log" >&2
        return 1
      fi
      t1="$(now)"
      restore_clean "$dir" "$res/left-behind-$tool-run$run.txt" "$name: $tool run $run" || return 1
      [ -s "$res/$tool-run$run.json" ] || { echo "$tool wrote no report on $name (run $run), see $res/$tool-run$run.log" >&2; return 1; }
      awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.3f\n", b - a }' >> "$res/times-$tool.txt"
    done
    run=$((run + 1))
  done
}

# Compares the verdicts of the last run of each tool, arbitrates the
# disagreements, prints the tables and decides pass or fail. It only reads
# results/<name>/ (and the clone, for the arbitration).
report_target() { # name url commit package
  local name="$1" url="$2" commit="$3" pkg="$4"
  local dir="$SRC/${name%%/*}" res="$RESULTS/$name" tool status=0 runs last

  for tool in $TOOLS; do
    [ -s "$res/times-$tool.txt" ] || { echo "no results for $tool on $name in $res; run without --report-only first" >&2; return 1; }
  done
  ensure_clone "$dir" "$url" "$commit"
  last="$(wc -l < "$res/times-gokaiju.txt" | tr -d ' ')"
  for tool in $TOOLS; do
    [ -s "$res/$tool-run$last.json" ] || { echo "missing $res/$tool-run$last.json" >&2; return 1; }
  done

  local rc=0
  (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" "$BIN/benchcmp" compare \
    -dir "$dir" -pkg "$pkg" -out "$res/arbitration.txt" -history "$HISTORY" \
    -ref "gokaiju=$res/gokaiju-run$last.json" \
    -other "gremlins=$res/gremlins-run$last.json" \
    -other "gomutants=$res/gomutants-run$last.json") > "$res/compare.txt" || rc=$?
  [ "$rc" -le 1 ] || { cat "$res/compare.txt" >&2; die "benchcmp failed on $name"; }

  local med_gk med_gr med_gm
  med_gk="$("$BIN/benchcmp" median "$res/times-gokaiju.txt")"
  med_gr="$("$BIN/benchcmp" median "$res/times-gremlins.txt")"
  med_gm="$("$BIN/benchcmp" median "$res/times-gomutants.txt")"

  local sp_gr sp_gm mismatches
  sp_gr="$(awk -v o="$med_gr" -v g="$med_gk" 'BEGIN { printf "%.2f", o / g }')"
  sp_gm="$(awk -v o="$med_gm" -v g="$med_gk" 'BEGIN { printf "%.2f", o / g }')"
  mismatches="$(awk '/^verdict_mismatches:/ { print $2 }' "$res/compare.txt")"

  echo
  echo "=== $name ($commit) ==="
  echo "workers: $WORKERS, runs: $last, target go: $TARGET_GOTOOLCHAIN"
  # The settings are read back from env.txt as they were measured. Older results
  # do not record every setting; this run's GOFLAGS are printed separately.
  echo "gremlins timeout coefficient: $(recorded 'gremlins timeout coefficient' "$res/env.txt" "not recorded (measured with gremlins' default)")"
  echo "target GOFLAGS as measured: $(recorded 'target GOFLAGS' "$res/env.txt" "not recorded (measured before GOFLAGS was recorded; test cache state unknown)")"
  echo "arbitration: go test -count=1 -failfast, GOFLAGS=$GOFLAGS, history: $HISTORY"
  printf '%-10s %10s   %s\n' tool median_s runs_s
  printf '%-10s %10s   %s\n' gokaiju "$med_gk" "$(tr '\n' ' ' < "$res/times-gokaiju.txt")"
  printf '%-10s %10s   %s\n' gremlins "$med_gr" "$(tr '\n' ' ' < "$res/times-gremlins.txt")"
  printf '%-10s %10s   %s\n' gomutants "$med_gm" "$(tr '\n' ' ' < "$res/times-gomutants.txt")"
  echo
  # The summary lines are printed last, in a fixed order.
  grep -v -E '^(arbitrated|unstable|other_tool_wrong|verdict_mismatches):' "$res/compare.txt"
  echo "speedup_vs_gremlins: $sp_gr"
  echo "speedup_vs_gomutants: $sp_gm"
  grep -E '^(arbitrated|unstable|other_tool_wrong|verdict_mismatches):' "$res/compare.txt"

  # Files a tool left in a clone were restored during the run (restore_clean).
  # They are listed here and do not fail the target.
  local record base
  for record in "$res"/left-behind-*.txt; do
    [ -f "$record" ] || continue
    base="$(basename "$record" .txt)"
    echo "left_behind: ${base#left-behind-}: $(cut -c4- "$record" | paste -sd' ' -)"
  done

  # Pass criteria.
  local min_op min_val sp
  case "$name" in
    cobra) min_op=">=" min_val=3.0 ;;
    *) min_op=">" min_val=1.0 ;;
  esac
  [ "$rc" -eq 0 ] || { echo "FAIL $name: no verdict could be compared with at least one tool" >&2; status=1; }
  # A tool that decided under half of what it could has not measured anything.
  local insufficient key n of m
  insufficient="$(grep '^insufficient_' "$res/compare.txt" || true)"
  while read -r key n of m; do
    [ "$of" = of ] || continue
    key="${key%:}"
    echo "FAIL $name: ${key#insufficient_} decided only $n of $m mutants; its time is not a measurement" >&2
    status=1
  done <<< "$insufficient"
  [ "$mismatches" = 0 ] || { echo "FAIL $name: verdict_mismatches is $mismatches, want 0" >&2; status=1; }
  for sp in "$sp_gr" "$sp_gm"; do
    awk -v s="$sp" -v m="$min_val" -v op="$min_op" 'BEGIN { exit !(op == ">=" ? s >= m : s > m) }' \
      || { echo "FAIL $name: speedup $sp is not $min_op $min_val" >&2; status=1; }
  done
  [ "$status" -ne 0 ] || echo "PASS $name" >&2
  return "$status"
}

# Runs gokaiju once and checks every mutant in its report against go test.
oracle_target() { # name url commit package
  local name="$1" url="$2" commit="$3" pkg="$4"
  local dir="$SRC/${name%%/*}" res="$RESULTS/$name" t0 t1 rc=0 goflags

  ensure_clone "$dir" "$url" "$commit"
  mkdir -p "$res"
  rm -f "$res/left-behind-oracle-gokaiju.txt" "$res/left-behind-oracle.txt"
  goflags="$(target_goflags "$dir")" || return 1
  {
    echo "target: $name $url @ $commit"
    echo "package: $pkg"
    echo "workers: $WORKERS  oracle runs: $ORACLE_RUNS"
    echo "target go: $(cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" go version)"
    echo "target GOFLAGS: $goflags"
    echo "caller GOFLAGS: ${CALLER_GOFLAGS:-(unset)}"
    echo "history: $HISTORY"
    echo "gokaiju: $GOKAIJU_BINARY"
  } > "$res/oracle-env.txt"
  (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" go test -count=1 "$pkg" > "$res/oracle-warmup.log" 2>&1) \
    || { echo "target tests fail on $TARGET_GOTOOLCHAIN, see $res/oracle-warmup.log" >&2; return 1; }
  log "$name: running gokaiju"
  t0="$(now)"
  (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" "$BIN/gokaiju" --workers "$WORKERS" -o "$res/oracle-gokaiju.json" "$pkg" > "$res/oracle-gokaiju.log" 2>&1) \
    || { echo "gokaiju failed on $name, see $res/oracle-gokaiju.log" >&2; return 1; }
  t1="$(now)"
  restore_clean "$dir" "$res/left-behind-oracle-gokaiju.txt" "$name: oracle gokaiju run" || return 1
  echo
  echo "=== $name ($commit): oracle ==="
  echo "gokaiju: $GOKAIJU_BINARY, $(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.3f", b - a }') s, workers $WORKERS"
  echo "GOFLAGS: $goflags (caller: ${CALLER_GOFLAGS:-(unset)}), history: $HISTORY"
  (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" "$BIN/benchcmp" oracle \
    -dir "$dir" -pkg "$pkg" -out "$res/oracle.txt" -runs "$ORACLE_RUNS" -history "$HISTORY" \
    -ref "gokaiju=$res/oracle-gokaiju.json") || rc=$?
  [ "$rc" -le 1 ] || die "benchcmp oracle failed on $name"
  [ "$rc" -eq 0 ] || echo "FAIL $name: oracle_mismatches is not 0" >&2
  restore_clean "$dir" "$res/left-behind-oracle.txt" "$name: oracle" || rc=1
  return "$rc"
}

# Applies one re-run edit to a file in a clone. OLD must occur exactly once.
apply_edit() { # dir file old new
  local dir="$1" file="$2" old="$3" new="$4" count
  count="$(OLD="$old" perl -0777 -ne 'my $n = 0; my $p = 0; while (($p = index($_, $ENV{OLD}, $p)) >= 0) { $n++; $p++ } print $n' "$dir/$file")" \
    || { echo "cannot read $dir/$file" >&2; return 1; }
  [ "$count" = 1 ] || { echo "re-run edit: text occurs $count times in $file, want 1: $old" >&2; return 1; }
  OLD="$old" NEW="$new" perl -0777 -i -pe 'substr($_, index($_, $ENV{OLD}), length $ENV{OLD}) = $ENV{NEW}' "$dir/$file"
}

# Succeeds when a clone is in a scenario's state: nochange is clean; edit has only
# the edited file modified, with the diff saved when the edit was applied.
expected_state() { # dir scenario file saved-diff
  local dir="$1" scen="$2" file="$3" saved="$4" dirty
  dirty="$(dirty_files "$dir")" || return 1
  if [ "$scen" = nochange ]; then [ -z "$dirty" ]; return; fi
  [ "$dirty" = " M $file" ] || return 1
  git -C "$dir" diff | cmp -s - "$saved"
}

# Puts a clone back into a scenario's state after a run. Anything else the run
# left behind is recorded and reverted; for edit the edit is applied again.
restore_expected() { # dir scenario file saved-diff record label
  local dir="$1" scen="$2" file="$3" saved="$4" record="$5" label="$6"
  if expected_state "$dir" "$scen" "$file" "$saved"; then return 0; fi
  restore_clean "$dir" "$record" "$label" || return 1
  if [ "$scen" = edit ]; then
    apply_edit "$dir" "$file" "$EDIT_OLD" "$EDIT_NEW" || return 1
  fi
  if ! expected_state "$dir" "$scen" "$file" "$saved"; then
    echo "FAIL $label: clone is not in the $scen state after restoring" >&2
    return 1
  fi
}

# Sets CMD to a re-run mode. Cache paths belong to this measurement, outside the
# target clone. All existing tool policies are also used for their seed runs.
rerun_cmd() { # mode report gomutants-cache package gokaiju-cache-root
  local mode="$1" report="$2" cache="$3" pkg="$4" gokaiju_cache="${5:-}"
  case "$mode" in
    gokaiju-full) tool_cmd gokaiju "$report" "$pkg" ;;
    gokaiju-diff) CMD=("$BIN/gokaiju" --workers "$WORKERS" --diff HEAD -o "$report" "$pkg") ;;
    gokaiju-cache) CMD=("$BIN/gokaiju" --workers "$WORKERS" --cache --cache-dir "$gokaiju_cache" -o "$report" "$pkg") ;;
    gokaiju-cache-diff) CMD=("$BIN/gokaiju" --workers "$WORKERS" --cache --cache-dir "$gokaiju_cache" --diff HEAD -o "$report" "$pkg") ;;
    gremlins-full) tool_cmd gremlins "$report" "$pkg" ;;
    gremlins-diff) CMD=("$BIN/gremlins" unleash --workers "$WORKERS" --timeout-coefficient "$GREMLINS_TIMEOUT_COEFFICIENT" --silent --diff HEAD --output "$report" "$pkg") ;;
    gomutants-cache) CMD=("$BIN/gomutants" -workers "$WORKERS" "-cache=$cache" -quiet "-only=$MUTATORS" -output "$report" "$pkg") ;;
    gomutants-cache-since) CMD=("$BIN/gomutants" -workers "$WORKERS" "-cache=$cache" -changed-since HEAD -quiet "-only=$MUTATORS" -output "$report" "$pkg") ;;
    *) echo "unknown re-run mode: $mode" >&2; return 1 ;;
  esac
}

# Records the exact command, both wall-clock timestamps, exit status and elapsed
# seconds. CLI logs retain all cache hit/miss/bypass lines, including empty seeds.
record_rerun_command() { # dir output-prefix (CMD is already set)
  local dir="$1" prefix="$2" t0 t1
  {
    printf 'cwd: %s\nGOFLAGS: %s\nGOTOOLCHAIN: %s\ncommand:' "$dir" "$GOFLAGS" "$TARGET_GOTOOLCHAIN"
    printf ' %q' "${CMD[@]}"
    printf '\n'
  } > "$prefix-command.txt"
  cp "$prefix-command.txt" "$prefix.log" || return 1
  t0="$(now)"
  RERUN_RC=0
  (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" "${CMD[@]}" >> "$prefix.log" 2>&1) || RERUN_RC=$?
  t1="$(now)"
  printf 'started_unix: %s\nfinished_unix: %s\nexit: %s\n' "$t0" "$t1" "$RERUN_RC" >> "$prefix.log"
  printf '%s\n' "$RERUN_RC" > "$prefix-exit.txt"
  awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.3f\n", b - a }' > "$prefix-seconds.txt"
  jq -n --argjson start "$t0" --argjson finish "$t1" --argjson status "$RERUN_RC" \
    '{started_unix: $start, finished_unix: $finish, exit: $status, seconds: ($finish - $start)}' > "$prefix-timestamps.json"
}

# Empty cache trees are real seed states, not errors or cache hits. Preserve
# permissions and mtimes, and inventory the complete tree rather than a marker.
snapshot_gokaiju_cache() { # live seed state-file
  mkdir -m 700 -p "$1" "$2" || return 1
  cp -pR "$1/." "$2/" || return 1
  "$BIN/benchcmp" cache-state -dir "$2" > "$3"
}

restore_gokaiju_cache() { # seed live state-file
  rm -rf "$2"
  mkdir -m 700 -p "$2" || return 1
  cp -pR "$1/." "$2/" || return 1
  "$BIN/benchcmp" cache-state -dir "$2" > "$3"
}

# Strictly compare actual reports and exits, without status arbitration. A
# mismatch is retained as evidence and fails the comparison, not hidden to make
# a speed table look stable. Empty diff reports can legitimately match.
compare_cached_run() { # uncached-prefix cached-prefix output-json
  local ref="$1" other="$2" output="$3" rc=0
  "$BIN/benchcmp" cache-compare -ref "$ref.json" -other "$other.json" \
    -ref-exit "$(cat "$ref-exit.txt")" -other-exit "$(cat "$other-exit.txt")" \
    > "$output" 2> "${output%.json}.log" || rc=$?
  if [ "$rc" -ne 0 ]; then
    printf 'cache comparison exit %s: %s\n' "$rc" "$output" > "$(dirname "$output")/failed-$(basename "$output" .json).txt"
  fi
}

# Each cached mode/run/scenario starts with its own identical clean-tree seed.
# The clone is put back into its scenario state after every tool invocation.
rerun_scenario() { # name dir pkg scenario rr
  local name="$1" dir="$2" pkg="$3" scen="$4" rr="$5" sres run=1 mode report cache seed
  sres="$rr/$scen"
  mkdir -p "$sres"
  for mode in $RERUN_MODES; do : > "$sres/times-$mode.txt"; done
  while [ "$run" -le "$RUNS" ]; do
    for mode in $(rotated "$((run - 1))" $RERUN_MODES); do
      report="$sres/$mode-run$run.json"
      cache="$rr/gomutants-cache.json"
      case "$mode" in
        gomutants-*) cp "$rr/gomutants-cache-seed.json" "$cache" || return 1 ;;
        gokaiju-cache|gokaiju-cache-diff)
          seed="$rr/$mode-seed"
          restore_gokaiju_cache "$seed" "$rr/gokaiju-cache-live" "$sres/$mode-run$run-cache-before.json" || return 1
          ;;
      esac
      rerun_cmd "$mode" "$report" "$cache" "$pkg" "$rr/gokaiju-cache-live" || return 1
      log "$name: $scen run $run/$RUNS: $mode"
      record_rerun_command "$dir" "$sres/$mode-run$run" || return 1
      if [ "$RERUN_RC" -ne 0 ]; then
        echo "$mode exited $RERUN_RC on $name ($scen, run $run), see $sres/$mode-run$run.log" > "$sres/failed-$mode-run$run.txt"
      elif [ ! -e "$report" ]; then
        echo "no-report: $mode wrote no report on $name ($scen, run $run), see $sres/$mode-run$run.log" > "$sres/failed-$mode-run$run.txt"
      else
        cat "$sres/$mode-run$run-seconds.txt" >> "$sres/times-$mode.txt"
      fi
      case "$mode" in
        gokaiju-cache|gokaiju-cache-diff)
          "$BIN/benchcmp" cache-state -dir "$rr/gokaiju-cache-live" > "$sres/$mode-run$run-cache-after.json" || return 1
          ;;
      esac
      restore_expected "$dir" "$scen" "$EDIT_FILE" "$rr/edit.diff" "$sres/left-behind-$mode-run$run.txt" "$name: $mode run $run" || return 1
    done
    compare_cached_run "$sres/gokaiju-full-run$run" "$sres/gokaiju-cache-run$run" "$sres/comparison-full-run$run.json" || return 1
    compare_cached_run "$sres/gokaiju-diff-run$run" "$sres/gokaiju-cache-diff-run$run" "$sres/comparison-diff-run$run.json" || return 1
    run=$((run + 1))
  done
}

# Prints each re-run mode's median and per-run seconds, and the mutant count and
# status histogram of its last report, then lists the failed and left-behind files.
rerun_summary() { # name rr
  local name="$1" rr="$2" scen mode f med runs last stats list
  echo "rerun $name: seconds (median, then each run); last report: mutants and statuses"
  for scen in nochange edit; do
    echo "scenario $scen"
    for mode in $RERUN_MODES; do
      f="$rr/$scen/times-$mode.txt"
      if [ -s "$f" ]; then
        med="$("$BIN/benchcmp" median "$f")" || return 1
        runs="$(paste -sd' ' "$f")"
      else
        med="-"
        runs="-"
      fi
      last="$rr/$scen/$mode-run$RUNS.json"
      if [ -s "$last" ]; then
        stats="$(jq -r '[(.files // [])[] | (.mutations // [])[] | .status] | "\(length) mutants: " + (group_by(.) | map("\(.[0])=\(length)") | join(" "))' "$last")" || return 1
      else
        stats="no report"
      fi
      printf '  %-22s median %s  runs [%s]  %s\n' "$mode" "$med" "$runs" "$stats"
    done
    for mode in full diff; do
      for f in "$rr/$scen"/comparison-"$mode"-run*.json; do
        [ -f "$f" ] || continue
        jq -r --arg name "$(basename "$f")" '"  \($name): equal=\(.equal) exits=\(.ref_exit)/\(.other_exit) identities=\(.ref_mutants)/\(.other_mutants) differences=\(.differences | length) errors=\(.errors | length)"' "$f" || return 1
      done
    done
  done
  echo "failed and left-behind files:"
  list="$(find "$rr" \( -name 'failed-*' -o -name 'left-behind-*' \) | sort)"
  if [ -z "$list" ]; then echo "  (none)"; else printf '%s\n' "$list" | sed 's/^/  /'; fi
}

# Re-run caches and diff modes on the clean tree and one uncommitted edit.
# Every invocation uses a new work result directory; existing evidence is kept.
rerun_target() { # name url commit package
  local name="$1" url="$2" commit="$3" pkg="$4"
  local dir="$SRC/${name%%/*}" rr="$RESULTS/$name/rerun" line goflags cache seed mode uncached prefix

  ensure_clone "$dir" "$url" "$commit"
  require_clean "$dir" "$name" || return 1
  goflags="$(target_goflags "$dir")" || return 1
  line="$(printf '%s\n' "$RERUN_EDITS" | awk -F'|' -v n="$name" '$1 == n')"
  [ -n "$line" ] || { echo "no re-run edit for $name" >&2; return 1; }
  IFS='|' read -r _ EDIT_FILE EDIT_OLD EDIT_NEW <<< "$line"

  mkdir -p "$rr" || return 1
  rr="$(mktemp -d "$rr/cache-$(date -u +%Y%m%dT%H%M%SZ)-XXXXXX")" || return 1
  log "$name: rerun results: $rr"
  {
    echo "target: $name $url @ $commit"
    echo "package: $pkg"
    echo "rerun modes: $RERUN_MODES"
    echo "workers: $WORKERS  runs: $RUNS"
    echo "gremlins timeout coefficient: $GREMLINS_TIMEOUT_COEFFICIENT"
    echo "target go: $(cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" go version)"
    echo "target GOFLAGS: $goflags"
    echo "caller GOFLAGS: ${CALLER_GOFLAGS:-(unset)}"
    echo "gokaiju binary SHA-256: $(shasum -a 256 "$BIN/gokaiju")"
    echo "mutators: $MUTATORS"
    echo "edit: $EDIT_FILE: $EDIT_OLD -> $EDIT_NEW"
    for mode in $RERUN_MODES; do rerun_cmd "$mode" REPORT "$rr/gomutants-cache.json" "$pkg" "$rr/gokaiju-cache-live" || return 1; echo "$mode: ${CMD[*]}"; done
    echo "gremlins $GREMLINS_VERSION, gomutants $GOMUTANTS_VERSION, host $(uname -sm), $(go version)"
  } > "$rr/env.txt"

  log "$name: warming up"
  (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" go test -count=1 "$pkg" > "$rr/warmup.log" 2>&1) \
    || { echo "target tests fail on $TARGET_GOTOOLCHAIN, see $rr/warmup.log" >&2; return 1; }

  # The first gomutants run of a target timed out on many mutants (uuid: 50 of 120
  # in the seed run, 0 in a later full run; cause not traced), and the seed would
  # keep those verdicts. So gomutants runs once with its cache off before the seed.
  tool_cmd gomutants "$rr/prewarm-report.json" "$pkg"
  log "$name: warming up gomutants"
  (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" "${CMD[@]}" > "$rr/prewarm.log" 2>&1) \
    || { echo "gomutants warm-up run failed on $name, see $rr/prewarm.log" >&2; return 1; }
  restore_clean "$dir" "$rr/left-behind-prewarm.txt" "$name: gomutants warm-up" || return 1

  # Seed the gomutants cache from the unedited tree; each gomutants run restores it.
  cache="$rr/gomutants-cache.json"
  seed="$rr/gomutants-cache-seed.json"
  rm -f "$cache"
  rerun_cmd gomutants-cache "$rr/seed-report.json" "$cache" "$pkg" || return 1
  log "$name: seeding the gomutants cache"
  (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" "${CMD[@]}" > "$rr/seed.log" 2>&1) \
    || { echo "gomutants seed run failed on $name, see $rr/seed.log" >&2; return 1; }
  [ -s "$cache" ] || { echo "gomutants wrote no cache on $name: $cache" >&2; return 1; }
  cp "$cache" "$seed" || return 1
  restore_clean "$dir" "$rr/left-behind-seed.txt" "$name: seed" || return 1

  # Seed full and diff independently from the clean tree, using the exact binary,
  # workers and flags of timed runs. Retain uncached counterparts for first-run
  # tracking-cost and verdict comparisons. A bypass may leave a valid empty seed.
  for mode in gokaiju-cache gokaiju-cache-diff; do
    case "$mode" in
      gokaiju-cache) uncached=gokaiju-full ;;
      gokaiju-cache-diff) uncached=gokaiju-diff ;;
    esac
    prefix="$rr/$mode-seed-uncached"
    rerun_cmd "$uncached" "$prefix.json" "$cache" "$pkg" "$rr/gokaiju-cache-live" || return 1
    record_rerun_command "$dir" "$prefix" || return 1
    restore_clean "$dir" "$rr/left-behind-$mode-seed-uncached.txt" "$name: $mode uncached seed" || return 1
    [ "$RERUN_RC" -eq 0 ] && [ -s "$prefix.json" ] \
      || { echo "gokaiju uncached seed failed on $name: $prefix.log" >&2; return 1; }
    rm -rf "$rr/gokaiju-cache-live"
    mkdir -m 700 -p "$rr/gokaiju-cache-live" || return 1
    "$BIN/benchcmp" cache-state -dir "$rr/gokaiju-cache-live" > "$rr/$mode-seed-before.json" || return 1
    prefix="$rr/$mode-seed-run"
    rerun_cmd "$mode" "$prefix.json" "$cache" "$pkg" "$rr/gokaiju-cache-live" || return 1
    log "$name: seeding $mode"
    record_rerun_command "$dir" "$prefix" || return 1
    restore_clean "$dir" "$rr/left-behind-$mode-seed.txt" "$name: $mode seed" || return 1
    [ "$RERUN_RC" -eq 0 ] && [ -s "$prefix.json" ] \
      || { echo "gokaiju cache seed failed on $name: $prefix.log" >&2; return 1; }
    snapshot_gokaiju_cache "$rr/gokaiju-cache-live" "$rr/$mode-seed" "$rr/$mode-seed-state.json" || return 1
    compare_cached_run "$rr/$mode-seed-uncached" "$prefix" "$rr/comparison-$mode-seed.json" || return 1
  done
  rerun_scenario "$name" "$dir" "$pkg" nochange "$rr" || return 1

  apply_edit "$dir" "$EDIT_FILE" "$EDIT_OLD" "$EDIT_NEW" || return 1
  git -C "$dir" diff > "$rr/edit.diff" || return 1
  log "$name: testing the edited tree"
  if ! (cd "$dir" && GOTOOLCHAIN="$TARGET_GOTOOLCHAIN" go test -count=1 "$pkg" > "$rr/edit-test.log" 2>&1); then
    restore_clean "$dir" "$rr/left-behind-edit-test.txt" "$name: edit test" || true
    echo "target tests fail on the edited $name, see $rr/edit-test.log" >&2
    return 1
  fi
  if ! rerun_scenario "$name" "$dir" "$pkg" edit "$rr"; then
    restore_clean "$dir" "$rr/left-behind-edit-abort.txt" "$name: edit abort" || true
    return 1
  fi
  git -C "$dir" checkout -q -- "$EDIT_FILE" || return 1
  require_clean "$dir" "$name" || return 1

  rerun_summary "$name" "$rr" > "$rr/summary.txt" || return 1
  cat "$rr/summary.txt"
  [ -z "$(find "$rr" -name 'failed-*' -print -quit)" ]
}

run_target() { # name url commit package
  if [ "$ORACLE" -eq 1 ]; then
    oracle_target "$@"
    return
  fi
  if [ "$RERUN" -eq 1 ]; then
    rerun_target "$@"
    return
  fi
  if [ "$REPORT_ONLY" -eq 0 ]; then
    measure_target "$@" || return 1
  fi
  report_target "$@"
}

# Timings and gremlins' timeouts are only meaningful on a quiet machine: when
# other work keeps the CPUs busy, gremlins reports almost every mutant as
# TIMED OUT.
load="$(uptime | sed 's/.*load averages*: *//' | tr -d ',' | awk '{ print $1 }')"
if [ "$REPORT_ONLY" -eq 0 ] && [ "$ORACLE" -eq 0 ] && awk -v l="$load" -v w="$WORKERS" 'BEGIN { exit !(l > w / 2) }'; then
  log "warning: 1-minute load average is $load while using $WORKERS workers; results may be unreliable"
fi

overall=0
for name in $SELECTED; do
  line="$(printf '%s\n' "$TARGETS" | grep "^$name|")"
  IFS='|' read -r tname url commit pkg <<EOF
$line
EOF
  run_target "$tname" "$url" "$commit" "$pkg" || overall=1
done
exit "$overall"
