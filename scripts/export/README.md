# The export layer

Turns a standard-shaped markdown document into a PDF or a DOCX. The authoring
rules that make a document survive the trip are in export.md, which stays with
the documentation standard and is not copied into a project; this file is about
the machinery.

| File | What it is |
|---|---|
| `export-doc.sh` | The exporter. Copied into a project with this directory, as `scripts/export/export-doc.sh` |
| `export.lua` | pandoc filter: removes the duplicated title, neutralises dead cross-document links, refuses remote images |
| `preamble.tex` | The LaTeX header: running header, classification stamp, footer with provenance and page count |
| `stamp-docx.py` | Puts the same footer into a DOCX, which pandoc cannot do |
| `render-diagrams.sh` | Renders each mermaid block to SVG and PDF beside the document, and prunes renders of diagrams that were deleted |
| `reference.docx` | The Word styles. Replace it to change how DOCX output looks |

## Where the output goes

`~/Downloads`, not the repository. Override per run with `--out`, or globally
with `DOCS_EXPORT_DIR`.

Exported files are not committed. They are one command away from being
regenerated, and a committed PDF is a second version of the document that will
eventually disagree with the markdown it came from. If a specific PDF was sent
to somebody and has to be recoverable exactly as sent, that is an archive
problem, not a repository problem: keep the sent file where the sent email is.

## Requirements

```bash
brew install pandoc            # both formats
brew install --cask basictex   # PDF only
```

`preamble.tex` uses only packages present in a BasicTeX install (`fancyhdr`,
`xcolor`). That is a constraint, not an accident: the standard travels to other
machines, and a preamble that needs `tlmgr install` on arrival is a preamble
that stops being run. The page count is produced with a label dropped on the
last page rather than the `lastpage` package, for the same reason.

DOCX needs no TeX at all.

## How the classification stamp works

`audience` in the front matter maps to the banner:

| `audience` | Stamp |
|---|---|
| `confidential` | CONFIDENTIAL, red, on every page including the cover, plus the owner's name in the footer |
| `internal` | INTERNAL |
| `partner`, `public` | none |
| missing | UNCLASSIFIED, which is a prompt to go and fix the front matter |

It is derived, never a command-line argument, and there is no flag to turn it
off. The failure this prevents is not somebody choosing to remove the stamp; it
is somebody exporting in a hurry and never thinking about it.

PDF gets it in the running header on every page. DOCX gets it in the footer, put
there by `stamp-docx.py`, because pandoc's Word writer produces no headers or
footers at all and a cover-page-only marking is worth nothing once page four is
printed and separated.

## Changing how the output looks

- **PDF**: edit `preamble.tex`, or the `-V` variables in `export-doc.sh` for
  font, margin and paper size. `mainfont` is Georgia and `monofont` is Menlo,
  both chosen because they carry the Turkish characters and the box-drawing
  glyphs that ASCII diagrams are made of.
- **DOCX**: open `reference.docx` in Word, restyle Title, Heading 1-4, Body Text
  and Table, save. Every future export picks the new styles up. Do not edit an
  exported document instead: it is thrown away on the next run.

## Regenerating reference.docx from scratch

```bash
pandoc --print-default-data-file reference.docx > reference.docx
```

## Known limits

- **Mermaid needs a separate pass.** pandoc has no mermaid support, so
  `render-diagrams.sh` runs first and the filter substitutes the result. Forget
  the pass and the linter fails; it does not silently ship a page of `graph TD`.
- **DOCX has no running header**, only the footer. Word's header would need the
  same XML surgery again for a line most readers never look at.
- **Very wide tables still overflow** in portrait. `export_orientation:
  landscape` is the fix; there is no automatic column shrinking.
