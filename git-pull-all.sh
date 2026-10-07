#!/usr/bin/env bash
#
# git-pull-all.sh
# Safely pull updates across all git repositories found in subdirectories.
#

set -uo pipefail

RECURSIVE=false
DRY_RUN=false
SKIP_DIRTY=true
FF_ONLY=true
TARGET_DIR=""
GIT_ARGS=()

show_help() {
  cat << 'EOF'
Usage: git-pull-all.sh [OPTIONS] [DIRECTORY] [GIT_PULL_ARGS...]

Safely pulls git updates for all subdirectories containing a git repository.

Safety defaults:
  - Skips repos with uncommitted changes (avoids clobbering work in progress).
  - Uses fast-forward only (--ff-only) so it never creates unwanted merge commits.
  - Does NOT push any changes.

Arguments:
  DIRECTORY            Base directory to search in (default: current directory)

Options:
  -r, --recursive      Search recursively at all depths (default: immediate subdirectories only)
  -n, --dry-run        Preview repositories and their status without pulling
  --allow-dirty        Attempt to pull even if there are uncommitted local changes
  --allow-merge        Allow 3-way merge commits (disables default --ff-only)
  --rebase             Rebase local commits onto remote instead of --ff-only
  -h, --help           Show this help message and exit

Any extra git pull arguments can be passed directly (e.g. --autostash).

Examples:
  git-pull-all.sh                  # Safely pull all repos in immediate subdirectories of $PWD
  git-pull-all.sh ~/20p            # Safely pull all repos in ~/20p
  git-pull-all.sh -n ~/20p         # Dry-run preview with dirty/branch status
  git-pull-all.sh -r ~/20p         # Recursive search
  git-pull-all.sh --rebase         # Pull using rebase instead of fast-forward only
EOF
}

# Parse options
while [[ $# -gt 0 ]]; do
  case "$1" in
    -h|--help)
      show_help
      exit 0
      ;;
    -r|--recursive)
      RECURSIVE=true
      shift
      ;;
    -n|--dry-run)
      DRY_RUN=true
      shift
      ;;
    --allow-dirty)
      SKIP_DIRTY=false
      shift
      ;;
    --allow-merge)
      FF_ONLY=false
      shift
      ;;
    --rebase)
      FF_ONLY=false
      GIT_ARGS+=("--rebase")
      shift
      ;;
    --)
      shift
      GIT_ARGS+=("$@")
      break
      ;;
    -*)
      GIT_ARGS+=("$1")
      shift
      ;;
    *)
      if [[ -z "$TARGET_DIR" && -d "$1" ]]; then
        TARGET_DIR="$1"
      else
        GIT_ARGS+=("$1")
      fi
      shift
      ;;
  esac
done

if [[ -z "$TARGET_DIR" ]]; then
  TARGET_DIR="."
fi

if [[ ! -d "$TARGET_DIR" ]]; then
  echo "Error: Directory '$TARGET_DIR' does not exist." >&2
  exit 1
fi

TARGET_DIR="$(cd "$TARGET_DIR" && pwd)"

# Color support
if [[ -t 1 ]]; then
  BOLD="\033[1m"
  GREEN="\033[0;32m"
  YELLOW="\033[0;33m"
  RED="\033[0;31m"
  CYAN="\033[0;36m"
  DIM="\033[2m"
  RESET="\033[0m"
else
  BOLD=""
  GREEN=""
  YELLOW=""
  RED=""
  CYAN=""
  DIM=""
  RESET=""
fi

echo -e "${BOLD}Scanning for git repositories in:${RESET} $TARGET_DIR"
if [ "$RECURSIVE" = true ]; then
  echo "Search mode: Recursive"
  FIND_DEPTH_ARGS=()
else
  echo "Search mode: Immediate subdirectories only"
  FIND_DEPTH_ARGS=(-maxdepth 2)
fi

# Find all .git directories/files inside subdirectories
repos=()
while IFS= read -r -d '' git_entry; do
  repo_dir="$(dirname "$git_entry")"
  # Exclude target directory itself if it is a git repo
  if [[ "$repo_dir" != "$TARGET_DIR" ]]; then
    repos+=("$repo_dir")
  fi
done < <(find "$TARGET_DIR" -mindepth 2 "${FIND_DEPTH_ARGS[@]}" -name .git -prune -print0 | sort -z)

if [[ ${#repos[@]} -eq 0 ]]; then
  echo "No git repositories found in subdirectories of $TARGET_DIR"
  exit 0
fi

echo -e "Found ${BOLD}${#repos[@]}${RESET} repository(ies)."
echo "=================================================="

# Assemble pull flags
PULL_FLAGS=()
if [ "$FF_ONLY" = true ]; then
  PULL_FLAGS+=("--ff-only")
fi
PULL_FLAGS+=("${GIT_ARGS[@]}")

if [ "$DRY_RUN" = true ]; then
  echo -e "${YELLOW}Dry-run mode: Showing repository statuses (no updates will be performed).${RESET}"
  for repo in "${repos[@]}"; do
    repo_name="$(basename "$repo")"
    branch="$(git -C "$repo" rev-parse --abbrev-ref HEAD 2>/dev/null || echo "unknown")"
    
    # Check dirty status
    dirty_tracked="$(git -C "$repo" status --porcelain -uno 2>/dev/null)"
    remote_count="$(git -C "$repo" remote | wc -l)"
    
    status_str="ready"
    if [[ "$remote_count" -eq 0 ]]; then
      status_str="${DIM}no remote${RESET}"
    elif [[ -n "$dirty_tracked" ]]; then
      status_str="${YELLOW}uncommitted changes${RESET}"
    else
      status_str="${GREEN}clean${RESET}"
    fi

    echo -e "  - ${BOLD}$repo_name${RESET} (${branch}) [${status_str}] -> $repo"
  done
  echo "=================================================="
  exit 0
fi

success_count=0
up_to_date_count=0
skipped_dirty=()
skipped_merge=()
skipped_no_remote=()
failed_repos=()

for repo in "${repos[@]}"; do
  repo_name="$(basename "$repo")"
  branch="$(git -C "$repo" rev-parse --abbrev-ref HEAD 2>/dev/null || echo "detached")"

  echo
  echo -e "${BOLD}${CYAN}==> [${repo_name}]${RESET} (${branch}) in $repo"

  # Check if remote exists
  if ! git -C "$repo" remote >/dev/null 2>&1 || [[ -z "$(git -C "$repo" remote)" ]]; then
    echo -e "    ${DIM}Skipped: No remote repository configured.${RESET}"
    skipped_no_remote+=("$repo_name")
    continue
  fi

  # Check if there is an upstream tracking branch configured
  if ! git -C "$repo" rev-parse --abbrev-ref '@{u}' >/dev/null 2>&1; then
    echo -e "    ${DIM}Skipped: No upstream tracking branch set for '$branch'.${RESET}"
    skipped_no_remote+=("$repo_name")
    continue
  fi

  # Safety check: skip if uncommitted tracked changes
  if [ "$SKIP_DIRTY" = true ]; then
    dirty_tracked="$(git -C "$repo" status --porcelain -uno 2>/dev/null)"
    if [[ -n "$dirty_tracked" ]]; then
      echo -e "    ${YELLOW}Skipped: Has uncommitted changes (commit or stash first, or use --allow-dirty).${RESET}"
      skipped_dirty+=("$repo_name")
      continue
    fi
  fi

  # Perform git pull
  pull_output=""
  if pull_output="$(git -C "$repo" pull "${PULL_FLAGS[@]}" 2>&1)"; then
    echo "$pull_output"
    if [[ "$pull_output" =~ "Already up to date" ]]; then
      ((up_to_date_count++))
    else
      ((success_count++))
    fi
  else
    # Check if failure was due to cannot fast-forward (would cause merge)
    if [[ "$pull_output" =~ "Not possible to fast-forward" || "$pull_output" =~ "fatal: Not possible to fast-forward" ]]; then
      echo -e "    ${YELLOW}Skipped: Pulling would require a merge commit (cannot fast-forward).${RESET}"
      echo -e "    ${DIM}$pull_output${RESET}"
      skipped_merge+=("$repo_name")
    else
      echo -e "    ${RED}Failed:${RESET}"
      echo "$pull_output"
      failed_repos+=("$repo_name")
    fi
  fi
done

echo
echo "=================================================="
total_success=$((success_count + up_to_date_count))
echo -e "Summary: ${GREEN}${total_success} successful${RESET} (${success_count} updated, ${up_to_date_count} up-to-date), ${RED}${#failed_repos[@]} failed${RESET}"

if [[ ${#skipped_dirty[@]} -gt 0 ]]; then
  echo -e "${YELLOW}Skipped due to uncommitted changes (${#skipped_dirty[@]}):${RESET} ${skipped_dirty[*]}"
fi

if [[ ${#skipped_merge[@]} -gt 0 ]]; then
  echo -e "${YELLOW}Skipped due to merge required / diverged (${#skipped_merge[@]}):${RESET} ${skipped_merge[*]}"
fi

if [[ ${#skipped_no_remote[@]} -gt 0 ]]; then
  echo -e "${DIM}Skipped due to no remote or upstream (${#skipped_no_remote[@]}):${RESET} ${skipped_no_remote[*]}"
fi

if [[ ${#failed_repos[@]} -gt 0 ]]; then
  echo -e "${RED}Failed repositories (${#failed_repos[@]}):${RESET} ${failed_repos[*]}"
  exit 1
fi

exit 0
