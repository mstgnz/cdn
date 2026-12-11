# Documentation

Everything in this project that is prose rather than code. **This file is an index and
nothing else**: every line points at a category index. No fact lives on this page.

Kept to the standard version in `.docs-standard`, in English. Run `make docs-check` at the
end of any change.

---

## Audience

This repository is public, so every document in it is public. Nothing confidential, and
nothing about one particular deployment, goes into `docs/`.

## Contents

**Start here**
- [Project handbook](./project/README.md) - what this project is, what it is not, its modules, flows and rules. The one directory every change updates

**The rest**
- [Guides](./guides/README.md) - how to run, upgrade, call and troubleshoot the CDN

New documents start from [_TEMPLATE.md](./_TEMPLATE.md). Inside `project/`, start
from the template of the thing you are adding: `modules/_MODULE.md`,
`flows/_FLOW.md`, `rules/_RULESET.md`.

Before adding anything to this project, read
[the change gate](./project/change-gate.md).

## Still at the repository root, on purpose

- `README.md` - the repository front page.
- `CHANGELOG.md` - the release history, where release tooling and readers expect it.
- `CONTRIBUTING.md` - the contribution guide, where GitHub shows it.
- `k8s/README.md` - sits beside the Kubernetes manifests it describes.
- `test/README.md` - sits beside the test suites it describes.
- `public/scalar.yaml` - the OpenAPI reference, served by the API from that path at runtime.
- `scripts/check-docs.sh` - the linter behind `make docs-check`, and
  [the exporter](../scripts/export/README.md) that turns a document into PDF or DOCX.
