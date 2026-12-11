# Project handbook

What this project is, what it is not, what it covers and the rules it runs by. The place for
anyone who wants to understand the project without reading the code, and for everyone
before they add anything to it.

**This directory is live.** Every change to the code updates its counterpart here in the same
commit. A stale handbook is more dangerous than a missing one, because it reads as true.

Written in English, like the rest of `docs/`. Only a document whose reader is an outside
party in another language may be written in that language, and only under `guides/`,
`legal/` or `partner/` (`lang: tr`).

New here? Read the [charter](./charter.md) §0 System at a glance first, then the flows.

---

## Before you change anything

[Change gate](./change-gate.md). A new feature, a new module, a flow change or a bug fix goes
through this checklist. If an item cannot be answered, the work does not start: the question
is asked.

## Contents

**What the project is**
- [Charter](./charter.md): purpose, system at a glance, problem, scope and out of scope, success measures
- [Glossary](./glossary.md): one term, one meaning; the domain word mapped to the name in the code
- [Actors and roles](./actors.md): who is who, who may do what

**Structure**
- [Data model](./data-model.md): why the schema is the way it is, definition tables, constraints with a reason
- [Modules](./modules/README.md): business units, their boundaries and invariants
- [Flows](./flows/README.md): every service end to end, with its diagram
- [Rule sets](./rules/README.md): rules above the modules that must not break
- [Integration](./integration.md): contracts between modules and data ownership
- [External dependencies](./dependencies.md): outside services and what happens when they go down

**Decisions**
- [Open questions](./open-questions.md): parked decisions, so silence does not become one
- [Change gate](./change-gate.md): whether a change stays in scope and keeps the rules

The reasons behind architectural decisions live in `docs/architecture/`, not here. The
handbook says WHAT the project is; the architecture records say WHY it is that way.
