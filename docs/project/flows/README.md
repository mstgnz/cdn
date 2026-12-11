# Flows

Every service the project offers, end to end. A flow starts with a trigger and ends with an
outcome; how many modules it passes through does not matter.

**Every flow carries a diagram**, and the linter fails a flow file without one. Text can
describe a flow but cannot show its branches, and a flow's defect usually hides in one of
them.

Diagrams are written in mermaid: they stay as text inside the markdown, GitHub draws them,
and the diff stays readable when a flow changes. For export,
`scripts/export/render-diagrams.sh` renders each block to SVG and PDF under `assets/`.

To add a flow, start from [_FLOW.md](./_FLOW.md) and add its line to this list in the same
commit.

## List

<<One line per flow: a link to its file, then its trigger and its outcome.>>
