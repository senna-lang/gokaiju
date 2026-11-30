#!/usr/bin/env bash
# Shared pinned sources for both the historical and additional comparisons.
# name|clone url|commit|package
TARGETS="
cobra|https://github.com/spf13/cobra|adbc8813901bba65827259daa8e22ff94ec1f30e|.
uuid|https://github.com/google/uuid|2d3c2a9cc518326daf99a383f07c4d3c44317e4d|.
gokaiju/report|https://github.com/senna-lang/gokaiju|c437aa2cbb71c670a7a3271f37472e889ddbb588|./internal/report
gokaiju/procgroup|https://github.com/senna-lang/gokaiju|c437aa2cbb71c670a7a3271f37472e889ddbb588|./internal/procgroup
gokaiju/sandbox|https://github.com/senna-lang/gokaiju|c437aa2cbb71c670a7a3271f37472e889ddbb588|./internal/sandbox
gokaiju/gobuild|https://github.com/senna-lang/gokaiju|c437aa2cbb71c670a7a3271f37472e889ddbb588|./internal/gobuild
gokaiju/pipeline|https://github.com/senna-lang/gokaiju|c437aa2cbb71c670a7a3271f37472e889ddbb588|./internal/pipeline
gokaiju/gitdiff|https://github.com/senna-lang/gokaiju|c437aa2cbb71c670a7a3271f37472e889ddbb588|./internal/gitdiff
"
TARGET_NAMES="$(printf '%s\n' "$TARGETS" | awk -F'|' 'NF { print $1 }')"

select_targets() {
  case "$1" in
    "") printf '%s\n' "$TARGET_NAMES" ;;
    gokaiju) printf '%s\n' "$TARGET_NAMES" | grep '^gokaiju/' ;;
    *) printf '%s\n' "$TARGET_NAMES" | grep -Fxq -- "$1" || return 1; printf '%s\n' "$1" ;;
  esac
}
