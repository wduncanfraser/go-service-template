# API

The API is defined first, as an OpenAPI contract, and the code follows from it. This doc covers how to change the
contract, how requests are checked, how errors are reported, and how to change the API without breaking its clients. The
status codes are listed in the [README](../README.md#api-at-a-glance).

## Changing the contract

1. Edit the source in `contracts/todo/`. It's a multi-file spec, with paths, schemas and parameters in separate files.
2. Run `make contracts-build` to bundle it into `api/openapi/todo.yaml`. The bundle is committed; never edit it by hand.
3. Run `make generate-api`. oapi-codegen generates a strict server interface and its types into `internal/gen/api/`;
   never edit those either. CI fails if generated code drifts.
4. Implement any new operation in its feature's handler, and bump `info.version` (see [Versioning](#versioning)).

The bundle is embedded in the binary for request checks. To browse the API, open it in any OpenAPI viewer.

## Request checks

Every request to `/api/v1` is checked against the bundled spec before any handler runs (kin-openapi, through
`oapi-codegen/nethttp-middleware`). Anything the contract states is enforced without code, and a request that breaks it
is a 400. Without this check, a missing field such as `completed` would silently decode to its zero value. Members the
contract doesn't define are accepted.

Rules the contract can't express, such as uniqueness or a date relative to now, belong in the service and return a 422.
The template has none yet. The services check the contract's field rules again, for callers that bypass HTTP.

## Requests and responses

- **Ids.** A path id must be a hyphenated UUID, in either case. The braced, URN and unhyphenated forms are refused, so
  each resource has one URL. A malformed id gets the same 404 as an unknown one.
- **Paging.** `pageSize` defaults to 20, and `page` to 1. Rows are ordered by creation time, then by id, so rows created
  together keep one order. A page past the last is empty.
- **Unset fields.** An optional field that isn't set, such as `description`, is left out of responses.
- **Unknown paths and methods.** An unknown path is a 404. A method the path doesn't define is a 405, with an `Allow`
  header listing the ones it does. Without a session, both are 401s first.

## Errors

Every error is an RFC 9457 Problem Details body (`application/problem+json`) with these members:

- `type`: a URL naming the kind of error, under `https://example.com/errors/`;
- `title`: the status text;
- `status`: the HTTP status;
- `detail`: a human-readable explanation;
- `instance`: `urn:request:<request id>`, the same id as the `X-Request-Id` header;
- `errors`: on a 400 or 422, what's wrong, one item per error.

Each item in `errors` has a machine-readable `code`, a human-readable `detail`, and the source of the error: `pointer`
(an RFC 6901 JSON Pointer into the request body, where `""` is the whole body), `parameter` or `header`. The `ErrorItem`
schema in the contract lists the codes.

A 400's `detail` is always `The request doesn't match the API specification`. Its items have a fixed `detail` per code,
in the service's own words. The validator's own message, which quotes the schema, is logged, never returned. A 422's
items carry the rule's own message, such as `Must have at most 255 characters.`

```json
{"type": "https://example.com/errors/bad-request", "title": "Bad Request", "status": 400,
 "detail": "The request doesn't match the API specification", "instance": "urn:request:…",
 "errors": [{"pointer": "/name", "code": "INVALID_SIZE", "detail": "Does not meet the length constraint."}]}
```

Anything unexpected is a 500, including a database lock wait that times out. The cause is logged, never returned.

## Versioning

The API is versioned by path, and `/api/v1` is the published version. Within a version, every change must be backward
compatible:

- **Allowed:** new endpoints, new optional request fields and parameters, new response fields, and new enum values.
  Clients must ignore response fields they don't know, and tolerate enum values they don't know.
- **Breaking:** removing or renaming anything, making a request field or parameter required, tightening a constraint (a
  shorter `maxLength`, a narrower pattern), changing a type, or removing an enum value.

CI enforces this. The `api-breaking-changes` job compares each PR's bundled contract (`api/openapi/todo.yaml`) with
`main` using [oasdiff](https://github.com/oasdiff/oasdiff), and fails on a breaking change. Changes it isn't sure about
are reported as warnings. To run the same check locally:

```bash
git show origin/main:api/openapi/todo.yaml > /tmp/base.yaml
docker run --rm -v /tmp:/base -v "$PWD":/spec -w /spec tufin/oasdiff \
  breaking /base/base.yaml api/openapi/todo.yaml --fail-on ERR
```

`info.version` in the contract is its semantic version. Bump it in the same PR as the change: the minor version for an
additive change, the patch version for a documentation-only one.

To ship a breaking change:

1. Add it as a new path version (`/api/v2`), served alongside `v1`.
2. Mark the operations it replaces `deprecated: true` in the contract.
3. Have their responses carry the `Deprecation` ([RFC 9745](https://www.rfc-editor.org/rfc/rfc9745)) and `Sunset` ([RFC
   8594](https://www.rfc-editor.org/rfc/rfc8594)) headers, so clients see the date `v1` goes away.
4. After that date, remove `v1`. This is the one intended break. Coordinate it with the API's clients, and have a
   repository admin merge it over the failing check.

The template ships no `v2` and no deprecation headers; these are the steps for when one is needed.
