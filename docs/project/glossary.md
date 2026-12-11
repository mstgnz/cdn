---
title: Glossary
audience: internal
status: draft
owner: <<name>>
updated: 2026-01-01
verified_at: 2026-01-01
covers: <<code where the terms live: the schema, shared types>>
lang: en
export: pdf
---

# Glossary

> One term, one meaning. The domain word, its name in the code, and what it means.

<!--
  This file's value shows when it is missing: the same thing gets three names, two people
  talk for half an hour without noticing they mean different things, and the code holds one
  concept under two names in two tables.

  Rule: once a term is here, the concept is never called anything else, anywhere: code,
  database, panel, contract.

  "Local term" is the word the users or the industry use in their own language (for
  example the Turkish "provizyon"), so a reader can map a conversation to the code.
-->

| Term | Local term | Name in code | Meaning | Where it lives |
|---|---|---|---|---|
| <<Adjudication>> | <<provizyon>> | `adjudication` | <<The insurer's approval of a claim>> | `internal/adjudication/` |
| <<...>> | <<...>> | <<...>> | <<...>> | <<...>> |

## Pairs that get confused

<!-- Terms that look alike and get mixed up. The difference in one sentence. -->

| This | Is not | Difference |
|---|---|---|
| <<...>> | <<...>> | <<...>> |

## Words we do not use

<!-- Terms the industry uses that this project avoids on purpose, and why. Banning a word bans the wrong mental model it brings. -->

| Word | Why not | Use instead |
|---|---|---|
| <<...>> | <<...>> | <<...>> |
