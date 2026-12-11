#!/usr/bin/env bash
#
# render-diagrams.sh - render the mermaid blocks in a document to SVG.
#
#   ./scripts/export/render-diagrams.sh docs/project/flows/booking.md
#   ./scripts/export/render-diagrams.sh docs/project/          # a whole tree
#   ./scripts/export/render-diagrams.sh docs/ --check          # only report staleness
#
# Mermaid is the source: it lives in the markdown, GitHub renders it, and a
# changed flow shows up as a readable diff. The SVG is a build artefact needed
# only by the exporter, because pandoc cannot render mermaid.
#
# Output goes to `assets/<document>-NN.svg` and `-NN.pdf` beside the document,
# numbered in the order the blocks appear. Two formats because LaTeX cannot read
# SVG without librsvg installed, and needing one more system package to build a
# document is how a build stops being run. The PDF is the vector the exporter
# embeds; the SVG is what Word and a browser read.
#
# These ARE committed, unlike exported documents: a diagram is part of the text,
# and rendering it needs a toolchain a reader of the repository should not have
# to install.
#
# Requires: node. @mermaid-js/mermaid-cli is fetched by npx at the PINNED version
# below, never "latest": 12.0.0 (2026-09-24) removed --pdfFit and an unpinned
# fetch broke every PDF render overnight. Override with MMDC="<command>" only for
# a renderer known to accept the flags used here.
MERMAID_CLI_VERSION="12.0.0"

set -euo pipefail

CHECK_ONLY=0
TARGETS=()

die()  { printf '\033[31m%s\033[0m\n' "$1" >&2; exit 1; }
note() { printf '\033[32m%s\033[0m\n' "$1"; }
warn() { printf '\033[33m%s\033[0m\n' "$1"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --check) CHECK_ONLY=1; shift ;;
    -*) die "unknown option: $1" ;;
    *)  TARGETS+=("$1"); shift ;;
  esac
done
[ ${#TARGETS[@]} -gt 0 ] || die "nothing to render. Pass a .md file or a directory."

# A global `mmdc` is deliberately not used: its version is unknown, and the flags
# differ between major versions.
MMDC="${MMDC:-}"
if [ "$CHECK_ONLY" -eq 0 ] && [ -z "$MMDC" ]; then
  command -v npx >/dev/null || die "no mermaid renderer: install node (npx fetches the pinned renderer)."
  MMDC="npx --yes @mermaid-js/mermaid-cli@${MERMAID_CLI_VERSION}"
fi

STALE=0

render_doc() {
  local src="$1"
  local dir base assets count
  dir=$(dirname "$src")
  base=$(basename "$src" .md)
  assets="$dir/assets"

  # Pull the mermaid blocks out in order.
  local tmpdir
  tmpdir=$(mktemp -d)
  count=$(awk -v out="$tmpdir" '
    /^[ \t]*```mermaid[ \t]*$/ { n++; inblock = 1; file = sprintf("%s/%02d.mmd", out, n); next }
    inblock && /^[ \t]*```[ \t]*$/ { inblock = 0; close(file); next }
    inblock { print > file }
    END { print n + 0 }
  ' "$src")

  if [ "$count" -eq 0 ]; then
    rm -rf "$tmpdir"
    # Nothing to render, but there may be leftovers from a diagram that was removed.
    if ls "$assets/$base-"*.svg "$assets/$base-"*.pdf >/dev/null 2>&1; then
      if [ "$CHECK_ONLY" -eq 1 ]; then
        warn "$src has no mermaid blocks but $assets/ still holds renders of it"
        STALE=1
      else
        rm -f "$assets/$base-"*.svg "$assets/$base-"*.pdf
        note "pruned stale renders for $src"
      fi
    fi
    return 0
  fi

  mkdir -p "$assets"
  local i ext out fit
  for i in $(seq -f "%02g" 1 "$count"); do
    for ext in svg pdf; do
      out="$assets/$base-$i.$ext"
      if [ "$CHECK_ONLY" -eq 1 ]; then
        if [ ! -f "$out" ]; then
          warn "$src diagram $i has no render at $out"
          STALE=1
        elif [ "$src" -nt "$out" ]; then
          warn "$src is newer than $out. An exported document would carry the old diagram."
          STALE=1
        fi
        continue
      fi
      # mermaid-cli 12 crops a PDF to the drawing by default (11.x needed
      # --pdfFit); without the crop the PDF is a full A4 sheet with a small
      # diagram in one corner, and that is what would land in the export.
      # The renderer's own message is kept: a flag the CLI no longer knows used
      # to surface here as "check the block's syntax".
      # shellcheck disable=SC2086
      if ! log=$($MMDC --input "$tmpdir/$i.mmd" --output "$out" \
            --backgroundColor transparent --quiet 2>&1); then
        printf '%s\n' "$log" | tail -5 >&2
        die "mermaid failed on $src diagram $i (renderer output above)."
      fi
      note "built $out"
    done
  done

  # A diagram that was deleted leaves its SVG behind, and a stale diagram in an
  # exported PDF is worse than a missing one.
  for f in "$assets/$base-"*.svg "$assets/$base-"*.pdf; do
    [ -e "$f" ] || continue
    local n="${f##*-}"; n="${n%.*}"
    if [ "$((10#$n))" -gt "$count" ]; then
      [ "$CHECK_ONLY" -eq 1 ] && { warn "$f is left over from a diagram that no longer exists"; STALE=1; } \
                              || { rm -f "$f"; note "pruned $f"; }
    fi
  done

  rm -rf "$tmpdir"
}

for target in "${TARGETS[@]}"; do
  if [ -d "$target" ]; then
    while IFS= read -r f; do render_doc "$f"; done \
      < <(find "$target" -name '*.md' ! -name '_*.md' | sort)
  else
    render_doc "$target"
  fi
done

[ "$STALE" -eq 1 ] && exit 1
exit 0
