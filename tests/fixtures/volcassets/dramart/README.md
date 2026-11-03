# Dramart read-only contract fixtures

Task 0 baseline material only. These files do not implement a product feature,
configure a channel, or authorize any upstream write operation.

## Real read-only observations

Using the authorized local AK/SK, two requests were made with Python's standard
library to `https://dramart.volcengine-api.com/?Action=<Action>&Version=2026-01-12`.
Both used `POST /`, body `{"PageSize":1}`, Service `dramart`, Region `cn-beijing`,
and the `content-type;host;x-content-sha256;x-date` signed-header set.

| Action | HTTP | ResponseMetadata | Result |
| --- | --- | --- | --- |
| `ArkListAssetGroups` | 200 | Action/version/service/region matched the request | `Items` length 1; page number 1; page size 1 |
| `ArkListAssets` | 200 | Action/version/service/region matched the request | `Items` length 1; page number 1; page size 1 |

Only these two read actions were established by the real probe. No Create,
Update, or Delete action was called, and no support for those actions is inferred.

`observed-readonly-responses.json` retains status, safe response metadata,
response shape, and pagination counts. Original request IDs are represented only
by SHA-256 hashes. Resource IDs, project/group names, asset names, URLs, raw
response bodies, credentials, and Authorization headers are not included.

## Deterministic signing fixture

`signing-requests.json` contains two fixed official-SDK-style requests. Its AK/SK
are deliberately fake. For each case it records the root path `/`, exact Action
and Version query, body and body hash, signed headers, canonical headers,
canonical request, string-to-sign, credential scope, expected signature, and a
complete fake Authorization value. `x-date` is fixed at `20260102T030405Z`.

To verify a case, hash the exact UTF-8 body, reconstruct the canonical request
and string-to-sign, derive `kDate -> kRegion -> kService -> kSigning` with
HMAC-SHA256, and compare the resulting hexadecimal signature. JSON formatting
outside the explicit `body` string is not part of the signed payload.

## Protocol profiles

`profiles.json` separates the existing Ark contract from the observed Dramart
contract; neither profile is a global constant for the other.

| Profile | Host | Service | Region | Version | Read-only list Actions |
| --- | --- | --- | --- | --- | --- |
| `ark` | `open.volcengineapi.com` | `ark` | `cn-beijing` | `2024-01-01` | `ListAssetGroups`, `ListAssets` |
| `dramart` | `dramart.volcengine-api.com` | `dramart` | `cn-beijing` | `2026-01-12` | `ArkListAssetGroups`, `ArkListAssets` |

Ark was not re-probed in Task 0. Both profiles use the same HMAC-SHA256 request
shape documented above, with their own host/service/version/action values.
