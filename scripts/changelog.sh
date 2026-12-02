#!/usr/bin/env bash
# changelog.sh — release-notes from git history.
#   changelog.sh notes <range>   → grouped markdown of commits in <range> (stdout)
#   changelog.sh rebuild         → regenerate CHANGELOG.md from all annotated tags
# Conventional-commit prefixes are grouped; everything else lands in "Other".
set -euo pipefail

emit_group() {  # $1=header  $2=grep-regex over subjects
  local header="$1" re="$2" lines
  lines="$(git log "$RANGE" --no-merges --pretty='%s' | grep -E "$re" || true)"
  [ -z "$lines" ] && return 0
  echo "### $header"
  echo "$lines" | sed -E 's/^[a-z]+(\([^)]*\))?(!)?: /- /; t; s/^/- /'
  echo
}

cmd_notes() {
  RANGE="$1"
  emit_group "Features"      '^feat(\(|!|:)'
  emit_group "Fixes"         '^fix(\(|!|:)'
  emit_group "Docs"          '^docs(\(|!|:)'
  emit_group "Tests"         '^test(\(|!|:)'
  emit_group "CI/Build"      '^(ci|build)(\(|!|:)'
  emit_group "Refactor"      '^refactor(\(|!|:)'
  # Other = subjects matching none of the known prefixes
  local other
  other="$(git log "$RANGE" --no-merges --pretty='%s' \
    | grep -Ev '^(feat|fix|docs|test|ci|build|refactor|chore)(\(|!|:)' || true)"
  if [ -n "$other" ]; then
    echo "### Other"
    echo "$other" | sed 's/^/- /'
    echo
  fi
}

cmd_rebuild() {
  {
    echo "# Changelog"
    echo
    echo "> Авто-генерируется \`scripts/changelog.sh rebuild\` из аннотированных релиз-тегов. Не редактировать руками."
    echo
    # newest tag first
    for t in $(git tag --sort=-creatordate); do
      echo "## $t"
      echo
      # tag body = everything after the first line of the annotation
      git tag -l --format='%(contents:body)' "$t"
      echo
    done
  } > CHANGELOG.md
}

case "${1:-}" in
  notes)   shift; cmd_notes "${1:?range required}";;
  rebuild) cmd_rebuild;;
  *) echo "usage: changelog.sh {notes <range>|rebuild}" >&2; exit 2;;
esac
