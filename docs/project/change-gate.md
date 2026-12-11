---
title: Change gate
audience: internal
status: active
owner: mesut
updated: 2026-12-11
lang: en
export: pdf
export_toc: true
---

# Change gate

> The questions answered before anything is added to the project. If one cannot be
> answered, the work does not start: the question is asked.

<!--
  The working part of the handbook. The other files say what the project is; this one says
  how that knowledge is used. Every question here was skipped once somewhere and cost dearly
  later.
-->

## How to use it

Before a new feature, a new module, a flow change, a bug fix or a rule exception, go through
the four sections in order: §1 and §2 before the work starts, §3 while it is designed, §4
before it is committed. The output can be a two-sentence note; what matters is that nothing
is skipped.

Only a change with no behaviour change skips the gate: a typo, a comment, formatting, copy
text. **A bug fix always passes it**, however small: a fix changes behaviour, and the
behaviour it changes may be one a rule depends on.

---

## 1. Scope

- [ ] Which item of [charter](./charter.md) §2 Scope does this work fall under?
- [ ] If none: is the scope growing, or is the work out of scope?
- [ ] Does it break an item of charter §3 Out of scope? If so, is that item's reason still
      valid, or has it changed?
- [ ] If the scope grows, is the charter updated in the same commit?

**Scope growth is not a defect. Unrecorded scope growth is.** When the document that says
what the project is and what the project does drift apart, it is the project, not the
document, that can no longer be defended.

## 2. Rules, invariants and flows

- [ ] Which [rule sets](./rules/README.md) does it touch? Name the rule IDs.
- [ ] Which invariants of the [modules](./modules/README.md) it touches are affected? Name
      the IDs.
- [ ] Which [flows](./flows/README.md) does it change or pass through? For each one: is a
      flow invariant (§6) affected, does the idempotency guard (§5) still hold, and which
      entries of "If this flow changes" (§7) must change with it?
- [ ] If a rule or an invariant breaks: must it really break, or is the design wrong?
- [ ] If it must break, was the reason it exists read? An invariant was written because it
      hurt someone once.
- [ ] If an exception is granted, is it recorded in the rule set's §4 and in
      [open questions](./open-questions.md)?
- [ ] Does every new rule or invariant come with the test that fails when it breaks?

## 3. Boundaries

- [ ] Which module does it go into? Does it belong to that module's responsibility?
- [ ] Does it write to a table another module owns? ([data ownership](./integration.md))
- [ ] Does it create a new dependency between modules? If so, is the
      [integration](./integration.md) map updated?
- [ ] Does a new outside service come in? Is it added to
      [external dependencies](./dependencies.md) with "if it goes down" filled in?
- [ ] Does it add a field to a shared type? If so, which endpoints return that type, and
      were all of them counted, public ones included?

### If the schema changes

- [ ] Is the migration a dated file under `migrations/` at the repository root?
- [ ] After it ran, was `scripts/schema-dump.sh` run? `struct.sql` and `lookup.sql` are
      regenerated in the same commit.
- [ ] If a new definition table arrived, is it in `scripts/lookup-tables.txt`, and were its
      rows read? A listed table's rows enter the repository for good.
- [ ] If a new constraint, index or trigger looks arbitrary, is its reason in
      [data model](./data-model.md) §4?
- [ ] Is it irreversible: dropping a column, narrowing a type, transforming existing rows?
      Then do not proceed alone; see below.

## 4. Documentation debt

These items are part of the work, not of the next cleanup round.

- [ ] Is the changed flow's [flow file](./flows/README.md) updated, diagram included?
- [ ] Was the diagram re-rendered? (`scripts/export/render-diagrams.sh`)
- [ ] Did a new term come in? Is it in the [glossary](./glossary.md)?
- [ ] Did a new role or permission come in? Is the [actors](./actors.md) matrix updated?
- [ ] Every file whose `covers` paths this change touched: read against the code, then
      `updated` and `verified_at` renewed. Does `covers` still name the right code paths?
- [ ] Does a new module, flow or rule set have `covers` filled? Left empty, the staleness
      report never runs for that file.
- [ ] If the schema changed, is the [data model](./data-model.md) `verified_at` renewed?
- [ ] If an architectural decision was made, is it recorded under `docs/architecture/` with
      its rejected alternatives?
- [ ] Which OTHER files still describe the old behaviour? Search all of `docs/` for the old
      wording, not only the files you touched.
- [ ] Is `make docs-check` clean? It runs here, at the end of the change, never on commit.

---

## When to stop and ask

The work does not proceed alone if any of these hold:

- It breaks an out-of-scope item.
- It breaks an invariant, a rule-set rule or a flow invariant, and no way around it was
  found.
- Two modules claim ownership and it is unclear which one owns it.
- The data model change is irreversible: dropping a column, narrowing a type, a migration
  that transforms existing rows.
- It touches a legal or commercial constraint.
- It creates a new lock-in to an outside provider.
- A project rule it relies on conflicts with a global engineering rule: the global rule
  holds until the owner decides.
