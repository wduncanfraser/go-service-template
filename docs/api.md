# API

The contract-first workflow, how requests are checked and errors reported, and how the API is versioned. The
client-facing behaviors are summarized in the [README](../README.md#api-at-a-glance).

## Contract and code generation

Generated code is committed, and CI fails if it drifts.

- **API.** Edit `contracts/todo/`, then run `make contracts-build` followed by `make generate-api`. Never edit
  `api/openapi/todo.yaml` or `internal/gen/api/`.

oapi-codegen generates a strict server interface and its types into `internal/gen/api/` from the bundled spec, which is
also embedded for request validation and served by Swagger UI at `/swagger`.

## Request validation and errors

- **Schema violations return 400; business-rule violations return 422.** Requests are validated against the OpenAPI
  spec before any handler runs, so anything the schema states is a 400: a missing required field, a wrong type, a
  name that's empty or over 255 characters, an empty description. Without this, a missing field such as `completed`
  would silently decode to its zero value. A rule the schema can't express, such as uniqueness or a date relative to
  now, belongs in the service and returns 422 with `errors`. The template has none yet: the services check its field
  rules again, for callers that bypass HTTP.
- **`errors` lists what's wrong, one item per error.** Each item has a machine-readable `code` and a human-readable
  `detail`, and names its source: `pointer` (an RFC 6901 JSON Pointer into the request body; `""` is the whole body),
  `parameter` or `header`. The `ErrorItem` schema in the contract lists the codes. A 400's `detail` is `The request
  doesn't match the API specification` and its items have a fixed `detail` per code, in the service's own words: the
  validator's message, which quotes the schema, is logged, never returned. A 422's items carry the rule's own message,
  such as `Must have at most 255 characters.` from the service.

## Versioning

The API is versioned by path: `/api/v1` is the published version. Within a version, changes must be backward compatible:

- **Allowed:** new endpoints, new optional request fields and parameters, new response fields, and new enum values.
  Clients must ignore response fields they don't know and tolerate enum values they don't know.
- **Breaking:** removing or renaming anything, making a request field or parameter required, tightening a constraint (a
  shorter `maxLength`, a narrower pattern), changing a type, or removing an enum value.

CI enforces this. The `api-breaking-changes` job compares each PR's bundled contract (`api/openapi/todo.yaml`) with
`main` using [oasdiff](https://github.com/oasdiff/oasdiff), and fails on a breaking change; possible breaks it isn't
sure of are reported as warnings. To run the same check locally:

```bash
git show origin/main:api/openapi/todo.yaml > /tmp/base.yaml
docker run --rm -v /tmp:/base -v "$PWD":/spec -w /spec tufin/oasdiff \
  breaking /base/base.yaml api/openapi/todo.yaml --fail-on ERR
```

A breaking change ships as a new path version (`/api/v2`), served alongside `v1`. Mark the operations it replaces
`deprecated: true` in the contract, and have their responses carry the `Deprecation`
([RFC 9745](https://www.rfc-editor.org/rfc/rfc9745)) and `Sunset` ([RFC 8594](https://www.rfc-editor.org/rfc/rfc8594))
headers, so clients see the date `v1` goes away. Remove `v1` only after that date. That removal is the one intended
break: it's coordinated with the API's clients, and merged by a repository admin overriding the check. The template
ships no `v2` and no deprecation headers; these are the steps to follow when one is needed.

`info.version` in the contract is its semantic version: bump the minor version for an additive change and the patch
version for a documentation-only one, in the same PR.
