# Continuous integration

CI checks every PR, merges go through a queue, and Dependabot keeps dependencies and images current. This doc covers
what runs and what each piece needs.

## Checks

`.github/workflows/delivery.yml` runs:

- yamllint, actionlint and the Redocly contract lint;
- the API [breaking-change check](api.md#versioning) against `main`;
- golangci-lint;
- [govulncheck](https://go.dev/doc/security/vuln/) against the Go vulnerability database, reporting only vulnerabilities
  in code the server actually calls. It isn't a required check, so a newly published vulnerability doesn't block
  unrelated PRs;
- unit and integration tests, with coverage and test results uploaded to Codecov (`codecov.yml`; needs a `CODECOV_TOKEN`
  secret);
- API codegen drift: re-bundle the contracts, run oapi-codegen, then `git diff`;
- DB codegen drift: run the migrations image's `dev` target (which rewrites the schema dump) and sqlc, then `git diff`;
- image pin drift: `scripts/check-image-pins.sh`;
- Docker builds of the service and migrations images, each with a Trivy scan.

The Trivy scans report their findings to code scanning (the Security tab) rather than failing the build. Uploading the
report is best effort: a private repository needs GitHub Code Security to receive it, and without it the findings aren't
reported.

`required-pr-checks` gathers the results into one status, for branch protection and the merge queue.

## Merge queue

Merges go through a [Mergify](https://mergify.com/) merge queue (`.mergify.yml`). Each PR is tested again against the
latest `main` before it lands, so two PRs that passed on their own can't break `main` together.

- **Dependabot PRs** for a patch or minor update join the queue automatically once green.
- **Everything else** joins with a `@mergifyio queue` comment: major updates, updates without that metadata (such as
  compose image bumps), and all other PRs.
- **Setup.** The queue needs the Mergify GitHub App installed on the repository ([GitHub
  Marketplace](https://github.com/marketplace/mergify)). Without it, `.mergify.yml` does nothing and PRs are merged by
  hand.

## Dependabot fixups

Dependabot covers Go modules (the root and `tools/`), Actions and Docker. It updates `go.sum` in the same PR, so Go
modules need no fixup.

After an image bump, `.github/workflows/dependabot-fixups.yml` updates the copied image tags (next section) and pushes
the result to the PR branch. It pushes with a token stored as the Dependabot secret `DEPENDABOT_PUSH_TOKEN` (Settings →
Secrets and variables → Dependabot): a fine-grained token with **Contents** and **Workflows** read and write on this
repository. It needs Workflows because the copied tags include `.github/workflows/delivery.yml`'s, and GitHub refuses a
push that changes a workflow without it. A push made with the default `GITHUB_TOKEN` wouldn't run CI again. Without the
secret, the workflow skips with a warning; run `scripts/check-image-pins.sh --fix` on the PR branch and push instead.

## Image pins

Container images are pinned in `compose.yaml` and the Dockerfiles, which Dependabot updates. That includes the contract
tooling image `redocly/cli`, a `compose.yaml` service under a `tools` profile that `docker compose up` never starts;
`contracts/lint.sh` and `contracts/build.sh` read its tag from there.

The tags are copied into the integration tests (`test/integration/main_test.go`) and the workflow's `services:`, which
Dependabot can't see. `scripts/check-image-pins.sh` fails CI (`lint-image-pins`) when a copy's tag differs, and `--fix`
updates the copies.
