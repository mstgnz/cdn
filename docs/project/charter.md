---
title: Charter
audience: internal
status: draft
owner: <<name>>
updated: 2026-01-01
lang: en
export: pdf
export_toc: true
---

# Charter

> <<One sentence: what this project does and for whom. Other documents quote it, so write a sentence you could say out loud.>>

<!--
  The top-level definition of the project. Anything that changes weekly goes to the roadmap
  in docs/product/, not here. Every sentence here should still be true in six months.

  The hardest section is §3 Out of scope. If it is hard to fill, the project is not defined
  yet.
-->

## 0. System at a glance

<!--
  For a reader who has never seen the project: who uses it, what the system is, which
  outside services it talks to. One box for the system, one per actor and per outside
  service; detail lives in actors.md, integration.md and dependencies.md. Replace the
  example labels. After editing, run scripts/export/render-diagrams.sh.
-->

```mermaid
flowchart LR
    U["Actor"] -->|"what they do"| S["System name"]
    S -->|"what it calls"| X["Outside service"]
```

<<Two or three sentences a newcomer reads first: what goes in, what comes out, who pays.>>

Main flows: [Flows](./flows/README.md). Modules: [Modules](./modules/README.md).

## 1. Problem

<!--
  The real problem being solved. Whose problem it is, how that person solves it today, and
  why that is not enough. Write the problem, not a product feature.
-->

<<problem>>

## 2. Scope: what the project does

<!--
  One sentence per item. A reader must be able to answer "does it do X" with yes or no.
  "Advanced reporting" is not an item; "a user can download their own data as CSV" is.
-->

- <<capability>>
- <<capability>>

## 3. Out of scope: what the project does not do

<!--
  Never empty. Every item carries a reason: a "we do not do that" without one is a sentence
  nobody can defend six months later. The most valuable items are the ones someone could
  reasonably assume the project does.
-->

| Not done | Why |
|---|---|
| <<...>> | <<...>> |

## 4. Who it is for

| User type | Uses it for | How many |
|---|---|---|
| <<...>> | <<...>> | <<...>> |

Roles and permissions in detail: [Actors and roles](./actors.md).

## 5. Success measures

<!--
  How we know the project works. Give a number: "users are happy" cannot be measured,
  "first reply under 3 seconds" can.
-->

| Measure | Target | Today | Where it is read |
|---|---|---|---|
| <<...>> | <<...>> | <<...>> | <<...>> |

## 6. Constraints

<!--
  What binds the project and cannot be negotiated: legal (data protection law, health data,
  payment regulation), commercial (a provider's price, a contract clause), technical (a
  system has no API, an integration is manual).
-->

| Constraint | Kind | Effect |
|---|---|---|
| <<...>> | legal / commercial / technical | <<...>> |

## 7. Ownership

| | |
|---|---|
| Product owner | <<name>> |
| Technical owner | <<name>> |
| Legal entity | <<company>> |
| Production | <<url, or "not live">> |

## Open

<!-- Charter-level questions not decided yet. Detail in open-questions.md. -->

<<open items, or "none">>
