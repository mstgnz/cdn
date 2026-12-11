#!/usr/bin/env bash
#
# export-doc.sh - turn a standard-shaped markdown document into a PDF or a DOCX.
#
#   ./scripts/export/export-doc.sh docs/partner/onepager.md
#   ./scripts/export/export-doc.sh docs/internal/pricing.md --format docx
#   ./scripts/export/export-doc.sh docs/product/roadmap.md --format both --out /tmp
#   ./scripts/export/export-doc.sh docs/partner/     # every document in a directory
#
# Output goes to ~/Downloads by default, NOT into the repository. An exported
# file is a thing you are about to send, not a thing the project keeps: it is
# one command away from being regenerated, and a committed copy only creates a
# second version of the document to disagree with the first.
#
# Everything the export needs comes from the document's own front matter, so two
# people exporting the same file get the same file back. Nothing is passed on
# the command line that changes how the document reads.
#
# Requires: pandoc, and for PDF, xelatex (MacTeX or TeX Live).

set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PREAMBLE_SRC="$HERE/preamble.tex"
EXPORT_LUA="$HERE/export.lua"
REFERENCE_DOCX="$HERE/reference.docx"
STAMP_DOCX="$HERE/stamp-docx.py"

FORMAT="pdf"
OUTDIR="${DOCS_EXPORT_DIR:-$HOME/Downloads}"
TARGETS=()

die() { printf '\033[31m%s\033[0m\n' "$1" >&2; exit 1; }
note() { printf '\033[32m%s\033[0m\n' "$1"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --format) FORMAT="${2:-}"; shift 2 ;;
    --out)    OUTDIR="${2:-}"; shift 2 ;;
    -h|--help) sed -n '2,20p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    -*) die "unknown option: $1" ;;
    *)  TARGETS+=("$1"); shift ;;
  esac
done

[ ${#TARGETS[@]} -gt 0 ] || die "nothing to export. Pass a .md file or a directory."
command -v pandoc >/dev/null || die "pandoc not found. brew install pandoc"
if [ "$FORMAT" = "pdf" ] || [ "$FORMAT" = "both" ]; then
  command -v xelatex >/dev/null || die "xelatex not found. Install MacTeX, or use --format docx"
fi

# ------------------------------------------------------------------ metadata
fm() {
  awk -v key="$2" '
    NR == 1 && $0 != "---" { exit }
    NR == 1 { infm = 1; next }
    infm && $0 == "---" { exit }
    infm {
      k = $0; sub(/:.*/, "", k); gsub(/^[ \t]+|[ \t]+$/, "", k)
      if (k == key) {
        v = substr($0, index($0, ":") + 1)
        gsub(/^[ \t]+|[ \t]+$/, "", v)
        gsub(/^["'"'"']|["'"'"']$/, "", v)
        print v; exit
      }
    }
  ' "$1"
}

# The stamp is derived from `audience`, never passed in. A confidential document
# that someone remembered to flag is not a control; one that cannot be exported
# without the flag is.
classification_for() {
  case "$1" in
    confidential) echo "CONFIDENTIAL" ;;
    internal)     echo "INTERNAL" ;;
    partner)      echo "" ;;
    public)       echo "" ;;
    *)            echo "UNCLASSIFIED" ;;
  esac
}

# ------------------------------------------------------------------- one file
export_one() {
  local src="$1"
  local fmt="$2"

  [ -f "$src" ] || die "not a file: $src"
  [ "$(head -1 "$src")" = "---" ] || die "$src has no front matter, so there is nothing to build a cover from"

  local title audience status owner updated lang
  local want_export want_toc want_cover orientation generated

  title=$(fm "$src" title)
  audience=$(fm "$src" audience)
  status=$(fm "$src" status)
  owner=$(fm "$src" owner)
  updated=$(fm "$src" updated)
  lang=$(fm "$src" lang)
  want_export=$(fm "$src" export)
  want_toc=$(fm "$src" export_toc)
  want_cover=$(fm "$src" export_cover)
  orientation=$(fm "$src" export_orientation)
  generated=$(fm "$src" generated_from)

  [ -n "$generated" ] && die "$src is itself generated from $generated. Export the source, not the output."
  [ "$want_export" = "none" ] && { note "skip  $src (export: none)"; return 0; }
  [ -n "$want_export" ] && ! printf '%s' "$want_export" | grep -q "$fmt" && { note "skip  $src (export: $want_export)"; return 0; }

  [ -n "$title" ] || die "$src has no title in its front matter"
  : "${lang:=en}"
  : "${want_toc:=false}"
  : "${want_cover:=true}"
  : "${orientation:=portrait}"

  local stamp footline out dir base
  stamp=$(classification_for "$audience")
  dir=$(dirname "$src")
  base=$(basename "$src" .md)
  out="$OUTDIR/$base.$fmt"
  mkdir -p "$(dirname "$out")"

  # Provenance in the footer: which file this came from, and when it was last
  # meaningfully edited. A printed page that cannot be traced back to a source
  # is the page that gets quoted a year later.
  footline="${src#./} · ${updated:-undated}"
  # A page that leaves the company carries the date only: a repository path is
  # an internal note to that reader (2026-12-01).
  case "$audience" in partner|public) footline="${updated:-undated}" ;; esac
  # A confidential page says whose it is, on every page. A loose sheet found on
  # a desk or left in a printer tray otherwise says only that it is secret, not
  # who it belongs to or who to return it to.
  [ "$stamp" = "CONFIDENTIAL" ] && [ -n "$owner" ] && footline="$footline · ${owner}"
  [ "$status" = "draft" ] && footline="$footline · DRAFT"
  [ "$status" = "superseded" ] && footline="$footline · SUPERSEDED"

  # The cover's author line. `owner` is a person's repository handle, fine on a
  # cover read inside the company and wrong on one that leaves it: a partner or
  # public document names its author in the body, if at all.
  local author="$owner"
  case "$audience" in partner|public) author="" ;; esac

  # The lua filter needs to find the pre-rendered diagrams, and a filter has no
  # way of knowing which file it is processing.
  export DOCSTD_DOC_BASE="$base"
  export DOCSTD_DOC_DIR="$dir"

  local args=(
    --from=markdown+yaml_metadata_block+pipe_tables+fenced_code_blocks
    --lua-filter="$EXPORT_LUA"
    --metadata=title:"$title"
    --metadata=author:"${author:-}"
    --metadata=date:"${updated:-}"
    --metadata=lang:"$lang"
    --resource-path="$dir"
  )
  # The table-of-contents heading is the one label a reader notices in the
  # wrong language, in both output formats.
  local toc_title
  case "$lang" in
    tr) toc_title="İçindekiler" ;;
    *)  toc_title="Contents" ;;
  esac
  [ "$want_toc" = "true" ] && args+=(--toc --toc-depth=3 --metadata=toc-title:"$toc_title")

  case "$fmt" in
    pdf)
      local tmp tex_title
      tmp=$(mktemp -t docstd-preamble).tex
      # The title goes into the running header as RAW LaTeX, so a title that
      # names a symbol (`audit_log`, an env var) breaks the build with
      # "Missing $ inserted" and no hint of which document. The body does not
      # have this problem: pandoc escapes that. Strip the markdown backticks,
      # which would otherwise render as opening quotes, then escape the
      # specials.
      tex_title=$(printf '%s' "$title" | tr -d '`' | sed 's/[&#%_{}$]/\\&/g')
      sed -e "s|__CLASSIFICATION__|${stamp}|g" \
          -e "s|__DOCTITLE__|$(printf '%s' "$tex_title" | sed 's/[\\&|]/\\&/g')|g" \
          -e "s|__FOOTNOTE__|$(printf '%s' "$footline" | sed 's/[&|]/\\&/g; s/_/\\\\_/g')|g" \
          "$PREAMBLE_SRC" > "$tmp"

      args+=(
        --pdf-engine=xelatex
        --include-in-header="$tmp"
        -V documentclass=article
        -V papersize=a4
        -V fontsize=11pt
        -V geometry:margin=2.4cm
        -V geometry:includeheadfoot
        -V mainfont="Georgia"
        -V monofont="Menlo"
        -V monofontoptions="Scale=0.82"
        -V colorlinks=true
        -V linkcolor=black
        -V urlcolor="[HTML]{1A73E8}"
        -V toccolor=black
      )
      [ "$orientation" = "landscape" ] && args+=(-V geometry:landscape)
      [ "$want_cover" != "true" ] && args+=(-V title-meta="$title" --metadata=title:"")

      # pandoc hands the language to article.cls as a global option, which the
      # class reports as unused because babel loads after \ProcessOptions and
      # picks it up there. Cosmetic, every run, and the reason people stop
      # reading build output. Everything else is passed through.
      pandoc "${args[@]}" -o "$out" "$src" 2> >(grep -v "Unused global option" >&2)
      rm -f "$tmp"
      ;;
    docx)
      [ -f "$REFERENCE_DOCX" ] && args+=(--reference-doc="$REFERENCE_DOCX")
      # Word has no running classification banner from pandoc, so the stamp goes
      # into the subtitle where it cannot be missed on the first page.
      [ -n "$stamp" ] && args+=(--metadata=subtitle:"$stamp")
      pandoc "${args[@]}" -o "$out" "$src"
      # Word gets no running footer from pandoc, so a printed page four of a
      # confidential document would carry no marking at all. Add one.
      if [ -f "$STAMP_DOCX" ]; then
        python3 "$STAMP_DOCX" "$out" "$footline" "$stamp"
      fi
      ;;
    *) die "unknown format: $fmt (pdf, docx, both)" ;;
  esac

  note "built $out${stamp:+  [$stamp]}"
}

# ---------------------------------------------------------------------- drive
for target in "${TARGETS[@]}"; do
  if [ -d "$target" ]; then
    while IFS= read -r f; do
      case "$FORMAT" in
        both) export_one "$f" pdf; export_one "$f" docx ;;
        *)    export_one "$f" "$FORMAT" ;;
      esac
    done < <(find "$target" -name '*.md' ! -name 'README.md' ! -name '_*.md' | sort)
  else
    case "$FORMAT" in
      both) export_one "$target" pdf; export_one "$target" docx ;;
      *)    export_one "$target" "$FORMAT" ;;
    esac
  fi
done
