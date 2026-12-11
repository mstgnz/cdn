#!/usr/bin/env python3
"""
stamp-docx.py - put a running footer into a .docx produced by pandoc.

    stamp-docx.py <file.docx> <left text> [right label]

Word documents produced by pandoc have no headers or footers, so a confidential
document exported to .docx would travel with its classification on the cover
page only. Printed and separated, page four then carries no marking at all.
This adds a footer to every section: provenance on the left, the classification
and the page number on the right.

Pure standard library. Rewrites the archive in place.
"""

import shutil
import sys
import zipfile
from pathlib import Path
from xml.sax.saxutils import escape

REL_ID = "rIdDocStdFooter"
FOOTER_PART = "word/footer1.xml"
NS_W = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
NS_R = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
REL_TYPE = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/footer"
CONTENT_TYPE = (
    "application/vnd.openxmlformats-officedocument.wordprocessingml.footer+xml"
)


def footer_xml(left: str, right: str) -> str:
    left_x, right_x = escape(left), escape(right)
    right_run = ""
    if right_x:
        right_run = (
            '<w:r><w:rPr><w:b/><w:color w:val="B3261E"/><w:sz w:val="16"/></w:rPr>'
            f'<w:t xml:space="preserve">{right_x}   </w:t></w:r>'
        )
    return f"""<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:ftr xmlns:w="{NS_W}" xmlns:r="{NS_R}">
  <w:p>
    <w:pPr>
      <w:tabs><w:tab w:val="right" w:pos="9360"/></w:tabs>
      <w:rPr><w:sz w:val="16"/><w:color w:val="5F6368"/></w:rPr>
    </w:pPr>
    <w:r><w:rPr><w:sz w:val="16"/><w:color w:val="5F6368"/></w:rPr>
      <w:t xml:space="preserve">{left_x}</w:t></w:r>
    <w:r><w:tab/></w:r>
    {right_run}
    <w:fldSimple w:instr=" PAGE ">
      <w:r><w:rPr><w:sz w:val="16"/><w:color w:val="5F6368"/></w:rPr>
        <w:t>1</w:t></w:r>
    </w:fldSimple>
  </w:p>
</w:ftr>"""


def patch(docx: Path, left: str, right: str) -> None:
    src = zipfile.ZipFile(docx)
    parts = {n: src.read(n) for n in src.namelist()}
    order = list(src.namelist())
    src.close()

    if FOOTER_PART in parts:
        raise SystemExit(f"{docx} already carries {FOOTER_PART}; refusing to stamp twice")

    parts[FOOTER_PART] = footer_xml(left, right).encode("utf-8")
    order.append(FOOTER_PART)

    rels_name = "word/_rels/document.xml.rels"
    rels = parts[rels_name].decode("utf-8")
    rel = f'<Relationship Id="{REL_ID}" Type="{REL_TYPE}" Target="footer1.xml"/>'
    parts[rels_name] = rels.replace("</Relationships>", rel + "</Relationships>").encode("utf-8")

    ct_name = "[Content_Types].xml"
    ct = parts[ct_name].decode("utf-8")
    override = f'<Override PartName="/{FOOTER_PART}" ContentType="{CONTENT_TYPE}"/>'
    parts[ct_name] = ct.replace("</Types>", override + "</Types>").encode("utf-8")

    # w:footerReference must be the first child of w:sectPr, before w:pgSz.
    doc_name = "word/document.xml"
    doc = parts[doc_name].decode("utf-8")
    ref = f'<w:footerReference w:type="default" r:id="{REL_ID}"/>'
    if "<w:sectPr" not in doc:
        raise SystemExit(f"{docx} has no section properties to attach a footer to")
    out, i = [], 0
    while True:
        j = doc.find("<w:sectPr", i)
        if j < 0:
            out.append(doc[i:])
            break
        k = doc.index(">", j)
        out.append(doc[i:k + 1])
        out.append(ref)
        i = k + 1
    parts[doc_name] = "".join(out).encode("utf-8")

    tmp = docx.with_suffix(".docx.tmp")
    with zipfile.ZipFile(tmp, "w", zipfile.ZIP_DEFLATED) as z:
        for name in order:
            z.writestr(name, parts[name])
    shutil.move(str(tmp), str(docx))


if __name__ == "__main__":
    if len(sys.argv) < 3:
        raise SystemExit(__doc__.strip())
    patch(Path(sys.argv[1]), sys.argv[2], sys.argv[3] if len(sys.argv) > 3 else "")
