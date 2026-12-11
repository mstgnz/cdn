---
title: <<Flow name>>
audience: internal
status: draft
owner: <<name>>
updated: 2026-01-01
verified_at: 2026-01-01
covers: <<the code that runs this flow: endpoints, workers, money functions>>
lang: en
export: pdf
export_toc: true
---

# <<Flow name>>

> <<One sentence: when it starts and what it ends with.>>

<!-- Flow invariant IDs carry this file's slug in capitals: F-CHECKOUT-01 in flows/checkout.md. -->

## 1. Summary

| | |
|---|---|
| Trigger | <<user action / webhook / schedule / another flow>> |
| Started by | <<an actor from ../actors.md>> |
| Modules involved | <<from ../modules/README.md>> |
| Successful outcome | <<what has changed in the system>> |
| Typical duration | <<...>> |

## 2. Diagram

<!--
  Rules:
  - The happy path and the failure paths in the SAME diagram. A failure path drawn
    separately is a failure path not drawn.
  - With more than one module, use lanes (subgraph) so it shows who does what.
  - A step not built yet carries its state in its label: "(DESIGN)". A box without one reads
    as a working component.
  - After a change, re-render: scripts/export/render-diagrams.sh
  - The linter fails a flow file with no mermaid diagram.
-->

```mermaid
flowchart TD
    A["Trigger"] --> B{"Decision"}
    B -- "no" --> C["Other outcome"]
    B -- "yes" --> D["Main path"]
    D --> E["Outcome"]
```

## 3. Steps

<!-- Numbered. Every step names the module it runs in. -->

| # | Step | Module | Note |
|---|---|---|---|
| 1 | <<...>> | <<...>> | <<...>> |

## 4. Failure paths

<!--
  For every step: what can break, what the system does at that moment, what the user sees,
  whether work is lost. "Returns an error" is not an answer.
-->

| Where | What breaks | What the system does | What the user sees | Is work lost |
|---|---|---|---|---|
| <<step>> | <<...>> | <<...>> | <<...>> | <<...>> |

## 5. Idempotency

<!-- What happens when the flow is triggered twice. Webhooks, retries and double clicks are real. -->

| | |
|---|---|
| If it runs twice | <<the second run does nothing / the side effect repeats>> |
| Guarded by | <<unique index / state check / lock>> |
| Enforced in | <<file plus symbol>> |
| Test | <<test file plus test name>> |

## 6. Invariants

<!-- Rules this flow never breaks. Module-level ones live in the module file; these are the flow's own. -->

| ID | Rule | Why it exists | Test |
|---|---|---|---|
| F-<<FLOW>>-01 | <<...>> | <<...>> | <<...>> |

## 7. If this flow changes

<!-- The flows, modules and outside services that move with this one: where else to look before changing it. -->

| Affected | Why |
|---|---|
| <<flow / module / outside service>> | <<...>> |

## Open

<!-- What is undecided in this flow, or not built yet. -->

<<open items, or "none">>
