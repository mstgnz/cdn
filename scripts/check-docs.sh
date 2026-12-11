#!/usr/bin/env bash
#
# check-docs.sh - keeps docs/ true to the documentation standard.
#
# Copy into a project as scripts/check-docs.sh and run from the repository root.
# Exits non-zero on any error. Warnings do not fail the run.
#
# Checks:
#   1. every category directory has a README.md index
#   2. docs/README.md links every category directory, and nothing else
#   3. every document carries front matter with the required keys
#   4. every document is linked from its own category index
#   5. audience agrees with the directory it sits in
#   6. relative links resolve
#   7. no empty category directories
#   8. index files carry no front matter, documents are not called README.md
#   9. export safety: the mistakes that stay invisible until somebody exports
#      the document and sends the result
#  10. the handbook exists: project/, its charter and its change gate
#  11. language: English, `lang: tr` only in guides/, legal/, partner/
#  12. the charter and every flow carry a diagram; active rule sets name a test

set -uo pipefail

DOCS="${1:-docs}"
ERRORS=0
WARNINGS=0
TMPDIR_DS=$(mktemp -d)
trap 'rm -rf "$TMPDIR_DS"' EXIT

red()  { printf '\033[31m%s\033[0m\n' "$1"; }
yel()  { printf '\033[33m%s\033[0m\n' "$1"; }
grn()  { printf '\033[32m%s\033[0m\n' "$1"; }

err()  { red   "  FAIL  $1"; ERRORS=$((ERRORS + 1)); }
warn() { yel   "  WARN  $1"; WARNINGS=$((WARNINGS + 1)); }

if [ ! -d "$DOCS" ]; then
  red "No $DOCS/ directory. Run from the repository root, or pass the path."
  exit 1
fi
if [ ! -f "$DOCS/README.md" ]; then
  red "$DOCS/README.md is missing. It is the entry point and is not optional."
  exit 1
fi

# Front matter value for a key, empty if absent.
fm() {
  awk -v key="$2" '
    NR == 1 && $0 != "---" { exit }
    NR == 1 { infm = 1; next }
    infm && $0 == "---" { exit }
    infm {
      split($0, kv, ":")
      k = kv[1]
      gsub(/^[ \t]+|[ \t]+$/, "", k)
      if (k == key) {
        v = substr($0, index($0, ":") + 1)
        gsub(/^[ \t]+|[ \t]+$/, "", v)
        # A value that needs YAML quoting (a title carrying a colon, most
        # often) arrives quoted. The exporter already strips these; without
        # the same line here the linter compares `"Title"` against the H1
        # `Title` and reports a mismatch that cannot be fixed, because
        # unquoting the value is what makes pandoc refuse the document.
        gsub(/^["'"'"']|["'"'"']$/, "", v)
        print v
        exit
      }
    }
  ' "$1"
}

echo
echo "Checking $DOCS/ against the documentation standard"
echo

# Placeholder count: <<like this>> in the body AND the front matter, outside code fences,
# inline code and HTML comments. A placeholder may wrap across lines, so the text is joined
# before matching. Guidance lives in <!-- comments -->, so a filled document may keep it.
holes_in() {
  awk '
    NR == 1 && $0 == "---" { fm = 1; next }
    fm == 1 && $0 == "---" { fm = 2; next }
    /^[ \t]*```/ { fence = !fence; next }
    fence { next }
    { gsub(/`[^`]*`/, "", $0); buf = buf "\n" $0 }
    END {
      while (match(buf, /<!--/)) {
        rest = substr(buf, RSTART + 4)
        if (match(rest, /-->/)) buf = substr(buf, 1, length(buf) - length(rest) - 4) substr(rest, RSTART + 3)
        else buf = substr(buf, 1, length(buf) - length(rest) - 4)
      }
      gsub(/\n/, " ", buf)
      while (match(buf, /<<[^<>]+>>/)) { n++; buf = substr(buf, RSTART + RLENGTH) }
      print n + 0
    }
  ' "$1"
}

# ------------------------------------------------------------------ handbook
# The handbook is what lets someone who does not know the project understand it, and what
# every change is checked against. A repository without it has not adopted the standard.
echo "Handbook"
if [ ! -d "$DOCS/project" ]; then
  err "$DOCS/project/ is missing. The handbook is required: purpose, scope, modules, flows, rule sets."
else
  for req in README.md charter.md change-gate.md; do
    [ -f "$DOCS/project/$req" ] || err "$DOCS/project/$req is missing"
  done
  for sub in modules flows rules; do
    [ -f "$DOCS/project/$sub/README.md" ] || err "$DOCS/project/$sub/README.md is missing"
  done
fi

# ---------------------------------------------------------------- categories
echo "Categories"
while IFS= read -r dir; do
  name=$(basename "$dir")

  if [ ! -f "$dir/README.md" ]; then
    err "$dir/ has no README.md index"
  fi

  count=$(find "$dir" -name '*.md' ! -name 'README.md' | wc -l | tr -d ' ')
  subdirs=$(find "$dir" -mindepth 1 -type d | wc -l | tr -d ' ')
  if [ "$count" -eq 0 ] && [ "$subdirs" -eq 0 ]; then
    err "$dir/ is empty. An unused category is noise: delete it and its index line."
  fi

  if ! grep -q "$name/README.md)" "$DOCS/README.md" 2>/dev/null; then
    err "$DOCS/README.md does not link $name/README.md"
  fi
done < <(find "$DOCS" -mindepth 1 -maxdepth 1 -type d ! -name '_*' | sort)

# Index lines pointing at categories that do not exist.
while IFS= read -r linked; do
  [ -n "$linked" ] && [ ! -d "$DOCS/$linked" ] && err "$DOCS/README.md links $linked/ which does not exist"
done < <(grep -oE '\(\./[a-z0-9-]+/README\.md\)' "$DOCS/README.md" 2>/dev/null | sed -E 's#^\(\./##; s#/README\.md\)$##')

# ----------------------------------------------------------------- documents
echo "Documents"
while IFS= read -r f; do
  rel="${f#"$DOCS"/}"
  dir=$(dirname "$f")
  category=$(basename "$dir")
  base=$(basename "$f")

  # 3. front matter
  if [ "$(head -1 "$f")" != "---" ]; then
    err "$rel has no front matter"
    continue
  fi

  missing=""
  for key in title audience status owner updated lang; do
    [ -z "$(fm "$f" "$key")" ] && missing="$missing $key"
  done
  [ -n "$missing" ] && err "$rel is missing front matter keys:$missing"

  title=$(fm "$f" title)
  audience=$(fm "$f" audience)
  status=$(fm "$f" status)
  updated=$(fm "$f" updated)
  generated=$(fm "$f" generated_from)

  case "$audience" in
    public|partner|internal|confidential|"") ;;
    *) err "$rel has audience '$audience', which is not one of public/partner/internal/confidential" ;;
  esac

  case "$status" in
    draft|active|superseded|archived|"") ;;
    *) err "$rel has status '$status', which is not one of draft/active/superseded/archived" ;;
  esac

  if [ -n "$updated" ] && ! printf '%s' "$updated" | grep -qE '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'; then
    err "$rel has updated '$updated', which is not YYYY-MM-DD"
  fi

  # 11. language. Every document is English; a document whose reader is an outside party in
  # another language may be Turkish, and only in the directories written for outside readers.
  lang=$(fm "$f" lang)
  case "$lang" in
    en|"") ;;
    tr)
      case "$rel" in
        guides/*|legal/*|partner/*) ;;
        *) err "$rel has lang 'tr' outside guides/, legal/, partner/. Everything else is English." ;;
      esac
      ;;
    *) err "$rel has lang '$lang', which is not en (or tr in guides/, legal/, partner/)" ;;
  esac

  # 5. audience against directory. This is the safety check.
  if [ "$category" = "partner" ] && [ "$audience" != "partner" ] && [ "$audience" != "public" ]; then
    err "$rel sits in partner/ but is audience '$audience'. partner/ is send-safe only."
  fi
  if [ "$audience" = "confidential" ] && [ "$category" != "internal" ]; then
    err "$rel is confidential but is not in internal/. Confidential material has one home."
  fi
  # internal/ is the owner's own material, not merely "not public". A document
  # that is only internal-by-default belongs in the category that describes what
  # it is (ops, architecture, product), where nothing implies it is private.
  if [ "$category" = "internal" ] && [ "$audience" != "confidential" ]; then
    err "$rel sits in internal/ but is audience '$audience'. internal/ is confidential only: move the file to the category that matches what it is, or set audience: confidential."
  fi

  # 4. linked from its own index
  if [ -f "$dir/README.md" ] && ! grep -q "$base" "$dir/README.md"; then
    err "$rel is not linked from $category/README.md. An unlisted document is an invisible one."
  fi

  # generated output should not be edited; flag when it has no source
  if [ -n "$generated" ] && [ ! -f "$dir/$generated" ] && [ ! -f "$generated" ]; then
    warn "$rel names generated_from '$generated', which does not resolve"
  fi

  # The cover comes from `title`, the body opens with an H1, and when the two
  # disagree the exported document says one thing on its front page and another
  # on the page after it. Nothing in the markdown reveals that.
  h1=$(awk '
    NR == 1 && $0 == "---" { fm = 1; next }
    fm == 1 && $0 == "---" { fm = 2; next }
    fm == 1 { next }
    /^```/ { fence = !fence; next }
    fence { next }
    /^# / { sub(/^# +/, ""); sub(/ +$/, ""); print; exit }
    /^#{2,} / { exit }
  ' "$f")
  if [ -z "$h1" ]; then
    err "$rel has no H1. Exported, it would open with a cover and then no heading at all."
  elif [ -n "$title" ] && [ "$h1" != "$title" ]; then
    err "$rel: front matter title is '$title' but the body H1 is '$h1'. The export puts one on the cover and the other on the next page."
  fi

  # export front matter
  local_export=$(fm "$f" export)
  case "$local_export" in
    ""|none) ;;
    *) printf '%s' "$local_export" | grep -qE '^(pdf|docx)(,(pdf|docx))*$' \
         || err "$rel has export '$local_export'. Use pdf, docx, pdf,docx or none." ;;
  esac
  for k in export_toc export_cover; do
    v=$(fm "$f" "$k")
    [ -n "$v" ] && [ "$v" != "true" ] && [ "$v" != "false" ] \
      && err "$rel has $k '$v', which is not true or false"
  done
  v=$(fm "$f" export_orientation)
  [ -n "$v" ] && [ "$v" != "portrait" ] && [ "$v" != "landscape" ] \
    && err "$rel has export_orientation '$v', which is not portrait or landscape"

  # Staleness against the code. `updated` is when the file was edited;
  # `verified_at` is when somebody last read it against the code and confirmed
  # it was still true. `covers` names the code it describes. With all three, a
  # document that describes changed code can be found instead of waited for.
  verified=$(fm "$f" verified_at)
  covers=$(fm "$f" covers)
  if [ -n "$verified" ] && ! printf '%s' "$verified" | grep -qE '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'; then
    err "$rel has verified_at '$verified', which is not YYYY-MM-DD"
  fi
  if [ -n "$covers" ] && [ -n "$verified" ] && [ -d .git ]; then
    for path in $covers; do
      [ -e "$path" ] || { warn "$rel says it covers '$path', which does not exist"; continue; }
      lastcode=$(git log -1 --format=%cd --date=short -- "$path" 2>/dev/null)
      if [ -n "$lastcode" ] && [ "$lastcode" \> "$verified" ]; then
        warn "$rel was verified $verified but $path changed on $lastcode. Read it against the code and move verified_at."
      fi
    done
  fi

  # `verified_at` alone is a note to a human: nothing can act on it. It is
  # `covers` that turns it into a report, and the pair is what rule 6 of the
  # standard is made of. Warned for the handbook only, because that is the
  # directory the rule is about; elsewhere a date somebody wrote down by hand is
  # allowed to stay a date somebody wrote down by hand.
  case "$rel" in
    project/*)
      if [ -n "$verified" ] && [ -z "$covers" ]; then
        warn "$rel has verified_at but no covers, so nothing will report when the code it describes moves. Name the paths it describes."
      fi
      # IDs carry their file's slug (R-BILLING-01, M-ORDERS-01, F-CHECKOUT-01); a bare
      # K-01 or D-01 collides with every other file the moment two are cited together.
      bare=$(grep -oE '(^|[^A-Za-z0-9-])[A-Z]-[0-9]{2}([^0-9]|$)' "$f" | grep -vE 'Q-[0-9]{2}' | head -1)
      [ -n "$bare" ] && warn "$rel uses a bare ID like '$(printf '%s' "$bare" | tr -dc 'A-Z0-9-')'. Prefix it with the file's slug: R-<SET>-01, M-<MODULE>-01, F-<FLOW>-01."
      # A line number moves with every edit and no check notices.
      fileline=$(grep -oE '[A-Za-z0-9_./-]+\.(go|ts|tsx|js|jsx|py|sql|php|rb|java|kt|swift|dart|sh|vue):[0-9]+' "$f" | head -1)
      [ -n "$fileline" ] && warn "$rel cites '$fileline'. Cite a file plus a symbol; a line number rots on the next edit."
      ;;
  esac

  # 12. diagrams and tests. The charter's system-at-a-glance diagram is what an outsider
  # reads first; a flow without a diagram cannot show its branches; a rule nobody tests dies.
  case "$rel" in
    project/charter.md|project/flows/*)
      grep -qE '^[[:blank:]]*```mermaid' "$f" || err "$rel has no mermaid diagram. The charter needs its system-at-a-glance diagram, every flow its flow diagram."
      ;;
    project/rules/*)
      if [ "$status" = "active" ] && grep -qiE '^\|[[:blank:]]*(R-[A-Z0-9-]+|Test)[[:blank:]]*\|[[:blank:]]*(none|no|yok|-)?[[:blank:]]*\|' "$f"; then
        err "$rel is active but a rule has no test. Name the test, or add an open-questions row saying when it gets one."
      fi
      ;;
  esac

  # Template placeholders are marked <<like this>> and nothing else is: {braces} cannot be
  # told apart from what a real document quotes (an i18n {discount}, a Handlebars variable).
  holes=$(holes_in "$f")
  if [ "${holes:-0}" -gt 0 ]; then
    if [ "$status" = "draft" ]; then
      warn "$rel still has $holes unfilled placeholder(s) from the template"
    else
      err "$rel is status '$status' but still has $holes unfilled placeholder(s) from the template. A half-filled document reads as a finished one."
    fi
  fi

  [ "$status" = "draft" ] && warn "$rel is still status: draft"
done < <(find "$DOCS" -name '*.md' ! -name 'README.md' ! -name '_*.md' | sort)

# ------------------------------------------------------------- export safety
# These are the failures that markdown hides. A raw <div> renders as nothing in
# both PDF and DOCX without an error, an untagged fence loses its formatting in
# Word, and a link that says "here" exports as the word "here". Each one is only
# noticed by the person who received the file.
echo "Export safety"
while IFS= read -r f; do
  rel="${f#./}"
  [ "$(fm "$f" export)" = "none" ] && continue
  mcount=0

  awk -v rel="$rel" '
    BEGIN { fence = 0; lastlevel = 0; fm = 0 }
    NR == 1 && $0 == "---" { fm = 1; next }
    fm == 1 && $0 == "---" { fm = 2; next }
    fm == 1 { next }

    /^[ \t]*```/ {
      if (fence == 0) {
        fence = 1
        info = $0
        sub(/^[ \t]*```[ \t]*/, "", info)
        if (info == "") print "FENCE|" NR
        else if (info ~ /^mermaid/) print "MERMAID|" NR
      } else {
        fence = 0
      }
      next
    }
    fence == 1 { next }

    /^#+ / {
      level = index($0, " ") - 1
      if (lastlevel > 0 && level > lastlevel + 1) print "SKIP|" NR "|" level "|" lastlevel
      lastlevel = level
    }

    /^[ \t]*<[a-zA-Z][a-zA-Z0-9]*[ >]/ { print "HTML|" NR }

    {
      line = $0
      while (match(line, /!\[[^]]*\]\(https?:/)) {
        print "REMOTEIMG|" NR
        line = substr(line, RSTART + RLENGTH)
      }
      low = tolower($0)
      if (low ~ /\[(here|this|link|buraya|bu|tıkla|şuraya)\]\(/) print "VAGUE|" NR
    }
  ' "$f" > "$TMPDIR_DS/findings" 2>/dev/null

  while IFS='|' read -r kind line a b; do
    case "$kind" in
      FENCE)     err "$rel:$line has an untagged code fence. Tag it with a language, or with 'text'." ;;
      HTML)      err "$rel:$line has raw HTML, which exports to PDF and DOCX as nothing at all." ;;
      REMOTEIMG) err "$rel:$line references a remote image. Commit the file and reference it relatively." ;;
      VAGUE)     err "$rel:$line has link text that names nothing. Exported it reads as that word alone." ;;
      SKIP)      err "$rel:$line skips from heading level $b to $a. The table of contents is built from these." ;;
      MERMAID)
        mcount=$((mcount + 1))
        mdir=$(dirname "$f")
        mbase=$(basename "$f" .md)
        for mext in svg pdf; do
          mfile=$(printf '%s/assets/%s-%02d.%s' "$mdir" "$mbase" "$mcount" "$mext")
          if [ ! -f "$mfile" ]; then
            err "$rel:$line has no render at $mfile. Run scripts/export/render-diagrams.sh."
          elif [ "$f" -nt "$mfile" ]; then
            warn "$rel:$line was edited after $mfile was built. An export would carry the old diagram."
          fi
        done
        ;;
    esac
  done < "$TMPDIR_DS/findings"
done < <(find "$DOCS" -name '*.md' ! -name 'README.md' ! -name '_*.md' | sort)

# --------------------------------------------------------------------- links
echo "Links"
while IFS= read -r f; do
  dir=$(dirname "$f")
  while IFS= read -r target; do
    [ -n "$target" ] && [ ! -e "$dir/$target" ] && err "${f#./} links $target, which does not exist"
  done < <(grep -oE '\]\(\.{1,2}/[^)#]+' "$f" 2>/dev/null | sed -E 's/^\]\(//')
done < <(find "$DOCS" -name '*.md' ! -name '_*.md')

# --------------------------------------------------------------------- index
echo "Index hygiene"
while IFS= read -r idx; do
  if [ "$(head -1 "$idx")" = "---" ]; then
    err "${idx#./} carries front matter. Index files carry none."
  fi
  lines=$(wc -l < "$idx" | tr -d ' ')
  if [ "$lines" -gt 60 ]; then
    warn "${idx#./} is $lines lines. An index past 60 lines means the category should be split."
  fi
  ih=$(holes_in "$idx")
  [ "${ih:-0}" -gt 0 ] && warn "${idx#./} still has $ih unfilled placeholder(s) from the template"
done < <(find "$DOCS" -name 'README.md' | sort)

# ------------------------------------------------------------ standard drift
# The linter and the exporter are copied into each project, so the repository
# builds on its own. The cost of copying is drift; DOCS_STANDARD_HOME, when the
# environment sets it, names the standard's home so the drift shows.
if [ -f "$DOCS/.docs-standard" ]; then
  adopted=$(awk -F': *' '$1 == "version" { print $2 }' "$DOCS/.docs-standard")
  home="${DOCS_STANDARD_HOME:-}"
  if [ -n "$home" ] && [ -f "$home/VERSION" ]; then
    current=$(cat "$home/VERSION")
    if [ -n "$adopted" ] && [ "$adopted" != "$current" ]; then
      warn "this project adopted standard $adopted; the standard is now $current. Re-read $home/README.md."
    fi
  elif [ -n "$home" ]; then
    warn "DOCS_STANDARD_HOME is $home, which has no VERSION file, so drift is not checked."
  fi
else
  warn "$DOCS/.docs-standard is missing, so there is no record of which version of the standard this project adopted."
fi

# ------------------------------------------------------------------- verdict
echo
if [ "$ERRORS" -gt 0 ]; then
  red "$ERRORS error(s), $WARNINGS warning(s)"
  exit 1
fi
if [ "$WARNINGS" -gt 0 ]; then
  yel "clean, with $WARNINGS warning(s)"
  exit 0
fi
grn "clean"
