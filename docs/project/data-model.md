---
title: Data model
audience: internal
status: draft
owner: <<name>>
updated: 2026-01-01
verified_at: 2026-01-01
covers: struct.sql lookup.sql
lang: en
export: pdf
export_toc: true
---

# Data model

> Why the database is the way it is. `struct.sql` says what it is; this file holds what
> cannot be read from there.

<!--
  This file does NOT repeat the schema. A column list written by hand is wrong within two
  days; struct.sql is generated and always right.

  Only what pg_dump cannot carry goes here: the reason. Why a partial unique index exists,
  why a foreign key is RESTRICT and not CASCADE, what a trigger protects. When these
  sentences are lost, constraints look arbitrary and the next person removes them.
-->

## 1. Source files

| File | What | How it is produced |
|---|---|---|
| `struct.sql` | The whole structure: tables, types, indexes, constraints, foreign keys, triggers, functions, views. No rows. | `scripts/schema-dump.sh` |
| `lookup.sql` | Only the rows of the definition tables: what `status_id = 3` means. | the same script |
| `migrations/` | Schema changes, one dated file each, at the repository root. After one is applied the snapshot is regenerated. | written by hand |

**Neither snapshot is edited by hand.** The next dump silently erases what you wrote. A
schema change is written as a file under `migrations/`, applied, and the script is re-run in
the same commit.

Which tables go into `lookup.sql` is listed in `scripts/lookup-tables.txt`, **by hand**.
Never by a name pattern: a pattern that matches one table too many commits real customer
rows, and git does not forget.

## 2. Entity map

<!--
  The main entities and how they relate. Do not draw every table: a twenty-box diagram
  answers no question. Draw the six to eight entities a reader must hold in mind. Replace
  the example entities.
-->

```mermaid
erDiagram
    CUSTOMER ||--o{ APPOINTMENT : "books"
    APPOINTMENT }o--|| APPOINTMENT_STATUS : "has status"
```

## 3. Definition tables

<!--
  For every table in lookup.sql: what an id stands for, and whether a value is hard-coded
  in the code. The last column matters: if an id is a constant in the code, deleting that
  row breaks the code and the database will not say so.
-->

| Table | Defines | Value hard-coded in the code |
|---|---|---|
| <<table>> | <<...>> | <<none / which value, which file>> |

## 4. Constraints with a reason

<!--
  Everything that looks arbitrary. Do not leave it empty: "no constraint needs a reason" is
  information too, but it is rarely true.
-->

| Object | Kind | Why it exists |
|---|---|---|
| <<appointments_external_id_uniq>> | partial unique index | <<the provider webhook delivers at least once; this index is the only guard against a double row, not read-then-write>> |
| <<...>> | foreign key / trigger / check constraint | <<...>> |

## 5. Ownership

Which module writes which table lives in [integration](./integration.md), in one place.

## 6. Known debt

<!--
  What we know is wrong today and have not fixed yet: a missing index, a wrong type, an
  unnormalised column, an unused table. Unwritten debt is a surprise every newcomer finds
  again.
-->

| What | Why it is a problem | Cost to fix |
|---|---|---|
| <<...>> | <<...>> | <<...>> |
