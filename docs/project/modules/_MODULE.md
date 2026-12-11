---
title: <<Module name>>
audience: internal
status: draft
owner: <<name>>
updated: 2026-01-01
verified_at: 2026-01-01
covers: <<this module's code: file and directory paths, space-separated>>
lang: en
export: pdf
export_toc: true
---

# <<Module name>>

> <<One sentence: what this module is responsible for.>>

<!--
  `updated` is when this file was edited; `verified_at` is when it was last read against the
  code and confirmed true. The linter uses the second: if the code in `covers` changed after
  that date, the file is reported stale.

  The two sections that matter most are §2 Boundary and §5 Invariants. Without the others
  the module can still be understood; without these two it cannot be defended.

  Invariant IDs carry this file's slug in capitals: M-BILLING-01 in modules/billing.md.
-->

## 1. Responsibility

<<What it does. Three to five items, one sentence each.>>

## 2. Boundary: what it is not responsible for

<!--
  What this module deliberately does NOT do and leaves to another module. Every item names
  the module that does it. Never empty: a module without a written boundary slowly starts
  doing its neighbour's work, and by the time anyone notices it cannot be pulled apart.
-->

| Does not | Who does |
|---|---|
| <<...>> | <<module>> |

## 3. Data it owns

| Table | What it holds | Does anyone else write it |
|---|---|---|
| <<...>> | <<...>> | no |

## 4. Contract it offers

<!-- What a caller uses: an HTTP endpoint, an event, an interface method. The signature, not the body. -->

| What | Kind | Used by |
|---|---|---|
| <<...>> | HTTP / event / interface | <<...>> |

## 5. Invariants

<!--
  Rules this module never breaks. Each has an ID, a reason, a place in the code (file plus
  symbol, never file:line) and the test that fails when it breaks. The reason is the most
  valuable column: an invariant was written because it hurt someone once.
-->

| ID | Rule | Why it exists | Enforced in | Test |
|---|---|---|---|---|
| M-<<MODULE>>-01 | <<...>> | <<...>> | <<file plus symbol>> | <<test>> |

Rules that bind more than one module live in the [rule sets](../rules/README.md).

## 6. State machine

<!--
  If the module holds a record with a state, list the allowed transitions; otherwise delete
  this section. A table beats a diagram here because a missing row stands out: every
  transition out of every state needs its row.
-->

| From | To | Triggered by | Who may | Reversible |
|---|---|---|---|---|
| <<...>> | <<...>> | <<...>> | <<...>> | <<...>> |

Every transition not listed is refused. Where the code refuses it: <<file plus symbol>>.

## 7. Flows

<!-- The flows this module takes part in: one line per flow, a link to its file. No narrative. -->

- <<link to a flow file in ../flows/>>

## 8. Known limits

<!--
  What does not work today, is missing, or is temporary. A module whose known limits are not
  written down gives every newcomer the same surprise.
-->

<<known limits, or "none">>

## Open

<!-- Undecided questions about this module; owner and date in ../open-questions.md. -->

<<open items, or "none">>
