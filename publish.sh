#!/usr/bin/env bash
#
# publish - Interactive helper to bump version tags and warm/list Go module proxy.
#
# Workflow:
# 1. Ensures the working tree is clean (no staged or unstaged changes).
# 2. Determines the latest semantic tag (default prefix "v").
# 3. Ensures HEAD is ahead of the latest tag (unless --force).
# 4. Calculates next version (patch by default) or asks interactively.
# 5. Shows commits since last tag and asks for confirmation.
# 6. Creates and pushes the new tag.
# 7. Lists existing module versions and optionally warms Go module proxy.
#
# Usage:
#   ./publish                      # interactive patch bump
#   ./publish --bump=minor         # bump minor
#   ./publish --bump=major         # bump major
#   ./publish --dry-run            # show what would happen
#   ./publish --skip-proxy        # skip module proxy warm/list
#   ./publish --force              # allow tagging even if HEAD == latest tag
#   ./publish --prefix=v           # tag prefix (default 'v')
#   ./publish --no-confirm         # non-interactive (auto-confirm)
#
# Environment overrides:
#   BUMP=patch|minor|major
#   TAG_PREFIX=v
#
# Requirements:
#   - git
#   - bash
#   - curl (optional, for warming proxy)
#
set -euo pipefail

# -------- Configuration / Defaults --------
BUMP="${BUMP:-}"
TAG_PREFIX="${TAG_PREFIX:-v}"
DRY_RUN=0
SKIP_PROXY=0
NO_CONFIRM=0
FORCE=0

# -------- Utility / Styling --------
color() {
  local code="$1"
  shift
  if [[ -t 1 ]]; then
    printf "\033[%sm%s\033[0m" "$code" "$*"
  else
    printf "%s" "$*"
  fi
}

info()  { echo "$(color 36 [INFO]) $*"; }
warn()  { echo "$(color 33 [WARN]) $*"; }
error() { echo "$(color 31 [ERROR]) $*" >&2; }
success(){ echo "$(color 32 [OK]) $*"; }

die() { error "$*"; exit 1; }

usage() {
  sed -n '1,50p' "$0" | grep -v '^color()' >&2
  exit 1
}

# -------- Parse Args --------
for arg in "$@"; do
  case "$arg" in
    --bump=*)        BUMP="${arg#*=}" ;;
    --dry-run)       DRY_RUN=1 ;;
    --skip-proxy)     SKIP_PROXY=1 ;;
    --no-confirm)    NO_CONFIRM=1 ;;
    --force)         FORCE=1 ;;
    --prefix=*)      TAG_PREFIX="${arg#*=}" ;;
    --help|-h)       usage ;;
    *)
      die "Unknown argument: $arg"
      ;;
  esac
done

# -------- Functions --------
ensure_clean_git_state() {
  if [[ -n "$(git status --porcelain)" ]]; then
    git status --short
    die "Working tree is not clean. Commit or stash changes before publishing."
  fi
  info "Git working tree is clean."
}

latest_tag() {
  git tag --list "${TAG_PREFIX}[0-9]*" | sort -V | tail -n1 || true
}

parse_semver() {
  local version="$1"
  version="${version#${TAG_PREFIX}}" # strip prefix
  IFS='.' read -r MAJOR MINOR PATCH <<< "$version"
  if [[ -z "${MAJOR:-}" || -z "${MINOR:-}" || -z "${PATCH:-}" ]]; then
    die "Failed to parse semantic version from tag: $1"
  fi
}

compute_next_version() {
  local current="$1" bump="$2"
  if [[ -z "$current" ]]; then
    case "$bump" in
      major) echo "${TAG_PREFIX}1.0.0" ;;
      minor) echo "${TAG_PREFIX}0.1.0" ;;
      patch|*) echo "${TAG_PREFIX}0.1.0" ;;
    esac
    return
  fi
  parse_semver "$current"
  case "$bump" in
    major)
      ((MAJOR+=1)); MINOR=0; PATCH=0
      ;;
    minor)
      ((MINOR+=1)); PATCH=0
      ;;
    patch|*)
      ((PATCH+=1))
      ;;
  esac
  echo "${TAG_PREFIX}${MAJOR}.${MINOR}.${PATCH}"
}

ensure_head_ahead() {
  local tag="$1"
  if [[ -z "$tag" ]]; then
    info "No existing tags found (starting fresh)."
    return
  fi
  local tag_commit head_commit
  tag_commit="$(git rev-list -n1 "$tag")"
  head_commit="$(git rev-parse HEAD)"
  if [[ "$tag_commit" == "$head_commit" && $FORCE -eq 0 ]]; then
    die "HEAD matches the latest tag ($tag). Nothing new to release. Use --force to retag."
  fi
}

choose_bump_interactive() {
  local input
  echo >&2
  echo >&2 "Select bump type: [p]atch (default), [m]inor, [M]ajor"
  read -r -p "> " input || true
  case "${input:-}" in
    m|minor) printf "%s\n" "minor" ;;
    M|major) printf "%s\n" "major" ;;
    p|patch|"") printf "%s\n" "patch" ;;
    *) printf "%s\n" "patch" ;;
  esac
}

confirm() {
  local prompt="$1"
  local response
  if [[ $NO_CONFIRM -eq 1 ]]; then
    info "Auto-confirm enabled."
    return 0
  fi
  read -r -p "$prompt [y/N]: " response || true
  case "${response,,}" in
    y|yes) return 0 ;;
    *) return 1 ;;
  esac
}

check_proxy_tools() {
  if [[ $SKIP_PROXY -eq 1 ]]; then
    warn "Skipping module proxy warm/list as requested."
    return
  fi
  if ! command -v go >/dev/null 2>&1; then
    die "Go toolchain not found in PATH."
  fi
  if ! command -v curl >/dev/null 2>&1; then
    warn "curl not found; will skip warming proxy, only version listing will run."
  fi
}

show_commits_since() {
  local tag="$1"
  if [[ -z "$tag" ]]; then
    info "Showing commits (entire history truncated to last 20):"
    git log --oneline -n 20
  else
    local range="${tag}..HEAD"
    if git rev-list "$range" >/dev/null 2>&1; then
      info "Commits since $tag:"
      git log --oneline "$range"
    else
      warn "No commits found since tag $tag."
    fi
  fi
}

warm_module_proxy() {
  if [[ $SKIP_PROXY -eq 1 ]]; then
    warn "Proxy warm/list skipped."
    return
  fi
  local module="$1" version="$2"
  info "Listing existing published versions for $module..."
  if [[ $DRY_RUN -eq 1 ]]; then
    warn "Dry-run: would run: go list -m -versions $module"
  else
    go list -m -versions "$module" || warn "Could not list versions (module may be private or not yet indexed)."
  fi
  if command -v curl >/dev/null 2>&1; then
    local url="https://proxy.golang.org/${module}/@v/${version}.info"
    if [[ $DRY_RUN -eq 1 ]]; then
      warn "Dry-run: would GET $url"
    else
      info "Warming Go module proxy for $version..."
      if curl -fsS "$url" >/dev/null; then
        success "Proxy responded for $module $version."
      else
        warn "Proxy not yet serving $module $version (indexing can take time)."
      fi
    fi
  fi
}

push_tag() {
  local tag="$1"
  if [[ $DRY_RUN -eq 1 ]]; then
    warn "Dry-run: would tag and push: $tag"
    return
  fi
  git tag "$tag"
  git push origin "$tag"
  success "Tag $tag pushed."
}

# -------- Main Logic --------
main() {
  ensure_clean_git_state

  local current_tag
  current_tag="$(latest_tag)"

  ensure_head_ahead "$current_tag"

  if [[ -z "$BUMP" ]]; then
    BUMP="$(choose_bump_interactive)"
  fi

  case "$BUMP" in
    major|minor|patch) ;;
    *) die "Invalid bump type: $BUMP (expected major|minor|patch)" ;;
  esac

  local next_version
  next_version="$(compute_next_version "$current_tag" "$BUMP")"

  info "Current tag: ${current_tag:-<none>}"
  info "Chosen bump: $BUMP"
  info "Next version: $next_version"
  module_path="$(grep '^module ' go.mod | awk '{print $2}')"
  info "Module path: $module_path"
  echo
  show_commits_since "$current_tag"
  echo

  check_proxy_tools

  if ! confirm "Proceed with publishing $next_version?"; then
    die "Aborted by user."
  fi

  push_tag "$next_version"
  warm_module_proxy "$module_path" "$next_version"

  success "Publish workflow complete for $next_version."
}

main "$@"
