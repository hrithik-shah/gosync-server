# gosync Sync Protocol — v1 (Phase 3)

This document and [`openapi.yaml`](./openapi.yaml) together are the contract.
`openapi.yaml` defines request and response shapes. This document defines the
behavior that a schema can't express. "MUST", "SHOULD" and "MAY" are used as in RFC 2119.

## 1. Model

```
Library ── root Directory ──┬── Directory ── …
                            └── File ── version DAG (heads ⊆ versions)
```

- **Library**: the unit of sync. It owns one root directory, one event sequence (`seq`) and one Merkle root. Registration gives each user one library; users can make more and share them (§16).
- **Directory / File**: identity rows with a mutable placement (`parent_id`, `name`). Deleting one sets `deleted_at` (a tombstone).
- **Version**: immutable file content (`size`, `content_hash`, `mtime`) plus `parent_version_ids`. Versions form a DAG per file. Placement is never versioned. `content_hash` is the SHA-256 of the file's bytes, which are uploaded before the version is created (§10).
- **IDs**: UUIDs. Clients MUST generate the IDs of directories, files, versions and devices they create, which makes retries safe (§6).
- **Names**: NFC-normalized UTF-8, 1–255 bytes, no `/` or NUL, not `.` or `..`. The server compares names byte for byte, so names are case-sensitive.
  - Clients on case-insensitive filesystems (default macOS/iOS) MUST handle two server names that differ only by case, e.g. by presenting one of them under a suffixed local name.
  - Clients MUST convert local names to NFC before sending them. macOS APIs may return NFD.
- **Uniqueness**: within one directory, at most one live item (file or directory) may have a given name.

## 2. Version DAG

### 2.1 Head rule

Every new version applies, atomically:

```
heads := (heads − parent_version_ids) ∪ {new_version_id}
```

| Situation | Request | Result |
|---|---|---|
| Normal edit | `parents = [h]`, `h` is the only head | Fast-forward. 1 head. |
| Concurrent edit | `parents = [p]`, `p` is no longer a head | Fork. `p` gets a second child; the file now has 2 heads and `conflict = true`. |
| Concurrent edit, both clients from the same base | Both send `parents = [h]` | The first fast-forwards; the second forks. |
| Merge | `parents = [h1, h2, …]`, all current heads | One version with several parents. Back to 1 head. |
| Partial merge | `parents` = some of the heads | Only those heads are replaced; the file may still be in conflict. |
| Restore old content | `parents = current heads`, `content_hash` = the old version's hash | A new version. History is never rewritten, except by squashing (§13.5). |

The server **never rejects a version because its base is stale**. A stale base produces a fork instead. The server never merges content; clients and the web UI do.

### 2.2 Validation

- `parent_version_ids` MUST be non-empty, at most 32 entries, unique, and all MUST belong to the same file. Otherwise the server returns `400 invalid_parent`.
- A parent that is not a head is allowed (that is how a fork happens). The server doesn't check that `parents` is minimal: if one parent is an ancestor of another, it is accepted as given.
- New versions on a deleted file return `409 file_deleted`. Restore the file first.

### 2.3 Client conflict handling (recommended)

When a file has more than one head, a client SHOULD keep the head it authored (or the newest by `created_at`) at the original path, and show the other heads as `name (conflict from <device name> <yyyy-mm-dd>).ext`. To resolve the conflict, it uploads a version whose parents are all the heads.

## 3. Events

### 3.1 Guarantees

- Each successful mutation writes its event(s) **in the same transaction** as the change.
- `seq` is per library, starts at 1, increases by exactly 1 per event, and is assigned in commit order. If a client has seen seq N, it has seen every event ≤ N.
- One request may produce several events (a PATCH that renames and moves produces `*_renamed` then `*_moved`). The response's `seq` is the highest one.
- `device_id` is the device that made the change (from `X-Device-ID`). It is `null` for server-originated events.

### 3.2 Applying events (client)

Clients apply events in `seq` order and MUST make applying an event idempotent: applying it to a state that already reflects it is a no-op. The cursor is persisted after applying each page.

| Event | Client action |
|---|---|
| `dir_created` / `file_created` | Create the item if it's missing. |
| `*_renamed` / `*_moved` | Set the item's `name` / `parent_id` to the event's new value. |
| `dir_deleted` | Remove the directory **and its subtree** locally. Descendants get no events of their own. |
| `file_deleted` | Remove the file. |
| `dir_restored` | Recreate the directory, then fetch its subtree with `POST /sync/tree` starting at `dir_id`. |
| `file_restored` | Recreate the file with the given `heads`. |
| `version_created` | Add `version`; set the file's heads to `heads`. If `squashed_version_id` is set, drop that version from the history you show (§13.5). |
| `dir_tagged` / `file_tagged` | Add `tags` to the item's tags, after the ones it has (§19). A client that doesn't show tags MAY skip these. |
| `dir_untagged` / `file_untagged` | Remove `tags` from the item's tags. |
| Unknown type | Skip it and advance the cursor. A client that cares SHOULD schedule a Merkle sync. |

- **Own events:** a client MAY skip events whose `device_id` is its own, since it already applied the change locally, but it MUST still advance its cursor past them.
- **Unknown target:** if an event refers to an item the client doesn't have (for example a rename of a file it never received), the client SHOULD fetch the item with `GET` or mark its parent directory for a Merkle sync. It MUST NOT stop.

### 3.3 The cursor

The cursor is the highest `seq` the client has applied **from the event stream**. Only three things may change it:

| Source | New cursor |
|---|---|
| Applying a page from `GET /sync/events` | `seq` of the last event applied |
| A plan that returns `up_to_date` | `plan.head_seq` |
| Finishing a Merkle walk (§4.3) | the cursor reached by the replay after `S0` |

A client MUST NOT set its cursor from any other number. In particular:

- **Not from its own write's response.** A write returns the `seq` of the event it produced, but events between the client's cursor and that `seq` may come from other devices. For example: the cursor is 100, the client renames a file, and the response says `seq: 105`. Events 101–104 may be another device's changes. Jumping to 105 skips them permanently: the next `GET /sync/events?after=105` never returns them, and because the cursor looks current, the plan keeps choosing `events` mode and never triggers a Merkle walk.
- **Not from `head_seq`** in a watch message, an `EventPage` or a `/sync/tree` response. Those report where the server is, not what the client has applied.

The client's own events arrive in the stream like everyone else's. It skips applying them by `device_id` (§3.2) and moves its cursor past them as usual. A client MAY keep the `seq` from a write response for other uses, such as the item's `updated_seq` for a later `If-Match`.

### 3.4 Retention

The server keeps the most recent N events or D days of events per library (server config). `Library.min_retained_seq` is the oldest seq still stored. A cursor `c` can be served by the events endpoint only if `c ≥ min_retained_seq − 1`. Otherwise `GET /sync/events` returns `410 cursor_expired`.

## 4. Sync loop

```
loop:
  1. PUSH  – send queued local changes (creates, versions, renames, moves, deletes)
  2. PLAN  – POST /sync/plan {cursor_seq, root_hash}
  3. PULL  – by plan.mode (below)
  4. ACK   – PUT /devices/{id}/sync-state {library_id, acked_seq, root_hash}
  5. WAIT  – GET /sync/watch until head_seq > cursor (or a local change happens)
```

Push comes before pull so that local edits produce forks against the server's state, not silent overwrites. A content push is never rejected for being stale (§2.1). A rename, move or delete MAY carry `If-Match`; on `412`, the client pulls and then decides again.

### 4.1 Plan decision (server)

The server checks these in order:

| # | Condition | `mode` |
|---|---|---|
| 1 | `root_hash` == server root hash | `up_to_date`: client sets cursor := `head_seq` |
| 2 | `cursor_seq == head_seq` (the client claims to be current, but its hash differs) | `merkle` |
| 3 | `cursor_seq > head_seq` (the server was restored from a backup, or the client mixed up libraries) | `merkle` |
| 4 | `cursor_seq < min_retained_seq − 1` | `merkle` |
| 5 | `head_seq − cursor_seq > K` (`event_replay_threshold`) | `merkle` |
| 6 | otherwise | `events` |

A fresh client sends `cursor_seq = 0` and `root_hash = empty_directory_hash`. A client that gets a `mode` it doesn't know does a Merkle walk, which is always correct.

Row 2 is a safety net. A client whose cursor equals `head_seq` has, by definition, applied every event, so a hash mismatch means its local state has drifted: it broke §3.3, it has a bug in applying events, or its local store is corrupt. Replaying events can't fix that, so the server sends it to a Merkle walk. Row 2 catches the drift only once the client has caught up to `head_seq`, so it doesn't replace §3.3.

### 4.2 Events mode

```
after := cursor
repeat:
  page := GET /sync/events?after=<after>&limit=…
  apply page.events (§3.2); after := last seq; persist cursor
until !page.has_more
```

If any page returns `410`, switch to Merkle mode.

### 4.3 Merkle mode

```
S0 := plan.head_seq
queue := [library.root_directory_id]
while queue not empty:
  nodes := POST /sync/tree {directories: up to 100 from queue (+ entries_cursor)}
  for node in nodes:
    if node.hash == local_hash(node.id): continue
    for entry in node.entries:
      local := lookup_by_id(entry.id)              # by ID, not by path
      if local missing or local.hash != entry.hash or local placement differs:
        upsert(entry, parent = node.id)            # a move shows up as a parent change
        if entry.type == directory and local.hash != entry.hash: queue.push(entry.id)
    delete local children of node.id whose ids are not in the server's entries
      (unless a later page of this node, or a move found elsewhere in the walk, accounts for them)
    if node.next_entries_cursor: queue.push(node.id with cursor)
then run events mode with after := S0
```

- Match items **by ID**, so a moved subtree is reparented rather than deleted and re-created.
- Delay local deletes until the walk finishes: an item missing from its old directory may show up under a new parent later in the walk.
- Writes can land on the server during the walk, so `/sync/tree` responses may reflect seqs later than `S0`. Replaying events after `S0` brings the client to a consistent state, because applying events is idempotent (§3.2).
- After the walk, the client's root hash SHOULD equal the server's. If it doesn't, the client logs a diagnostic and runs the walk again. Persistent mismatch is a client bug that the test vectors (§5.3) should catch.

### 4.4 Watch

`GET /sync/watch` is Server-Sent Events. It sends `event: head` with `{"head_seq": n}` on connect and whenever `head_seq` advances, coalesced. Ping comments are sent every 25 s. At each ping the server checks the caller can still read the library, and ends the stream if not (§16.3). Clients reconnect with backoff (1 s → 60 s, with jitter). The stream is only a notification; the data always comes from `/sync/events`. With several server instances, a stream hears writes made on any of them (§14.2).

## 5. Merkle hashes (`gosync-merkle-v1`)

`H` = SHA-256. Hashes are sent as 64 lowercase hex characters, and as 32 raw bytes inside hash inputs.

### 5.1 Encoding

```
uuid16(x)  = the 16 bytes of the UUID in RFC 4122 network byte order
u16be/u32be = big-endian unsigned integers

file_hash(file) =
  H( "F" ‖ u32be(n) ‖ for each head, sorted ascending by uuid16(version_id):
                         uuid16(version_id) ‖ content_hash[32] )

dir_hash(dir) =
  H( "D" ‖ u32be(n) ‖ for each LIVE child, sorted ascending by uuid16(child_id):
                         kind[1] ‖ uuid16(child_id) ‖ u16be(len(name)) ‖ name ‖ child_hash[32] )

  kind = "F" (0x46) for files, "D" (0x44) for directories
  name = NFC UTF-8 bytes
```

- An item's own name is **not** part of its hash. It is part of its parent's entry, so a rename changes the parent's hash and every ancestor's.
- Tombstoned children are excluded.
- The library root has no name. Its `dir_hash` is the library's `root_hash`.
- Empty directory: `H("D" ‖ 00 00 00 00)` = `093f931703155bc6bf1c13039ffdb49856410b2b359c93cab8e52059073ecef9`.
- Not hashed: `mtime`, `size`, timestamps, tags, device IDs. Two clients that agree on structure, names and heads agree on the hash.

### 5.2 Server maintenance

The server stores `merkle_hash` on every file and directory row. After each mutation it recomputes the affected item and every ancestor up to the root, inside the same transaction, under the library's sequence lock. A move recomputes both the old and the new ancestor chains.

### 5.3 Test vectors

[`testdata/merkle_vectors.json`](./testdata/merkle_vectors.json) contains file and directory cases, including a two-head file and a non-ASCII name. Entries in the vectors are deliberately unsorted. Every implementation (Go server, Swift client, web UI) MUST pass them in its test suite.

## 6. Retries and idempotency

| Request | Safe to retry? | How |
|---|---|---|
| Create directory / file / version / device | Yes | Same ID + same body → `200` with the original result. Same ID + different body → `409 id_conflict`. |
| PATCH rename/move | Yes | Setting the same name or parent again is a no-op. With `If-Match`, a retry after a lost success returns `412`. The client compares `details.current` with what it wanted and treats a match as success. |
| DELETE | Yes | Deleting a tombstone returns `200` with the original `seq`. |
| Upload content (`PUT /blobs/{hash}`) | Yes | Content the library already has returns `200` without reading the body. |
| Restore | Yes | Restoring a live item returns `200` with no new event. Restoring a directory brings back the part of its subtree that the same delete removed; if an ancestor's delete took it, the ancestor stays deleted, so restore it elsewhere or restore the ancestor. |

Clients retry on network errors, `429` and `5xx`, using exponential backoff with jitter. They do not retry other `4xx` responses.

## 7. Errors

Body: `{"error": "<message>", "code": "<code>", "details": {…}, "request_id": "<id>"}`.

- Clients branch on `code`, never on `error`, which is for people and may change.
- Every response carries an `X-Request-ID` header, and error bodies repeat it as `request_id`. A client MAY send its own `X-Request-ID` (1–64 characters from `A–Z a–z 0–9 . _ -`); anything else is replaced with a generated ID. Include it in bug reports: it is on every server log line for that request.
- 5xx bodies never include the underlying cause; it is only logged.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `invalid_request` | Malformed body or parameter. When one field is at fault, `details: {field, rule}`, where `field` is the JSON path (e.g. `version.size`) and `rule` the failed check (e.g. `required`, `uuid`, `type`) |
| 400 | `invalid_name` | Name rule violation (§1) |
| 400 | `invalid_tag` | Tag rule violation, or too many tags (§19). `details: {field, rule}`, `field` being `add` or `remove` |
| 400 | `invalid_parent` | A version parent doesn't belong to the file |
| 400 | `invalid_target` | Operation not allowed on this item (e.g. moving or tagging the root) |
| 400 | `missing_device_id` | Mutation without `X-Device-ID` |
| 400 | `content_mismatch` | Uploaded bytes don't hash to the URL's hash, or their length differs from `Content-Length`. Nothing was stored. `details: {actual_hash, actual_size}` |
| 401 | `unauthorized` | `details.reason`: `token_expired` (refresh, then retry; for a download link, get a new link), `invalid_token` or `missing_token` (log in again), `invalid_credentials` (login: wrong email or password, never says which), or for a sign-in code (§18.6), `invalid_code` (wrong code; `details.attempts_left`) or `invalid_challenge` (sign in again). Has a `WWW-Authenticate: Bearer` header |
| 403 | `forbidden` | The caller's library role is too low (e.g. a reader attempting a write), or an `/admin` route without being an admin (§18.2) |
| 403 | `account_disabled` | An admin disabled the account (§18.2). Any authenticated request but logout, and login and refresh. Sign out and tell the user |
| 403 | `registration_closed` | Signing up without an invitation on a server where only admins add people (§18.4) |
| 403 | `email_link_required` | Signing up without an invitation on a server with email: start with `POST /auth/signup` (§18.5) |
| 403 | `email_unverified` | Signing in before the account's address is confirmed; a link to confirm it was just emailed (§18.5) |
| 403 | `wrong_password` | A change to the caller's account that asks for their password got the wrong one (§18.6) |
| 403 | `device_revoked` / `device_not_owned` | Bad `X-Device-ID` |
| 403 | `quota_exceeded` | The upload would take the library, or the account it counts against, past its quota (§10.5, §18.3). `details: {scope, quota_bytes, used_bytes}`, `scope` being `library` or `owner` |
| 404 | `not_found` | Also returned for items in libraries the caller can't access, and for unknown routes |
| 404 | `invalid_invitation` | No invitation has this token, or it expired, was used or was withdrawn (§18.4) |
| 404 | `invalid_link` | No emailed link has this token, or it expired or was used (§18.5) |
| 405 | `method_not_allowed` | Known route, wrong method. Has an `Allow` header |
| 409 | `name_conflict` | `details: {existing_type, existing_id}` |
| 409 | `email_taken` | Registration, or an admin creating or changing an account, with an email already in use |
| 409 | `id_conflict` | Client ID reused with a different body |
| 409 | `cycle` | Moving a directory into its own subtree |
| 409 | `parent_deleted` | Target parent is a tombstone |
| 409 | `file_deleted` | New version, rename, move or tag change on a deleted file. Restore it first |
| 409 | `directory_deleted` | Rename, move or tag change on a deleted directory. Restore it first |
| 409 | `content_missing` | The version's content isn't uploaded to this library (§10.1). `details.missing` lists the hashes. Upload them, then retry |
| 409 | `file_conflict` | `GET /files/{id}/content` on a file with several heads. `details.heads` lists their version IDs; download each by version |
| 409 | `last_owner` | The change would leave a library without an owner (§16.2) |
| 409 | `last_library` | Deleting the only library the caller owns (§16.1) |
| 409 | `already_member` | Sharing with an account that is already a member. `details.user_id` names it |
| 409 | `last_admin` | The change would leave the server without an active admin (§18.2) |
| 409 | `own_account` | An admin disabling or deleting their own account (§18.2) |
| 409 | `email_disabled` | The request needs email, which this server doesn't send (§18.5) |
| 409 | `two_factor_required` | Turning sign-in codes off where the server asks every account for them (§18.6) |
| 410 | `cursor_expired` | Events after the cursor were pruned |
| 411 | `length_required` | Upload without a `Content-Length` |
| 412 | `precondition_failed` | `If-Match` mismatch; `details.current` = current resource |
| 413 | `payload_too_large` | Body exceeds the limit: 1 MiB for JSON, `max_file_size` for uploads. `details.limit_bytes` |
| 416 | `range_not_satisfiable` | No requested byte range overlaps the content. Has `Content-Range: bytes */<size>` |
| 429 | `rate_limited` | Has a `Retry-After` header (seconds). Login and registration are limited per client IP, and refresh separately (§8); adding library members per user (§16.2); sign-in codes per account, with `details.scope` = `email` (§18.6) |
| 500 | `internal_error` | Server bug or outage; safe to retry idempotent requests (§6) |
| 503 | `unavailable` | The server couldn't send an email the request needed; nothing changed. Retry later (§18.5) |

## 8. Limits (defaults, exposed at `GET /meta/protocol`)

| Limit | Default |
|---|---|
| Events per page | 500 (max 1000) |
| Directories per `/sync/tree` call | 100 |
| Entries per tree node page | 5000 |
| `event_replay_threshold` (K) | 5000 |
| Event retention | 10 000 events or 30 days per library, whichever keeps more |
| Version parents | 32 |
| JSON request body | 1 MiB |
| Content per upload (`max_file_size`) | 10 GiB (`MAX_FILE_SIZE`) |
| Chunks (`chunk_min_size` / `chunk_avg_size` / `chunk_max_size`) | 256 KiB / 1 MiB / 4 MiB, fixed by `gosync-fastcdc-v1` (§13.1) |
| Chunks per version | `size / chunk_min_size + 1`; the JSON body limit for creating a file or version grows to fit (§13.2) |
| Versions of one file from one device (`min_version_interval_ms`) | One per 2 seconds (`MIN_VERSION_INTERVAL`, §13.6) |
| Oldest version that can be squashed (`max_squash_window_seconds`) | 24 hours (`MAX_SQUASH_WINDOW`, §13.5) |
| Hashes per `POST /blobs/missing` (`max_missing_batch`) | 1000 |
| One tag (`max_tag_bytes`) | 64 bytes (§19) |
| Tags on one library, directory or file, and in one change (`max_tags`) | 32 |
| Library quota | Unlimited (`LIBRARY_QUOTA`); each library reports its own as `quota_bytes` |
| Account quota | Unlimited (`USER_QUOTA`), unless an admin sets another for the account (§18.3) |
| Uploaded content no version uses | Collected after 24 hours (`BLOB_GC_GRACE`) |
| Upload or download making no progress | Cut off after 60 seconds |
| Login, register, sign-in codes, invitation lookups and emailed links per client IP | burst of 10, then 10 per minute (§11.3), shared by all server instances (§14.3) |
| Emails anyone can have sent to an address (sign-up links) | 3, then one every 10 minutes; past it, nothing is sent and the answer is the same (§18.5) |
| Emails sent to an account once its password is right (sign-in codes, links to confirm an address) | 10, then one a minute (§18.6) |
| Refreshes per client IP | burst of 60, then 60 per minute: separate from login's, since browsers refresh on every page load |
| Download links | Valid for 10 minutes (`DOWNLOAD_LINK_TTL`) |
| Signing up (`open_registration`) | Only with an invitation (`OPEN_REGISTRATION=false`, §18.4) |
| Invitation links | Valid for 7 days (`INVITATION_TTL`) |
| Sign-up links and links that confirm an address | Valid for 24 hours |
| Sign-in codes | 6 digits, valid for 10 minutes, 5 tries (§18.6) |
| Email (`email`) | Off (`SMTP_HOST`, §18.5); sign-in codes for everyone (`two_factor_required`) off (`REQUIRE_TWO_FACTOR`) |

## 9. Compatibility

- `/api/v1` changes are additive only: new optional request fields, new response fields, new event types and new error codes.
- Clients MUST ignore unknown response fields and unknown event types (§3.2).
- Fields whose set of values can grow (`Event.type`, `SyncPlanResponse.mode`) are open enums in the contract: the known values, or any other string. Clients generated from it then still decode responses holding a value added later. Error `code` is a plain string for the same reason.
- A change to the hash encoding is a new `merkle_scheme`, advertised in `/meta/protocol`. It never changes `v1` silently.
- **Phase 2 made one deliberate break**, before any client shipped: a version can only be created once its content is uploaded (§10), so a Phase 1 client that sends metadata alone now gets `409 content_missing`. `content_hash` must now be the real SHA-256 of the bytes. Versions created before Phase 2 keep working for sync but have no content to download.

## 10. Content

Phase 2 stores file content. A version's bytes are kept as content-addressed **blobs**, keyed by SHA-256. Each version has a list of chunks. A version uploaded whole has exactly one chunk, the whole file, whose hash is the version's `content_hash`; Phase 4 clients split files into chunks (§13). Downloads work the same either way.

### 10.1 Uploading a version

1. Compute the file's SHA-256 and size.
2. `POST /blobs/missing {"hashes": [h, …]}` returns the hashes this library still needs. Clients uploading many files SHOULD batch them here, up to `max_missing_batch`.
3. For each missing hash, `PUT /blobs/{h}` with the bytes and a `Content-Length`. The server hashes the stream and keeps nothing unless both the hash and the length match.
4. Create the file or version as in Phase 1, with `content_hash = h` and `size` = the content's size. Without the content the server answers `409 content_missing` (`details.missing`); a size that differs from the content's answers `400 invalid_request` (`details: {field: size, rule: content_size}`).

Empty files are no exception: upload zero bytes under `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`, the SHA-256 of nothing.

Uploads produce no events. Other clients learn about content through the `version_created` or `file_created` event of the version that uses it.

If step 4 doesn't happen within the grace period (§10.4), the upload is collected and step 4 answers `409 content_missing`; upload again.

### 10.2 Deduplication and privacy

The server stores each distinct content once, however many libraries upload it. Access is still **per library**: a library has a hash only after one of its writers uploaded those bytes to it.

- `POST /blobs/missing` reports by library, so it never reveals what other libraries hold.
- A version may only use content its own library has. Knowing a hash never grants its bytes.
- Re-uploading content another library already has transfers the bytes again; the server checks them and keeps a single copy. Re-uploading content the same library has is skipped (`200` without reading the body).

### 10.3 Downloading

- `GET /files/{id}/versions/{v}/content` serves one version.
- `GET /files/{id}/content` serves the file's head. A file in conflict answers `409 file_conflict` with `details.heads`.
- Content of deleted files stays downloadable until it is purged (not before Phase 6).
- **Headers:** `Content-Type: application/octet-stream` always (the server never guesses a type), `Content-Disposition: attachment` with the file name, `ETag: "<content_hash>"`, `Accept-Ranges: bytes`.
- **Ranges** (RFC 9110): `Range: bytes=a-b`, `bytes=a-` and `bytes=-n`, also several at once (answered as `multipart/byteranges`). A range past the end answers `416 range_not_satisfiable`.
- **Resuming:** send `Range: bytes=<received>-` with `If-Range: "<content_hash>"`. Version content never changes, so this only matters for `/files/{id}/content`, whose head may move between requests. If it did, the server sends the whole new content with `200` instead of a mismatched range.
- **Caching:** `If-None-Match: "<content_hash>"` answers `304` when unchanged.
- **Download links**, for browsers, which can't add an `Authorization` header to a download:
  - `POST /files/{id}/versions/{v}/download-link` returns `{url, expires_at}`. Readers may create links.
  - `GET <url>` (`/api/v1/downloads/<token>`) needs no `Authorization` header, and answers exactly like the version download above, ranges included. Browsers download it straight to disk at any size.
  - A link grants one user a read of one version until `expires_at` (`DOWNLOAD_LINK_TTL`, default 10 minutes), and only while that user can still read the library. A download already running when the link expires finishes; resuming it later needs a new link.
  - The URL is a credential: responses carry `Cache-Control: private, no-store` and `Referrer-Policy: no-referrer`, and the server's logs redact the token. Its signing key is derived from the server's JWT secret, so a link can never pass as an access token, or the reverse.

### 10.4 Garbage collection

- **Unused uploads:** content that no version in its library uses is removed from that library once it has gone unused for the grace period (24 hours by default). Re-uploading it, even when the server skips the body, restarts the period.
- **Used content** is kept while any version uses it. Phase 2 never deletes versions, so in practice that is forever; snapshots and purging in Phase 6 change this.
- **Stored bytes** are deleted once no library has the content and no version uses it.

### 10.5 Quotas

A library's `bytes_used` is the total size of the distinct content it holds: each hash counts once per library, however many versions use it. Uploads not yet collected count too. An upload that would take `bytes_used` past `quota_bytes` (when that is non-zero) answers `403 quota_exceeded` and stores nothing. So does one that would take the library's owner past their account's quota (§18.3).

## 11. Browser clients

### 11.1 Sessions

Native clients keep their refresh token themselves. A browser page can't store one safely, because any script injected into the page could read it. So browsers log in with `"refresh_in_cookie": true`:

- The server sets the refresh token in the `gosync_refresh` cookie and leaves it out of the response body. The cookie is `HttpOnly` (page scripts can't read it), `SameSite=Strict` (no other site's requests carry it), scoped to `Path=/api/v1/auth`, and `Secure` unless the server runs with `COOKIE_SECURE=false`.
- The access token stays in page memory only. To get a new one, including after a reload, the page calls `POST /auth/refresh` with `{}`: the cookie's token is rotated, and the new one is set in the cookie.
- `POST /auth/logout` with `{}` revokes the cookie's token and clears the cookie.
- Refresh tokens are single-use, and presenting one that was already rotated logs the user out everywhere (see `POST /auth/refresh`). Tabs share the cookie, so a page MUST NOT run two refreshes at once: the web client serializes them across tabs with the Web Locks API.
- Login CSRF: JSON bodies must be sent as `application/json`, which a browser sends cross-site only after a CORS preflight that this API never grants. So another site can't submit a login form here.

### 11.2 Same origin

The web client is served from the same origin as the API: its web server forwards `/api/` to the sync server. So the API needs no CORS, and the session cookie is first-party.

### 11.3 Client addresses behind a proxy

Per-client limits (§8) and logs use the client's IP address. Behind a reverse proxy, every connection comes from the proxy, so the server believes `X-Forwarded-For` from the proxies listed in `TRUSTED_PROXIES` (IPs, CIDR ranges or hostnames, which are re-resolved every 30 seconds). It walks the header from the right, past trusted proxies, and takes the first other address, since anything left of that was written by the client. From any other peer, the header is ignored.

## 12. Stars

A star is one user's bookmark on a file or directory. `PUT …/directories/{id}/star` or `PUT …/files/{id}/star` adds one, `DELETE` on the same path removes it, and `GET /stars` lists them, newest first.

- Stars belong to the user, not the library. Starring emits no event and changes no Merkle hash, so stars aren't part of sync (§4) and other members never see them. They need no `X-Device-ID`, and readers can star too.
- Clients fetch stars with `GET /stars`, optionally `?library_id=`, and refresh them when they choose. Each star carries the item and its `path`, the directories from the root down to its parent, for showing where it is.
- Adding a star twice, or removing one that isn't there, succeeds (`204`).
- A star follows its item through renames and moves. A deleted item's star is kept but left out of `GET /stars`, and comes back if the item is restored.
- Only stars in libraries the user is still a member of are listed.

## 13. Chunking

Phase 4 clients split files into chunks with content-defined chunking, so a small edit uploads and downloads a chunk or two instead of the whole file, and identical chunks are stored once. The server never chunks: it stores what clients upload and checks each chunk's hash.

### 13.1 `gosync-fastcdc-v1`

FastCDC with normalized chunking over a 32-bit gear hash. Every client MUST cut files exactly like this, or its chunks won't match anyone else's. `/meta/protocol` names the scheme as `chunk_scheme`.

- **Sizes:** `MIN = 256 KiB`, `AVG = 1 MiB`, `MAX = 4 MiB`. Every chunk except a file's last is between `MIN` and `MAX` bytes. An empty file has no chunks.
- **Gear table:** `gear[i]` = the first 4 bytes, big-endian, of `SHA-256("gosync-cdc-v1" || byte(i))`, for `i` in 0..255.
- **Masks:** `MASK_S = 0xfffffc00` (22 high bits) and `MASK_L = 0xffffc000` (18 high bits).
- **Cut:** given the bytes from the current chunk's start, at least `MAX` of them unless the file ends sooner:

```
cut(data):
  n = len(data)
  if n <= MIN: return n
  if n > MAX: n = MAX
  normal = min(n, AVG)
  h = 0                                   # uint32; all arithmetic mod 2^32
  for i in MIN ..< normal:
    h = (h << 1) + gear[data[i]]
    if h & MASK_S == 0: return i + 1
  for i in normal ..< n:
    h = (h << 1) + gear[data[i]]
    if h & MASK_L == 0: return i + 1
  return n
```

The first `MIN` bytes of a chunk are never hashed, and the hash restarts at zero for every chunk. Chunks average about 1.25 MiB.

### 13.2 Uploading and downloading

**Uploading** a version:
1. Chunk the file and hash each chunk with SHA-256; hash the whole file too, for `content_hash`.
2. `POST /blobs/missing` with the chunk hashes, in batches of up to `max_missing_batch`.
3. Upload each missing chunk with `PUT /blobs/{hash}` (§10.1). Clients SHOULD upload several at once: 4 to 8 in parallel suits most links. Each chunk is checked as it arrives, so an interrupted upload resumes by asking for the missing chunks again.
4. Create the file or version with `chunks: [{hash, size}, …]` in file order.

The server checks, under the library lock:
- **Every chunk is uploaded to this library,** with the size it was uploaded with. Missing ones answer `409 content_missing` with all of them, in order, in `details.missing`. A size that differs answers `400 invalid_request` (`details: {field: "chunks[i].size", rule: content_size}`).
- **The sizes add up to `size`** (`rule: chunk_sizes`), and there are at most `size / MIN + 1` of them (`rule: chunk_count`).
- **A single chunk is the whole file,** so its hash must be `content_hash` (`rule: chunk_hash`).

It does **not** read the chunks back to check that together they hash to `content_hash`: that is checked afterwards (§13.4). Leaving `chunks` out still works, and means one chunk, the whole file, uploaded under `content_hash`; empty files always leave it out. Version identity, `content_hash`, ETags and Merkle hashes are the same whichever way a version was uploaded.

**Downloading:** `GET …/versions/{v}/chunks` returns the version's chunk list (`{hash, size, offset}`, in file order), and `GET /blobs/{hash}` returns one chunk, to anyone who can read the library and only if the library holds that content. A client keeps the chunks of the versions it has and fetches only the rest. Downloading the whole version (§10.3) still works for every version.

### 13.3 Test vectors

`api/testdata/cdc_vectors.json` holds inputs, described by a small generator, with the chunks they must produce: edge cases around `MIN`, uniform input that is cut at `MAX`, 12 MiB of random bytes, and the same bytes after a one-byte change and after a 100-byte insertion, each of which changes only one chunk. It also holds the gear table's digest. Every chunker MUST reproduce them exactly.

### 13.4 Checking content

The server trusts a new version's `content_hash` when it's created, and checks it afterwards:
- **Clients check every download** against `content_hash` (or a chunk against its hash), which also catches storage damage.
- **A background job** reads each new version's chunks in order, hashes them, and records whether they match `content_hash`. It reads at most `CONTENT_VERIFY_RATE` bytes a second (default 64 MiB). A mismatch is logged as an error. Versions uploaded as one chunk need no check: the upload itself checked the hash.

### 13.5 Squashing

Apps that save often would otherwise fill a file's history with versions seconds apart. Clients cut that down twice:
- **They gather edits.** A client uploads once a file has stopped changing for a few seconds, and while it keeps changing, at most every few seconds.
- **They squash.** When a device uploads a new version of a file whose current version is one it made itself less than its squash window ago (default 5 minutes, a client option; 0 turns it off), it sends `squash: true`. Each squash restarts the window, so a file edited steadily for an hour ends with one version for that hour.

The server squashes only if all of these hold, and otherwise creates the version normally:
- the request names exactly one parent, and it is a current head;
- the same device created that parent, and it isn't a merge (more than one parent);
- the parent is younger than `max_squash_window_seconds` (`MAX_SQUASH_WINDOW`, default 24 hours), so a misbehaving client can't erase older history.

**What squashing does:** the new version is created as usual, but takes the squashed version's parents as its own. The squashed version leaves the history (`GET /versions` omits it) and loses its chunk list, so content only it used is collected (§10.4). Its row stays, with `squashed_into` naming the version that replaced it: other devices may hold its ID as their base, so it must keep resolving.
- **Responses:** `squashed_version_id` is set on the create response and on the `version_created` event. `GET …/versions/{v}` still answers for a squashed version; downloading it answers `410 version_squashed` with `details.squashed_into`.
- **Parents never name a squashed version.** A new version whose parents include one is stored with that version's parents in its place. So an offline edit made on top of a version that was squashed meanwhile still forks, as it should, and shows up as a conflict with the version that replaced it.
- Squashing is the one exception to history never being rewritten (§2.1).

### 13.6 Version rate

A device may not create versions of one file more often than `min_version_interval_ms` (`MIN_VERSION_INTERVAL`, default 2 seconds; 0 turns the limit off). A version sooner than that answers `429 rate_limited` with `Retry-After` and `details.reason: version_rate`. Clients that gather edits (§13.5) never hit it; it keeps a runaway client from flooding the event log. Creating a file is never refused, but its first version counts: a version of the file from the same device right after creating it waits too. Retrying a version with the same ID (§6) doesn't count.

## 14. Running several server instances

Server instances keep no state of their own between requests, so any number can run behind a load balancer, and any instance can serve any request, including the next request of the same client. Content storage scales separately: it is a pool of buckets that can grow without the servers or the stored data changing (§14.5).

### 14.1 Coordination

All coordination goes through Postgres, never through instance memory:
- **Writes to a library** lock its row (`SELECT … FOR UPDATE`) for the whole transaction, on whichever instance they run. That gives gap-free event numbers (§3.1), one writer at a time for the Merkle hashes, and the version rules (§13.5–13.6) a consistent view. Writes to different libraries run in parallel.
- **Reads** that must agree with themselves, such as a sync plan's `head_seq` and `root_hash`, come from one statement, so one snapshot.
- **Uploads** stream their bytes without any lock, then take the library lock only to record the content and its quota.
- **Download links** are signed with `JWT_SECRET`, so every instance must have the same one.

### 14.2 Live updates

A write queues a Postgres notification (`pg_notify`) inside its transaction, so it is delivered only once the write commits. Each instance holds one connection that listens for them and wakes its own watch streams (§4.4). If that connection drops, the instance reconnects and then announces the current head of every library it has watchers for, so no watcher misses a write made meanwhile.

### 14.3 Rate limits

Rate-limit buckets live in an unlogged Postgres table, updated in one atomic statement per request, so spreading attempts over instances doesn't multiply the limit. A database crash empties the table, which only refills everyone's buckets. The version-rate rule (§13.6) is checked under the library lock, so it is shared too.

### 14.4 Background jobs

Every instance runs the event pruner, garbage collector and content checker. They are safe to run on all of them at once:
- **Pruning and collecting** a library take its lock with `SKIP LOCKED`: a library that a writer or another instance holds is skipped until the next round, so writers never queue behind them.
- **Stored copies** are deleted by a statement only one instance can win, and the object only after that commits.
- **Content checks** (§13.4) claim versions with a lease (`FOR UPDATE SKIP LOCKED`), so each is checked once, and a claim abandoned by a crashed instance expires.

### 14.5 Storage buckets

With S3 storage, `S3_BUCKET` may name several buckets. New content is spread over them by rendezvous hashing on its hash, and each stored copy's key records its bucket (`store/<bucket>/…`), so adding a bucket only directs part of the new writes to it: nothing moves. A bucket listed in `S3_READONLY_BUCKETS` takes no new content but is still read from and cleaned up, which drains it as content is replaced. Keys from before buckets were pooled are rewritten at startup to name the first bucket in `S3_BUCKET`, so when going from one bucket to several, list the existing one first.

Local storage is one directory: several instances can share it only on one host (or a shared filesystem). Use S3 to spread instances over machines.

## 15. Push notifications

An iPhone app is suspended most of the time, so it can't hold a watch stream (§4.4). Instead the server pushes through APNs when a library changes, and the device syncs as usual (§4). A push carries no content and no events, only "this library moved on".

### 15.1 Tokens

A device registers its APNs token with `PUT /devices/{device_id}/push-tokens/{kind}`, with the token in hex and the APNs environment it was issued for (`sandbox` for development builds, `production` otherwise). There are two kinds:
- **`fileprovider`**: a PushKit File Provider token. The push goes to topic `<APNS_TOPIC>.pushkit.fileprovider` with `apns-push-type: fileprovider` and the payload `{"container-identifier": "NSFileProviderWorkingSetContainerItemIdentifier", "domain": "<library id>"}`. The system then asks the File Provider extension for the working set's changes, without opening the app. The client's File Provider domain identifier must be the library ID, in lowercase.
- **`app`**: a remote-notification token. The push is silent (`apns-push-type: background`, priority 5) to topic `<APNS_TOPIC>`, with `{"aps": {"content-available": 1}, "library_id": "…", "head_seq": N}`. The system may delay or drop these.

A device has at most one token of each kind; registering again replaces it. A token belongs to one install of the app, so registering a token another device holds moves it to the new device (the user signed in again). `DELETE` stops pushes of that kind. Revoking a device deletes its tokens. APNs answering that a token is gone (`410`, or `400 BadDeviceToken` / `DeviceTokenNotForTopic`) deletes it too, so a device should register its token at every launch.

### 15.2 When pushes are sent

- A write that advances a library's `head_seq` queues a push for every device with a token whose user can read the library, except the device that made the write (its `X-Device-ID`).
- At most one push goes to a device per library every `PUSH_INTERVAL` (default 5 s). Writes in between are covered by the next push, which goes at the end of the interval: a burst of writes is two pushes, the first at once.
- Pushes are queued in Postgres inside the write's transaction, and every server instance sends them. A sender claims a push with a lease (`FOR UPDATE SKIP LOCKED`), so each is sent by one instance. An instance that dies mid-send leaves its claim to lapse after 30 s, and another sends the push then, possibly again.
- A push APNs refuses for now (`429`, `5xx`, a network error) is retried with backoff, up to 5 times. A push is only a hint, so a device must still sync at launch and now and then.
- Without APNs configured (`APNS_KEY`), tokens are stored and no push is sent.

## 16. Libraries and sharing

### 16.1 Libraries

Registration makes the user's first library. `POST /libraries` makes another, empty one, owned by the caller. `GET /libraries` lists every library the caller can use, their own and those shared with them, oldest first. Each carries the caller's `role`, its `owner` (the earliest owner), `member_count`, and its size (§17).

A library's name is trimmed, 1–255 bytes of UTF-8 with no control characters. It may contain `/`, since it is never part of a path, and need not be unique. Owners rename it with `PATCH /libraries/{id}`.

Owners delete a library with `DELETE /libraries/{id}`, for every member at once: its tree, history and events go, and content no other library holds is collected later (§10.4). The caller must own another library (`409 last_library`), so every account keeps one. Only an admin can delete an account's last library (§18.2).

### 16.2 Members and roles

| Role | Can |
|---|---|
| `reader` | Read and sync everything; star; list members; leave |
| `writer` | What a reader can, plus change the tree, tag directories and files (§19) and upload content |
| `owner` | What a writer can, plus rename, tag or delete the library and manage members |

- `GET /libraries/{id}/members` lists members, owners first. Any member may.
- `POST /libraries/{id}/members` with `{email, role}` shares the library with that account. The email is matched case-insensitively. No account with it is `404 not_found` (`details.field` = `email`), and a member already is `409 already_member`. Since each try says whether an account exists, this is limited per user (20 at once, then 10 a minute), and `429` past it.
- `PATCH /libraries/{id}/members/{user_id}` with `{role}` changes a role.
- `DELETE /libraries/{id}/members/{user_id}` takes access away. Owners remove anyone; any member removes themselves, which is leaving.
- A library always has an owner: demoting or removing the last one is `409 last_owner`. Promote someone first. Membership changes take the library's row lock (§14), so two owners demoting each other at once can't both succeed.
- Only owners may do the rest; others get `403 forbidden`.

Membership changes are not events: they aren't part of the tree, so they don't advance `head_seq` or change the Merkle root. Clients learn of them from `GET /libraries`, which they SHOULD reload at launch, now and then, and after a `403` or `404` from a library they use.

### 16.3 Losing access

When a member is removed, or the library is deleted, every request of theirs to it gets `404 not_found`, as for a library that never existed. Their watch streams end at the next ping (§4.4) and reconnecting gets the `404`. The server deletes their stars in the library, their devices' sync state for it (§4) and any push not yet sent (§15). A client that gets `404` for a library it syncs SHOULD stop syncing it and remove its local copy, keeping local changes not yet uploaded somewhere the user can find them.

A role lowered to `reader` takes effect at the next request: writes get `403 forbidden`. A client SHOULD then reload `GET /libraries` and stop offering changes.

Writes from one member reach the others like writes from another of their own devices: the same events (§4), the same watch streams, and pushes to every member's devices (§15.2). `device_id` in events and versions names the device of whichever member made the change.

## 17. Folder sizes

Every directory carries `size` and `file_count`: the total size and the number of the live files below it, at any depth. A file counts at the size of its newest head, the head with the highest `seq`, so a file in conflict counts once. A library's `size` and `file_count` are its root directory's.

`size` totals the files as a user sees them, so content stored once but used by several files counts each time. That differs from `bytes_used` (§10.5), which counts the content the library stores, once each, including old versions.

The server keeps them as it keeps Merkle hashes (§5.2): a write recomputes the directories it touched and their ancestors in the same transaction. A response is always current. A deleted directory keeps the totals it had when it was deleted, which is what restoring it would bring back.

Sizes are not part of the Merkle hash, and changes to them are not events. A directory in an event's payload carries its totals when the event happened, and events stored before the server kept sizes carry none. A client that shows sizes takes them from listings and `GET` responses, or adds them up from its own synced copy of the tree, which gives the same totals as long as it counts a file in conflict by the same head.

## 18. Accounts and administration

Every account has a role on the server, separate from its roles in libraries (§16.2): `user`, or `admin`. Admins manage accounts and their quotas, and see and delete libraries. They cannot read anyone's files: the admin API shows a library's metadata, never its tree, and being an admin grants no access to a library. An admin uses their own libraries, and libraries shared with them, like anyone else.

Access tokens are stateless, so every authenticated request also checks that its account still exists and is enabled. A deleted account's requests get `401 unauthorized` (`invalid_token`); a disabled one's get `403 account_disabled`, at once, whatever its token's expiry. Logout is the exception, so a disabled account can still sign out.

### 18.1 The caller's account

`GET /account` returns the caller's `id`, `name`, `email`, `role`, `created_at`, whether they asked for sign-in codes (`two_factor`, §18.6), and their storage: `quota_bytes` (`0` = unlimited) and `used_bytes` (§18.3). A client MAY show admin screens to an account whose `role` is `admin`.

### 18.2 Administration

Everything under `/admin` is for admins; anyone else gets `403 forbidden`.

- `GET /admin/users` lists accounts by email, with `q` (matched case-insensitively against name and email), `limit` (1–200, default 50) and `offset`. The response's `total` counts every match. Each account carries its `role`, its own `quota_bytes` (`null` for the server's), the `effective_quota_bytes` that applies, `used_bytes`, `library_count` (libraries it is a member of), `disabled` and `disabled_at`, and for email (§18.5, §18.6) `email_verified`, `pending_email` and `two_factor`.
- `POST /admin/users` with `{email, password, name, role?, quota_bytes?}` creates an account and its first library, as registering does. Inviting (§18.4) is usually better: the person chooses their own password.
- `PATCH /admin/users/{id}` changes any of `name`, `email`, `password`, `role`, `disabled`, `quota_bytes` and `two_factor`; fields left out stay as they are, and `quota_bytes: null` returns the account to the server's quota. Where the server has email, a new `email` takes effect once confirmed (§18.5).
- Disabling an account ends its sessions: its refresh tokens are deleted, its requests are refused (above), its download links (§10.3) and watch streams (§4.4) stop working, and signing in answers `403 account_disabled` once the password is right. Its libraries, files and memberships stay, and other members keep using shared libraries. Enabling it again lets it sign in.
- Setting an account's password also ends its sessions, so it signs in again everywhere with the new password.
- `DELETE /admin/users/{id}` deletes the account, with its devices, stars and sessions. A library it was the only member of is deleted with it. A library it was the only owner of passes to the remaining member with the highest role, the earliest to join among equals, who becomes an owner. The response counts both: `{deleted_libraries, transferred_libraries}`.
- An admin can't disable or delete their own account (`409 own_account`). No change may leave the server without an active admin (`409 last_admin`): promote another account first.
- `GET /admin/libraries` lists libraries by name, with `q` (matched against the name and the owner's name and email), `limit`, `offset` and `total` as above. Each carries its `owner` of record (§18.3), `member_count`, `size`, `file_count`, `bytes_used`, `quota_bytes` and `created_at`.
- `GET /admin/libraries/{id}` adds `members`, as `GET /libraries/{id}/members` lists them (§16.2).
- `DELETE /admin/libraries/{id}` deletes a library for every member, as an owner would (§16.1), even if it is someone's only library. Its members lose access (§16.3). An account left with no library can make one with `POST /libraries`.

The first admin is made on the server's host, where the database is reachable: `gosync-admin invite -admin <email>` prints an invitation link (§18.4) whose account is an admin's, or `gosync-admin promote <email>` makes an existing account an admin. The same tool lists admins (`list`), demotes one (`demote <email>`) and re-enables a disabled account (`enable <email>`), which is how to recover when no admin can sign in.

### 18.3 Account quotas

A library's storage counts against its owner of record: its earliest owner, the `owner` that libraries show (§16.1). An account's `used_bytes` is the total `bytes_used` (§10.5) of the libraries it is the owner of record of, whoever uploaded the content. Libraries shared with it count against their own owners.

An account's quota is the server's `USER_QUOTA` unless an admin sets another; `0` is unlimited. An upload that would take the owner of record past their quota answers `403 quota_exceeded` with `details.scope` = `owner`, and stores nothing; the library's own limit (§10.5) answers with `scope` = `library`. Uploads that count against one account are serialized while they're recorded, so together they can't pass its quota, even across several libraries and server instances.

Usage can still exceed a quota: when an admin lowers it, or when a library passes to another owner. Nothing is deleted then; uploads are refused until usage falls back under the quota, when a library the account owns is deleted or passes to someone else, or content is collected (§10.4). Deleting files doesn't lower it, since their versions are kept.

### 18.4 Signing up and invitations

By default only admins add people: `POST /auth/register` without an invitation answers `403 registration_closed`. With `OPEN_REGISTRATION=true`, anyone who can reach the server may sign up. `GET /meta/protocol` says which as `open_registration`, so a client can offer signing up only where it works.

An admin invites someone by email:

- `POST /admin/invitations` with `{email, role?, quota_bytes?}` answers `201` with the `invitation` and a `token`. The token is for a link and isn't stored (only its SHA-256 is), so this is the only time it is shown. The web UI's link is `/#/invite/{token}`; the fragment never reaches a server's logs. `role` and `quota_bytes` are those of the account the invitation makes. `409 email_taken` if an account has the email.
- Inviting an email again replaces its invitation: a new token, a new expiry, and the old link stops working. There is at most one invitation per email.
- `GET /admin/invitations` lists invitations not yet accepted, newest first, with `q` (matched against the email), `limit`, `offset` and `total` as in §18.2. Each has its `id`, `email`, `role`, `quota_bytes`, `invited_by` (`null` when made with `gosync-admin`, or once that admin's account is deleted), `created_at` and `expires_at`. Expired ones stay listed until withdrawn or replaced.
- `DELETE /admin/invitations/{id}` withdraws one; its link stops working.

Invitations work for `INVITATION_TTL` (default 7 days). Where the server has no email, the admin passes the link on; where it has, the invitation is also emailed (§18.5).

The person with the link:

- `POST /auth/invitation` with `{invitation: token}` answers `{email, expires_at}`, for a page to show who the account is for. The token goes in the body rather than the path to keep it out of request logs.
- `POST /auth/register` with `invitation` set makes the account. The `email` must be the invitation's (case aside), or the answer is `400 invalid_request` with `details.field` = `email`. The account gets the invitation's role and quota, and the invitation is used up in the same transaction, so a link makes one account however many try at once.
- An unknown, expired, used or withdrawn token answers `404 invalid_invitation`, to both.

Both share the per-address limit on signing in (§8). Invitations work the same with `OPEN_REGISTRATION=true`, for giving someone a role or quota from the start.

### 18.5 Email

A server with an SMTP server (`SMTP_HOST`) sends email, and says so as `email` in `GET /meta/protocol`. Links in emails open the web UI at `PUBLIC_URL`. Without email, everything in this section is off, and accounts sign up and sign in as §18.4 says.

**Invitations.** `POST /admin/invitations` also emails the invitation, and answers `emailed: true`. If sending fails, the invitation is still made, with `emailed: false`, for the admin to pass the link on. `gosync-admin invite` emails it too.

**Signing up.** Where anyone may sign up (`open_registration`), signing up starts with the address, which proves it's the person's:

- `POST /auth/signup` with `{email}` answers `202`, and emails the address a link to `/#/invite/{token}`, valid for 24 hours. It is an invitation the person asked for: listed for admins with `self_signup: true`, looked up and accepted as in §18.4, making an account with role `user` and the server's quota. If an admin had already invited the address, that invitation keeps its role, quota and inviter, and gets the new token, so the emailed link works and the admin's stops; asking again also replaces the link.
- An address that already has an account is emailed that it has one instead. The answer is `202` either way, and also when the address has had too many of these emails lately (§8), when nothing is sent, so the answer never reveals who has an account.
- `POST /auth/register` without an invitation answers `403 email_link_required`. With sign-up closed, `POST /auth/signup` answers `403 registration_closed`; on a server without email, `409 email_disabled`.

**Confirmed addresses.** An account must have confirmed its address to sign in. Accounts made from an invitation (emailed or not) or by an admin count as confirmed, and so did every account when this was added. An account that signed up while the server had no email isn't, and confirms it the first time it signs in once the server has:

- Signing in with the right password answers `403 email_unverified`, and emails a link to `/#/verify/{token}`, valid for 24 hours. Signing in again sends a new one, which replaces it; past the per-account email limit (§8), nothing is sent and the last link still works.
- `POST /auth/verify-email` with `{token}` confirms the address and answers `{email}`; the account then signs in as usual. It doesn't sign in itself, so the link is no credential. A used, replaced or expired link answers `404 invalid_link`.

Where the server has email, an admin's change of an account's `email` (§18.2) takes effect only once the new address is confirmed: it is emailed a link, the account keeps signing in with the old one meanwhile, and admins see the new one as `pending_email`. Opening the link makes it the account's address (`409 email_taken` if another account took it meanwhile) and ends the account's other links. Without email, the change is immediate, the admin vouching for it. Admins see whether an address is confirmed as `email_verified`.

When an email the request needs can't be sent, the answer is `503 unavailable` and nothing changed.

### 18.6 Sign-in codes

An account can ask for a code at every sign-in, emailed to its address: a second factor beside the password. `REQUIRE_TWO_FACTOR=true` asks every account for one, reported as `two_factor_required` in `GET /meta/protocol`.

- `PATCH /account` with `{two_factor, password}` turns the caller's codes on or off. A wrong password answers `403 wrong_password`; it is limited like signing in (§8). Turning them on needs email (`409 email_disabled`); turning them off where every account needs them answers `409 two_factor_required`. `GET /account` reports the account's own choice as `two_factor`.
- Where an account needs a code, `POST /auth/login` with the right password answers `202 {challenge, expires_in}` instead of tokens, and emails a 6-digit code. Past the per-account email limit (§8), the answer is `429 rate_limited` with `details.scope` = `email`.
- `POST /auth/login/code` with `{challenge, code}` (and `refresh_in_cookie`, as for login) answers the tokens. A wrong code answers `401 unauthorized` with `details.reason` = `invalid_code` and `details.attempts_left`. After 5 wrong codes, after 10 minutes, or once used, the challenge answers `invalid_challenge`: sign in again. A disabled account gets `403 account_disabled` here too.
- The code is for signing in only: refreshing (§11.1) needs none, so a signed-in device stays signed in. Only the code's hash is stored, keyed with the challenge, which only the client has.
- An admin can turn an account's codes off (`PATCH /admin/users/{id}` with `two_factor: false`), for someone who lost access to their email. A server whose email is turned off asks no account for codes: they sign in with the password alone, and the server logs a warning at start.

## 19. Tags

Libraries, directories and files can carry tags: short labels such as `invoices` or `Q3`. Tags are library data, like names: every member sees them in `Library.tags`, `Directory.tags` and `File.tags`, each in the order the tags were added.

### 19.1 Changing tags

`PATCH /libraries/{id}/directories/{id}/tags`, `PATCH …/files/{id}/tags` and, for the library itself, `PATCH /libraries/{id}/tags` take `{add, remove}`, either list optional but not both. The server removes, then adds, and answers the item as it is now: a `DirectoryMutation`, `FileMutation` or `Library`.

- **Who:** writers and owners change tags on directories and files, with an `X-Device-ID` like any tree mutation. Only owners change the library's own tags, which needs no device. Readers see tags but change none (`403 forbidden`).
- **Tags:** the server trims each tag and puts it in NFC. A tag is then 1–64 bytes of UTF-8 with no commas or control characters, or the answer is `400 invalid_tag`. Unlike an item's name (§1), a tag is never part of a path, so the server normalizes it rather than refusing it, and the response says how it was stored.
- **Case:** tags are matched without regard to case. Adding a tag the item has in any case changes nothing; removing one removes it in whatever case it has; a tag both added and removed in one request is `400 invalid_tag`. A tag new to a directory or file takes the spelling the library's directories and files already use, so `work` added where `Work` is in use becomes `Work`.
- **Limits:** at most 32 tags on one item, and 32 in each list of a change (`max_tags`).
- **Where not:** the root directory can't be tagged (`400 invalid_target`): tag the library. A deleted item can't be tagged (`409 file_deleted` or `409 directory_deleted`); it keeps its tags, which come back with it when it is restored.

### 19.2 Syncing tags

Changing a directory's or file's tags emits `*_untagged` with the tags removed, then `*_tagged` with the tags added, in the change's transaction (§3.1). A change that changes nothing emits nothing and answers the item's `updated_seq` as `seq`. The library's own tags emit nothing, like its name: clients see them in `GET /libraries`.

Tags are not part of the item's synced state:

- They are not in any Merkle hash (§5), and changing them doesn't change the item's `updated_seq`, so a tag change never makes an `If-Match` fail.
- Clients that don't show tags skip the events, as they skip any type they don't know (§3.2), and need no Merkle sync for them.
- A Merkle walk can't see a tag change, and `/sync/tree` entries carry no tags. A client that shows tags and resyncs by a walk (§4.3) reads them again from `GET …/directories/{id}/children` or `GET` on the item.

`GET /libraries/{id}/item-tags` lists every tag on the library's live directories and files with how many have each, most used first. It is for suggesting tags as people type.

## 20. Search

`GET /search` finds live directories and files in every library the caller is a member of, or with `library_id`, in that one. Readers search like owners: search finds only what the caller could list. Deleted items and library roots are never found.

### 20.1 What to search for

Give at least one of these; an item must match every one given (`400 invalid_request` with `rule: required` otherwise).

- **`q`, the name or the text:** each word of `q` must appear somewhere in the item's name, without regard to case: `inv 2026` finds `Invoices 2026` and `2026 invoice.pdf`. At least one word must be 3 characters or more (`rule: min_length`), so the server's name index can serve it. `q` is at most 200 bytes. `%`, `_` and `\` match themselves. Files whose text has the words are found too (§20.3), unless `content=false`.
- **`tag`, tags:** the item must have every tag given, matched without regard to case (§19). Repeat the parameter for more, up to 10. Tags are normalized as when they're added, so a tag that couldn't be added is `400 invalid_tag`. A directory's tags don't apply to what is in it.
- **`type`, the kind of item:** `folder` finds directories only. The others find files by the extension of their name, which is what follows the name's last `.`, in any case. A name whose only `.` comes first (`.bashrc`) has none.

  | Type           | Extensions                                                                                  |
  |----------------|---------------------------------------------------------------------------------------------|
  | `document`     | doc, docx, odt, rtf, pages, epub, wpd                                                       |
  | `pdf`          | pdf                                                                                         |
  | `spreadsheet`  | xls, xlsx, xlsm, ods, csv, tsv, numbers                                                     |
  | `presentation` | ppt, pptx, odp, key                                                                         |
  | `image`        | jpg, jpeg, png, gif, webp, heic, heif, avif, bmp, tif, tiff, svg, ico, psd, and camera raw (raw, dng, cr2, cr3, nef, arw, orf, rw2) |
  | `video`        | mp4, m4v, mov, avi, mkv, webm, wmv, flv, mpg, mpeg, 3gp, mts, m2ts                          |
  | `audio`        | mp3, m4a, aac, wav, flac, ogg, oga, opus, aif, aiff, wma, alac, mid, midi                   |
  | `archive`      | zip, tar, gz, tgz, bz2, xz, zst, 7z, rar, dmg, iso                                          |
  | `text`         | txt, md, markdown, rst, log, org, tex                                                       |
  | `code`         | source files and configuration: go, js, ts, py, swift, json, yaml, html, css, sql and more  |

  `internal/api/service/search.go` holds the full lists. The type is taken from the name only, never from the content.
- **`ext`, one extension:** `ext=psd` finds files whose extension is `psd`, in any case; a leading `.` is ignored. With `type`, a file must match both, so an extension of another type finds nothing.

### 20.2 Results

Results are `SearchResult`s: the item, as a `Directory` or `File` with its tags, and its `path` from the library's root down to its parent, as starred items have (§12). With `q`, the best matches come first: an item named exactly `q`, then names starting with `q`, then by how closely a part of the name matches it. Ties, and every search without `q`, are by name without regard to case, then byte by byte.

Then come files found by their text (§20.3), with `match: content` and a `snippet`; everything else has `match: name`. The most relevant come first, by how close together the words are, unless more than 1000 files' text matches: then they come by name, since ranking them all would read every one's index.

Pages are `limit` long (default 50, at most 200), and `next_cursor` gets the next. A search returns at most its first 1000 results: past them, `next_cursor` is `null`. Narrow the search instead.

A cursor counts results, so an item added, renamed or deleted between pages can move others across a page's edge: one may appear twice or be missed. Search answers what was true when each page was read; the sync protocol, not search, is how a client keeps its copy of the tree.

### 20.3 Inside files

An indexer (`cmd/indexer`, `gosync-indexer`) reads the text of stored content so `q` can find files by what they say. It runs beside the server, as one process or several, with the same database and content storage; the server itself never reads files' text. Without an indexer, search finds names only.

- **What's read.** Content is read once, however many files have it, and only as a file's current content (a head, §6): old versions aren't searched. A file with a conflict is found by any of its heads. The indexer tells what content is from its bytes, not its name, and reads:

  | Format | What's read |
  |---|---|
  | Text | UTF-8, UTF-16 with a byte-order mark, or else Windows-1252: anything without NUL bytes and with few control characters, such as `.txt`, `.md`, `.csv`, source code |
  | HTML and XML | the text, without tags, scripts, styles and comments |
  | PDF | the text, with poppler's `pdftotext`; scanned pages have none |
  | Word (`.docx`), Excel (`.xlsx`), PowerPoint (`.pptx`) | the body, headers, footers, notes and comments; sheet names and cells' text; slides and speaker notes |
  | OpenDocument (`.odt`, `.ods`, `.odp`) | the document's text |
  | EPUB | the book's pages, in reading order |

  Anything else, such as images, audio, video, archives and the older binary Office formats, is skipped, and so are PDFs and documents larger than `INDEX_MAX_FILE_SIZE` (100 MiB). Of each file, at most `INDEX_MAX_TEXT` (1 MiB) of text is kept: words past it aren't found. Text so varied that its index would pass Postgres's 1 MB limit for one is shortened until it fits.
- **When.** The server queues content as versions are stored. Each indexer reads `INDEX_WORKERS` files at a time and looks for more every `INDEX_POLL_INTERVAL`, so new files are usually searchable within seconds; a large backlog, such as an existing library when the indexer first runs, takes longer, and more indexers share it. Content that fails to be read, because storage was unreachable or it ran past `INDEX_TIMEOUT`, is tried twice more, a minute and two minutes later, then given up on; so is content that keeps stopping the indexer. Damaged or encrypted files are given up on at once. Every `INDEX_SWEEP_INTERVAL` an indexer queues anything missed and deletes the text of content no file has had for an hour. A deleted file keeps its text, which comes back with it.
- **Matching.** The text is split into words at spaces and punctuation, in any language, with no stemming and no stop words: `q`'s words are split the same way, and each must start a word in the text, without regard to case (`budg` finds `budget`; one of 1 or 2 characters must be a whole word). The words can be anywhere in the text, in any order. A file whose name has every word of `q` is found by its name, not its text, so it appears once.
- **Snippets.** A `snippet` is about 240 characters of the text, starting a little before the first of the words found, on one line. It's cut between words, and `…` marks where.
- **Upgrades.** An indexer that reads more than an older one (a newer extractor version) reads all content again when it starts; meanwhile search uses the text already read. PDFs skipped because `pdftotext` wasn't installed are read once an indexer that has it starts.
- **Privacy.** Files' text is stored in the database, in `content_text`, beside the rest of the library's metadata. It's found only through files the caller can list: two users with the same content each find only their own file. Anyone with the database can read it, as with the names of files. Run no indexer to keep files' text out of the database; `INDEX_PDFTOTEXT=none` keeps PDFs' out.
