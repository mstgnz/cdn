---
title: Integration and data ownership
audience: internal
status: draft
owner: <<name>>
updated: 2026-01-01
verified_at: 2026-01-01
covers: <<code paths where cross-module writes happen>>
lang: en
export: pdf
export_toc: true
---

# Integration and data ownership

> How the modules connect, and who writes which data.

<!--
  This file answers two questions:

  1. When module A needs something from B, which contract does it use?
  2. Who may write a table?

  The second matters more. The most common break between modules is B writing straight
  into A's table: the compiler allows it, no test catches it, and A's invariants die
  quietly.
-->

## Dependency map

<!--
  The arrow points from the caller. The label on the arrow carries the kind and name of the
  contract. There are no two-way arrows: a mutual dependency is drawn as two arrows and
  justified under Cycles. Replace the example modules.
-->

```mermaid
flowchart LR
    A["Module A"] -->|"event: x.created"| B["Module B"]
    B -->|"HTTP: GET /y"| C["Module C"]
```

## Contracts

| Caller | Called | Kind | Contract | If it breaks |
|---|---|---|---|---|
| <<A>> | <<B>> | sync HTTP / event / direct call | <<name and shape>> | <<what happens>> |

## Data ownership

<!-- Every table has one owner. The owner writes; the others only read, or ask through the owner's contract. -->

| Table | Owner | Read by | Written by |
|---|---|---|---|
| <<...>> | <<module>> | <<...>> | owner only |

**Rule:** if a module other than the owner appears under "Written by", the reason is written
right below the table. A cross-write without a reason is a defect, not a design.

## Cycles

<!-- Mutual dependencies and how each is broken (an event, an interface). With none, write "none"; do not delete the section. -->

<<cycles, or "none">>

## Flows run together

<!-- Flows that several modules run together. Each has its own file under flows/; here only who runs them. -->

| Flow | Modules involved | Started by |
|---|---|---|
| <<...>> | <<...>> | <<...>> |
