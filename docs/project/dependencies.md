---
title: External dependencies
audience: internal
status: draft
owner: <<name>>
updated: 2026-01-01
verified_at: 2026-01-01
covers: <<code paths of the outside-service clients>>
lang: en
export: pdf
---

# External dependencies

> Services outside our control, and what happens when they go down.

<!--
  The "if it goes down" column is why this file exists. What the system does when an outside
  service fails is a design decision; when it is not written down, no decision was made and
  whatever happens, happens.

  "Returns an error" is not an answer. To whom, what the user sees, whether work is lost,
  whether it is made up for later: those are answers.
-->

| Service | For | Required | If it goes down | Timeout | Recovery |
|---|---|---|---|---|---|
| <<Stripe>> | payments | yes | <<users cannot pay; existing subscriptions are unaffected>> | 10s | <<webhook retries>> |
| <<...>> | <<...>> | <<...>> | <<...>> | <<...>> | <<...>> |

## Services that cost money

<!-- Services billed per use. A sudden spike is a billing surprise. -->

| Service | Unit cost | Monthly estimate | Is there a cap |
|---|---|---|---|
| <<...>> | <<...>> | <<...>> | <<...>> |

## Lock-in

<!-- The cost of leaving a provider: two days or two months. This row decides the bargaining power when a provider raises its price. -->

| Service | Exit difficulty | Alternative | Why we stay |
|---|---|---|---|
| <<...>> | low / medium / high | <<...>> | <<...>> |
