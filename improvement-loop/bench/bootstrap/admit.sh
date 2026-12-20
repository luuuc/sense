#!/usr/bin/env bash
# admit.sh - the admit stage of bootstrap, no human in it (docs/bootstrap.md).
#
#   pool -> clone -> screen -> compose -> pin -> index the admitted -> verify
#
# The screens are repo-level facts: does it declare this stack, is it maintained,
# is it big enough, is it used. Nothing here opens an index or picks an anchor.
# Admission used to run a seven-bar seam gate over every anchor of every candidate;
# backtested against the four banked go wins it rejected 4 of 4, so it was
# retired. What Sense can win on is Loop 3's question, asked against a scenario
# that exists.
#
# THE POOL is declared, not discovered: verticals/<v>/pool.txt, one
# `repo-key|git-url|framework?` per line, with a `# stack: <manifest>:<needle>`
# directive on top. Discovery-by-API is left out on purpose - a pool the loop
# invents each session is a pool whose "exhausted" claim cannot be checked. A
# declared file is diffable, and widening it is an edit someone can review.
#
#   bash bench/bootstrap/admit.sh php-laravel            # dry run, composes nothing
#   bash bench/bootstrap/admit.sh php-laravel --write    # writes repos.txt/pins/slate.json
#   NO_API=1 bash bench/bootstrap/admit.sh php-laravel   # skip gh; maintained+used UNRUN
#
# The maintained and used screens need `gh`. NO_API=1 leaves them UNRUN, which
# NEVER admits - an unrun screen is not a passed screen.
#
# Knobs: SENSE_CLONES (clone root), SENSE_BIN.
# Idempotent: existing clones are skipped, screen cells are overwritten in place,
# indexes rebuild only when their scan fingerprint stales. Re-running is cheap.

set -uo pipefail
BENCH_DIR="$(cd "$(dirname "$0")/.." && pwd)"
IL_ROOT="$(cd "$BENCH_DIR/.." && pwd)"
cd "$IL_ROOT" || exit 1

VERTICAL="${1:-}"
[ -z "$VERTICAL" ] && { echo "usage: admit.sh <vertical> [--write]" >&2; exit 64; }
shift

WRITE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --write) WRITE="--write"; shift ;;
    *) echo "unknown arg: $1" >&2; exit 64 ;;
  esac
done

VDIR="$IL_ROOT/verticals/$VERTICAL"
# The vertical's own language, from the queue: the size screen counts THIS
# language's files. Counting every extension read umbraco-cms as an 8,228-file
# repo on its TypeScript, and read bitwarden/server - 5,282 .cs files - as 24.
LANG="$(grep "^$VERTICAL|" "$IL_ROOT/verticals.txt" 2>/dev/null | head -1 | cut -d'|' -f2)"
POOL="$VDIR/pool.txt"
CELLS="$VDIR/.screen-cells"
CLONES="${SENSE_CLONES:-$HOME/Developer/luuuc/oss/sense-benchmark/sense}"
BASELINE="$(dirname "$CLONES")/baseline"

[ -d "$VDIR" ] || { echo "no such vertical: $VDIR" >&2; exit 66; }
[ -f "$POOL" ] || { echo "no pool: $POOL (one 'key|url|framework?' per line)" >&2; exit 66; }
mkdir -p "$CELLS"

# The stack marker is the pool's own header, so the in-vertical screen is
# declared next to the candidates it screens.
STACK_MARKER="$(sed -n 's/^# *stack: *//p' "$POOL" | head -1)"
[ -z "$STACK_MARKER" ] && {
  echo "pool has no '# stack: <manifest>:<needle>' header - the in-vertical screen cannot run" >&2
  exit 65; }
echo "## [pool] $POOL  (stack marker: $STACK_MARKER)"

# --- phase 1: everything decidable without a download -------------------------
# A declared hunt returns a large pool (php-laravel: 156) and cloning it whole is
# tens of gigabytes to admit four. maintained and used come free from the facts
# the hunt already recorded; the in-vertical screen then runs against the root
# manifest over the API. A MISSING manifest rejects, a MATCHING one passes, and a
# present-but-non-matching one is UNDECIDED and falls through to the clone -
# never a reject, because a monorepo declares nothing at its root.
frameworks=""; listed_repos=""; SURVIVORS=""
echo "## [screen 1/2] maintained + used, no clone needed"
while IFS='|' read -r key url isfw stars pushed; do
  case "$key" in ''|\#*) continue ;; esac
  url="${url%%#*}"; url="${url// /}"
  isfw="${isfw%%#*}"; isfw="${isfw// /}"
  facts=""; [ -n "${stars:-}" ] && [ -n "${pushed:-}" ] && facts="--stars ${stars// /} --pushed ${pushed// /}"
  # The role column carries TWO declarations and they are not the same thing.
  # `framework` bypasses the marker AND takes the framework slot role, which is
  # barred from the big slot. `listed` bypasses the marker and the stars floor
  # and stays an ordinary application, so its slot follows its SIZE. Conflating
  # them put an 8,228-file app in a medium slot and left the big slot unfilled.
  case "$isfw" in
    framework) facts="$facts --declared"; frameworks="$frameworks,$key" ;;
    listed)    facts="$facts --listed"; listed_repos="$listed_repos,$key" ;;
  esac
  if [ -n "${NO_API:-}" ]; then
    SURVIVORS="$SURVIVORS $key|$url"; continue
  fi
  # shellcheck disable=SC2086
  v=$(python3 bench/bootstrap/screen.py /dev/null --key "$key" --url "$url" \
        --api-only $facts --stack "$STACK_MARKER" --lang "$LANG" --json "$CELLS/$key.json" 2>&1 |
      grep -oE 'SCREEN: [A-Z-]+')
  case "$v" in
    # Sort key = compose.py's picking order: listed first, then stars.
    "SCREEN: CLONE-ME")
      lrank=1; [ "$isfw" = "listed" ] && lrank=0
      SURVIVORS="$SURVIVORS $lrank|$(( 999999999 - ${stars:-0} ))|$key|$url" ;;
    *) printf '   %-22s %s\n' "$key" "${v:-SCREEN FAILED}" ;;
  esac
done < "$POOL"
SURVIVORS=$(printf '%s' "$SURVIVORS" | tr ' ' '\n' | grep -v '^$' | sort | cut -d'|' -f3- | tr '\n' ' ')
n_surv=$(echo $SURVIVORS | wc -w | tr -d ' ')
echo "   $n_surv candidate(s) survive to the clone"

# --- phase 2: clone and screen ONE AT A TIME, in compose's own order ---------
# compose.py fills 4 slots and 1 backup each, best cell first, so walking the
# survivors in that same order and stopping once a dry-run compose is full
# admits exactly what cloning the whole list would. Cloning all survivors first
# (rust-axum: 104) cost tens of gigabytes to admit 8. The baseline arm is cloned
# only for a repo the screen admits.
echo "## [clone + screen 2/2] in pick order, until the slate is full"
api_flag=""; [ -n "${NO_API:-}" ] && api_flag="--no-api"
ADMITTED=""
for pair in $SURVIVORS; do
  key="${pair%%|*}"; url="${pair#*|}"
  fresh=""
  if [ ! -d "$CLONES/$key" ]; then
    echo "   clone $key -> $(basename "$CLONES")"
    git clone --depth 1 -q "$url" "$CLONES/$key" || { echo "   CLONE FAILED: $key"; continue; }
    fresh=1
  fi
  decl=""
  case ",$frameworks," in *",$key,"*) decl="--declared" ;; esac
  case ",$listed_repos," in *",$key,"*) decl="--listed" ;; esac
  # shellcheck disable=SC2086
  v=$(python3 bench/bootstrap/screen.py "$CLONES/$key" --key "$key" --url "$url" \
        --stack "$STACK_MARKER" --lang "$LANG" --json "$CELLS/$key.json" $api_flag $decl 2>&1 |
      grep -oE 'SCREEN: [A-Z]+')
  printf '   %-22s %s\n' "$key" "${v:-SCREEN FAILED}"
  # A rejected clone made by THIS run has done its job (its screen cell is
  # written), so drop it. The clone root is shared: never touch an older one.
  if [ "$v" != "SCREEN: ADMIT" ]; then
    [ -n "$fresh" ] && rm -rf "${CLONES:?}/$key"
    continue
  fi
  ADMITTED="$ADMITTED $key"
  if [ ! -d "$BASELINE/$key" ]; then
    echo "   clone $key -> $(basename "$BASELINE")"
    git clone --depth 1 -q "$url" "$BASELINE/$key" || echo "   CLONE FAILED: $key"
  fi
  # Full = a §7.0 layout (exit 0) with every slot backed.
  if out=$(python3 bench/bootstrap/compose.py "$VERTICAL" --cells "$CELLS" --clones "$CLONES" \
             --frameworks "${frameworks#,}" --listed "${listed_repos#,}") &&
     ! printf '%s' "$out" | grep -q MISSING; then
    echo "   slate full - the remaining survivors are not cloned"
    break
  fi
done
[ -z "$ADMITTED" ] && { echo "no repo cleared the screens - widen pool.txt (try-harder law)" >&2; exit 1; }

echo "## [compose]"
python3 bench/bootstrap/compose.py "$VERTICAL" --cells "$CELLS" --clones "$CLONES" \
        --frameworks "${frameworks#,}" --listed "${listed_repos#,}" $WRITE
rc=$?

if [ -n "$WRITE" ] && [ $rc -eq 0 ]; then
  # Index the SLATE only. The screens never needed an index, so a pool of 28 no
  # longer pays for 28 indexes to admit 4.
  echo "## [index] ensure-index over the composed slate"
  slate_repos=$(grep -v '^#' "$VDIR/repos.txt" | tr '\n' ' ')
  # shellcheck disable=SC2086
  bash bench/lib/ensure-index.sh $slate_repos 2>&1 | grep -E '^\[' || true

  echo "## [verify]"
  python3 bench/bootstrap/slate_check.py "$VERTICAL"
  rc=$?
  echo "## [next] run.sh records bootstrap/slate, then the per-repo loops"
fi
exit $rc
