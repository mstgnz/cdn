# Guides

How-to material written for the customer or the end user, not for us.

**Belongs here:** channel and integration setup guides, onboarding walkthroughs,
feature how-tos, troubleshooting pages, anything the product links to from a
help menu.

**Does not belong here:** internal procedure, which is `ops/`. Sales material,
which is `partner/`.

**Rule on language:** these are the documents most likely to need two languages, and with
`legal/` and `partner/` the only place `lang: tr` is allowed (the linter enforces it).
Parallel versions sit side by side as `<name>.tr.md` and `<name>.en.md`. When
one is edited, the other is edited in the same commit or it is marked
`status: superseded`. A half-updated pair is worse than a missing translation.

**Rule on voice:** written to the reader, in the second person, assuming no
knowledge of how the system works internally.

## Contents

<!-- One line per document, added in the same commit that adds the document. -->
- [Deployment Guide](./deployment.md) - how to configure, run and monitor the CDN locally, with Docker Compose and on Kubernetes
- [Upgrade Guide](./migration.md) - what to change when moving an existing installation to a newer release
- [CDN API Documentation](./api.md) - every endpoint, its request, its response and its error shapes
- [Cold Storage Archive](./archive.md) - how uploads are mirrored to S3 and old objects leave local disk without their URLs breaking
- [Troubleshooting Guide](./troubleshooting.md) - common MinIO, upload, image processing and cache problems, and where to look in the logs
- [Testing Guide](./testing.md) - how to run the unit, integration and end-to-end suites
- [MinIO Client (mc) Installation and Usage](./mc.md) - managing the MinIO storage behind the CDN from the command line
- [AWS Glacier File Retrieval Guide](./glacier-usage.md) - the legacy Glacier vault endpoints, not the cold storage archive
- [AWS Glacier CLI Usage Guide](./glacier-cli-usage.md) - driving the legacy Glacier vault API with the AWS CLI
- [Glacier Vault Upload with the AWS CLI](./glacier-with-cli.md) - creating a vault and uploading a large file to it in parts
