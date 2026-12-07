#!/bin/sh
set -eu

repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
destination=${1:-"$HOME/.agents/skills"}
mkdir -p -- "$destination"
destination=$(CDPATH= cd -- "$destination" && pwd -P)

# An exact match against a shipped file is stronger than a name or description.
shipped_file() {
  file=$1
  shift
  [ -f "$file" ] && [ ! -L "$file" ] || return 1
  for history_path do
    for rev in $(git -C "$repo" log --format=%H HEAD -- "$history_path" 2>/dev/null); do
      if git -C "$repo" show "$rev:$history_path" 2>/dev/null | cmp -s "$file" -; then
        return 0
      fi
    done
  done
  return 1
}

for name in pmc pmc-manager pmc-worker; do
  source="skills/$name/SKILL.md"
  dir="$destination/$name"
  if [ ! -r "$repo/$source" ]; then
    printf 'Missing source: %s\n' "$repo/$source" >&2
    exit 1
  fi
  if [ -L "$dir" ] || [ -L "$dir/SKILL.md" ] ||
     { [ -e "$dir" ] && ! cmp -s "$repo/$source" "$dir/SKILL.md" &&
       ! shipped_file "$dir/SKILL.md" "$source" "skills/${name#pmc-}/SKILL.md"; }; then
    printf 'Existing skill left untouched: %s. Review it before installing.\n' "$dir" >&2
    exit 1
  fi
done

for name in pmc pmc-manager pmc-worker; do
  dir="$destination/$name"
  mkdir -p -- "$dir"
  if ! cmp -s "$repo/skills/$name/SKILL.md" "$dir/SKILL.md"; then
    staged=$(mktemp "$dir/.pmc-skill.XXXXXX")
    if ! cp -- "$repo/skills/$name/SKILL.md" "$staged" || ! mv -- "$staged" "$dir/SKILL.md"; then
      rm -f -- "$staged"
      exit 1
    fi
  fi
  printf 'Installed %s\n' "$dir"
done

backup=''
for name in manager worker; do
  dir="$destination/$name"
  if [ ! -e "$dir" ] && [ ! -L "$dir" ]; then
    continue
  fi
  if [ ! -L "$dir" ] && shipped_file "$dir/SKILL.md" "skills/$name/SKILL.md" &&
     extra=$(find "$dir" ! -path "$dir" ! -path "$dir/SKILL.md" -print) && [ -z "$extra" ]; then
    if [ -z "$backup" ]; then
      backup=$(mktemp -d "$(dirname -- "$destination")/pmc-skills-backup.XXXXXX")
    fi
    mv -- "$dir" "$backup/"
    printf 'Moved old PMC skill %s to %s/%s\n' "$dir" "$backup" "$name"
  else
    printf 'Kept %s. Move it out of the skill path only if you confirm it belongs to PMC.\n' "$dir" >&2
  fi
done
