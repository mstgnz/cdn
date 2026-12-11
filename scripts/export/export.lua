-- export.lua - pandoc filter for exported documents.
--
-- A relative link to another markdown file is useful in the repository and dead
-- in a PDF. This filter turns those into plain text, so the reader sees the
-- document's name rather than a link that does nothing.
--
-- External links (http, https, mailto) are left alone: they still work when the
-- PDF is opened.
--
-- Anchors within the same document (#section) are left alone: pandoc resolves
-- them into internal PDF links.

local function is_internal_doc(target)
  if target == nil or target == "" then return false end
  if target:match("^https?://") then return false end
  if target:match("^mailto:") then return false end
  if target:match("^#") then return false end
  return target:match("%.md$") ~= nil or target:match("%.md#") ~= nil
end

function Link(el)
  if is_internal_doc(el.target) then
    -- Keep the words, drop the dead target. The italics mark it as a pointer
    -- to another document rather than an ordinary phrase.
    local content = el.content
    table.insert(content, 1, pandoc.Str("["))
    table.insert(content, pandoc.Str("]"))
    return pandoc.Emph(content)
  end
  return el
end

-- pandoc cannot render mermaid, so a mermaid block would export as its own
-- source code: a page of `graph TD` where a diagram should be. render-diagrams.sh
-- writes an SVG per block into assets/, numbered in the order they appear; this
-- swaps each block for its render.
--
-- When the render is missing the block is left as code rather than silently
-- dropped, so the gap is visible in the output instead of only in a warning
-- nobody read.
local mermaid_index = 0

function CodeBlock(el)
  if not el.classes:includes("mermaid") then return nil end

  local docbase = os.getenv("DOCSTD_DOC_BASE")
  local docdir = os.getenv("DOCSTD_DOC_DIR")
  if docbase == nil or docdir == nil then return nil end

  mermaid_index = mermaid_index + 1
  -- LaTeX reads PDF natively and needs librsvg for SVG; Word and browsers read
  -- SVG. Pick per output format rather than making anyone install librsvg.
  local ext = (FORMAT == "latex" or FORMAT == "pdf") and "pdf" or "svg"
  local path = string.format("%s/assets/%s-%02d.%s", docdir, docbase, mermaid_index, ext)

  local probe = io.open(path, "r")
  if probe == nil then
    io.stderr:write("  no render for mermaid block " .. mermaid_index ..
                    "; expected " .. path .. "\n")
    return nil
  end
  probe:close()

  return pandoc.Para({ pandoc.Image({ pandoc.Str("") }, path) })
end

-- An image with a remote source cannot be fetched during an offline export.
-- Fail loudly rather than producing a PDF with a hole in it.
function Image(el)
  if el.src:match("^https?://") then
    error("remote image in an exported document: " .. el.src ..
          "\n  Commit the file next to the document and reference it relatively.")
  end
  return el
end

-- The document's title lives in the front matter AND as the H1 at the top of
-- the body, because a markdown file read on GitHub needs a visible heading.
-- Exported, that produces the title twice: once on the cover, once as the
-- first section. Drop the duplicate and promote everything under it, so the
-- table of contents lists real sections rather than one section containing
-- the whole document.
function Pandoc(doc)
  local blocks = doc.blocks
  local title = pandoc.utils.stringify(doc.meta.title or "")

  if #blocks > 0 and blocks[1].t == "Header" and blocks[1].level == 1 then
    local heading = pandoc.utils.stringify(blocks[1].content)
    if title == "" or heading == title then
      table.remove(blocks, 1)
      for _, b in ipairs(blocks) do
        if b.t == "Header" and b.level > 1 then
          b.level = b.level - 1
        end
      end
    end
  end

  doc.blocks = blocks
  return doc
end
