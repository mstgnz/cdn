---
title: Actors and roles
audience: internal
status: draft
owner: <<name>>
updated: 2026-01-01
verified_at: 2026-01-01
covers: <<code paths where role checks happen>>
lang: en
export: pdf
---

# Actors and roles

> Who interacts with the system, and who may do what.

<!--
  Two different things, never mixed:

  - ACTOR: a party that interacts with the system. It may not be human (a cron job, a
    webhook, a payment provider). These are the lanes in the flow diagrams.
  - ROLE: a carrier of permissions, with an enum value in the code.

  The row most often skipped in the permission matrix is what a role can do to the role
  ABOVE it. Can an admin suspend the owner, reset the owner's password? If that row is
  empty, privilege escalation is open.
-->

## Actors

| Actor | Human | Comes from | Does |
|---|---|---|---|
| <<Customer>> | yes | <<channel>> | <<...>> |
| <<Payment provider>> | no | webhook | <<...>> |
| <<Scheduler>> | no | cron | <<...>> |

## Roles

| Role | Value in code | Assigned by | How many may hold it |
|---|---|---|---|
| <<Owner>> | `owner` | <<...>> | <<...>> |
| <<Admin>> | `admin` | <<...>> | <<...>> |

## Permission matrix

<!-- Row: an action. Column: a role. Cell: yes / no / conditional (write the condition). -->

| Action | Owner | Admin | Member | Guest |
|---|---|---|---|---|
| <<...>> | yes | yes | no | no |

### Targeting the role above

<!-- For every destructive action: can this role do it to the role above it? The answer must be no, with a place in the code. -->

| Action | Can an admin target the owner | Where the code refuses it |
|---|---|---|
| <<Password reset>> | no | <<file plus symbol>> |
