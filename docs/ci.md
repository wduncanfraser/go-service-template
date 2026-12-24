# Continuous integration

`.github/workflows/delivery.yml` runs:

- yamllint, actionlint and the Redocly contract lint;
- the API [breaking-change check](api.md#versioning) against `main`;
- golangci-lint;
- [govulncheck](https://go.dev/doc/security/vuln/) against the Go vulnerability database, reporting only
  vulnerabilities in code the server actually calls. It isn't a required check, so a newly published vulnerability
  doesn't block unrelated PRs;
- unit and integration tests, with coverage and test results uploaded to Codecov (`codecov.yml`; needs a
  `CODECOV_TOKEN` secret);
- API codegen drift: re-bundle the contracts, run oapi-codegen, then `git diff`;
- DB codegen drift: run the migrations image (schema dump) and sqlc, then `git diff`;
- image pin drift: `scripts/check-image-pins.sh`;
- Docker builds of the service and migrations images, each with a Trivy scan.

`required-pr-checks` aggregates the results for branch protection and Mergify. Dependabot covers Go modules (root and
`tools/`), Actions and Docker; it updates `go.sum` in the same PR, so no extra workflow is needed.

Merges go through a [Mergify](https://mergify.com/) merge queue (`.mergify.yml`): each PR is re-tested against the
latest `main` before it lands. Dependabot PRs that state a patch or minor update queue automatically once green; major
updates, updates without that metadata (such as compose image bumps) and all other PRs are queued with
`@mergifyio queue`. The queue needs the Mergify GitHub App installed on the repository
([GitHub Marketplace](https://github.com/marketplace/mergify)); without it, `.mergify.yml` is inert and PRs merge by
hand.

Container images are pinned in `compose.yaml` and the Dockerfiles, which Dependabot updates (the contract tooling image
`redocly/cli` too, as a `compose.yaml` service under a `tools` profile that `docker compose up` never starts;
`contracts/lint.sh` and `contracts/build.sh` read its tag from there), and copied into the integration tests
(`test/integration/main_test.go`) and the workflow's `services:`, which it can't see. `scripts/check-image-pins.sh`
fails CI (`lint-image-pins`) when a copy's tag differs. On Dependabot PRs, `.github/workflows/dependabot-fixups.yml`
runs it with `--fix` and pushes the result to the PR branch, so CI tests the new image. It pushes with a token stored as
the Dependabot secret `DEPENDABOT_PUSH_TOKEN` (Settings → Secrets and variables → Dependabot; a fine-grained token with
**Contents: read and write** on this repo), because a push made with the default `GITHUB_TOKEN` doesn't re-run CI.
Without the secret the workflow skips with a warning; run `scripts/check-image-pins.sh --fix` on the PR branch and push
instead.
