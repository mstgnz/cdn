---
title: <<Rule set name>>
audience: internal
status: draft
owner: <<name>>
updated: 2026-01-01
verified_at: 2026-01-01
covers: <<code paths where these rules are enforced, space-separated>>
lang: en
export: pdf
export_toc: true
---

# <<Rule set name>>

> <<One sentence: what this set binds, and why it must live in one place.>>

<!--
  Rule IDs carry this file's slug in capitals: R-BILLING-01 in rules/billing.md. A bare
  number collides with every other rule set the moment two are cited together.
-->

## 1. Scope

<<Which modules, flows and endpoints these rules bind.>>

| Binds | Where it applies |
|---|---|
| <<module / flow>> | <<...>> |

## 2. Rules

<!--
  Every rule has these parts, all required:

  - ID: so code, flows and the change gate can cite it.
  - Rule: imperative, one sentence. "Is done", not "should be done".
  - Why it exists: without it the rule looks arbitrary and the next person removes it.
  - Enforced in: a real place in the code, as a file plus a symbol
    (internal/billing/charge.go ChargeOnce). Never file:line, which moves with every edit.
  - Test: the test that fails when the rule breaks. A rule with no test is a wish.
-->

### R-<<SET>>-01 <<short name>>

| | |
|---|---|
| Rule | <<one imperative sentence>> |
| Why it exists | <<the reason; if an incident caused it, its date>> |
| Enforced in | <<file plus symbol>> |
| Test | <<test file plus test name>> |
| If broken | <<money lost / data leak / legal risk / inconsistent state>> |
| Exception | <<none / under this condition, recorded in §4>> |

### R-<<SET>>-02 <<short name>>

<<...>>

## 3. Checks

<!--
  How we know these rules still hold. In an active rule set every rule has a test, or a row
  in open-questions.md that says when it gets one: "none" fails the linter. A rule nobody
  checks dies quietly.
-->

| Rule | How it is checked |
|---|---|
| R-<<SET>>-01 | <<test file plus test name, or the open-questions row>> |

## 4. Exceptions granted

<!--
  Who got an exception to which rule, when, why, and whether it is temporary. With none,
  write "none"; do not delete the section.
-->

| Rule | Exception | Approved by | Date | Temporary |
|---|---|---|---|---|
| <<...>> | <<...>> | <<...>> | <<...>> | <<...>> |
