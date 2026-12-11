# gosync — Development Plan

Server-first cloud sync. Each phase ends in a working, tested server you could ship.
Clients (Phase 5) are built against the protocol that Phases 1–4 define.

| Phase | Goal | Depends on |
|---|---|---|
| 0 | Fix the current refactor, settle the schema, add a test harness | — |
| 1 | Metadata-only sync: version DAG, event log, Merkle fallback | 0 |
| 2 | Full file uploads (whole-file blobs in Garage/S3) | 1 |
| 3 | Web UI | 2 |
| 4 | Content-defined chunking (CDC) uploads | 2 |
| 5 | Snapshots, libraries, tags, macOS/iOS clients, LLM tagging | 1–4 (varies) |

---

## Where the code is today

Phases 0, 1 and 2 are complete (see each phase's "Outcome"). The server implements every endpoint in `api/openapi.yaml`: auth, devices, libraries, directories, files, the version DAG, the event log, Merkle trees, the sync endpoints including the Server-Sent Events watch stream, and file content: uploads, deduplicated storage on local disk or S3, ranged downloads and garbage collection. Integration tests check every request and response against the contract, and a reference client in `internal/testclient` proves that clients converge and that every head's content downloads intact.

---

## Phase 0 — Stabilize the foundation

Everything else builds on these schema decisions, so make them before writing Phase 1 logic.

### 0.1 Schema decisions (recommended)

1. **Add `libraries` now, even though multiple libraries are a Phase 5 feature.** A library is the unit of sync: it owns the root directory, the event sequence and the Merkle root. Each user gets one default library at registration. Moving event and Merkle scope from user to library later would mean migrating every row and changing the protocol, which is the most expensive mistake to fix after clients exist.
2. **Store placement (name, parent) on the identity row, and content on the version row.**
   - `files`: `id, library_id, parent_dir_id, name, deleted_at, merkle_hash`
   - `file_versions`: `id, file_id, size, content_hash, mtime, device_id, created_at` (+ `storage_ref` in Phase 2)
   - A rename or move updates one `files` row and writes an event. It does not create a version.
   - Today `FileVersion.DirectoryVersionID` points at a parent *version*. With that design, renaming a top-level folder would mean rewriting every descendant. Pointing at the stable `directory.id` avoids that.
3. **Make directories mutable rows; don't version them.** `directories`: `id, library_id, parent_id (NULL = root), name, merkle_hash, deleted_at`. Directory history comes from the event log, and point-in-time views come from snapshots (Phase 5.1). Drop `DirectoryVersion` and `DirectoryVersionParent`.
4. **Track DAG heads explicitly.** `file_heads(file_id, version_id)`, primary key on both columns. One head means a clean file; more than one means it is in conflict.
5. **Allocate the event sequence per library.** Add `libraries.event_seq bigint`. Every write transaction starts with `UPDATE libraries SET event_seq = event_seq + 1 … RETURNING event_seq`. That row lock:
   - gives gap-free, commit-ordered sequence numbers. A global `bigserial` can commit out of order, so a client paging by cursor can permanently skip an event.
   - serializes Merkle updates for the library, so recomputing ancestor hashes never races.
6. **Let clients generate the UUIDs** for new files, directories and versions. A retried request then becomes an idempotent no-op instead of creating a duplicate, which offline clients need.
7. **Add unique partial indexes:** `(parent_dir_id, name) WHERE deleted_at IS NULL` on both `files` and `directories`. The service layer, which already holds the library lock, also rejects a file and a directory with the same name in the same folder.

### 0.2 Housekeeping

- Make `go build ./...` and `go vet ./...` pass with the new model. Regenerate the gorm/gen repository.
- Switch to versioned SQL migrations (`goose` or `atlas`). The AutoMigrate + manual FK + `DO $$` approach is already fighting the tool, and later phases add partial indexes, enums, triggers and backfills.
- Test harness: `testcontainers-go` Postgres, with one fresh database per test package. Use table tests for services and `httptest` for controllers.
- CI (GitHub Actions): vet, test with Postgres, build, and a generated-code drift check.
- Structured logging (`log/slog`) with a request ID; config validation at startup.

**Done when:** a clean database migrates, the server boots, register/login/device CRUD pass integration tests, and CI is green.

### Outcome (done)

Every schema decision in 0.1 is in `internal/database/migrations/00001_init.sql`. Where the build differs from the plan above:

- **Migrations:** goose, with the SQL embedded in the binaries. `cmd/migrate` runs them; Docker runs it as a one-shot `migrate` service that the server waits for.
- **Root directory:** found by `parent_id IS NULL` (one per library, enforced by a partial unique index) rather than a `libraries.root_directory_id` column, which would have made library and root insert each other.
- **Test harness:** no testcontainers. Database tests use the server in `GOSYNC_TEST_DATABASE_URL` and create one database **per test**, so tests run in parallel; without it they skip, and `GOSYNC_REQUIRE_TEST_DB=1` (set in CI and `make test-integration`) turns the skip into a failure.
- **Contract checks instead of swag:** swag annotations and the generated `docs/` are gone. The server embeds `api/openapi.yaml`, serves it at `/openapi.yaml` with Swagger UI at `/swagger/`, and the integration tests validate every request and response against it with kin-openapi, undeclared status codes included. Generating server types with oapi-codegen is still an option for Phase 1.
- **CI:** gofmt, `go mod tidy -diff`, vet, build, tests with Postgres and the race detector, a check that `cmd/gen` output matches the committed repository code, and a job that starts the Docker stack and runs `scripts/smoke.sh`.
- **Logging:** slog throughout (`LOG_LEVEL`, `LOG_FORMAT=text|json`), one line per request with its request ID. Database logs go through slog without parameter values, so hashes, tokens and emails stay out of logs.
- **Operational endpoints** outside `/api/v1`: `/health` (liveness, used by the Docker healthcheck) and `/ready` (pings the database, `503` when it can't).
- **Auth details settled during the build:** refresh tokens rotate on every use and a reused one revokes all of the user's sessions; login and register and refresh are rate limited per IP; login spends the same bcrypt time on unknown emails; passwords over 72 bytes are rejected rather than truncated.

---

## Phase 1 — Metadata-only sync

Clients send file metadata (name, size, content hash, mtime) but no bytes. This phase defines the whole sync protocol.

### 1.1 Directory and file operations

| Op | Endpoint | Event(s) |
|---|---|---|
| Create dir | `POST /libraries/{lib}/directories` `{id, parent_id, name}` | `dir_created` |
| Rename / move dir | `PATCH /directories/{id}` `{name?, parent_id?}` | `dir_renamed` / `dir_moved` |
| Delete dir | `DELETE /directories/{id}` (recursive tombstone) | `dir_deleted` |
| Create file | `POST /libraries/{lib}/files` `{file_id, version_id, parent_dir_id, name, size, content_hash, mtime}` | `file_created` |
| Rename / move file | `PATCH /files/{id}` | `file_renamed` / `file_moved` |
| New version | `POST /files/{id}/versions` `{version_id, parent_version_ids[], size, content_hash, mtime}` | `version_created` (+ `conflict` flag) |
| Delete / restore | `DELETE /files/{id}`, `POST /files/{id}/restore` | `file_deleted` / `file_restored` |
| History | `GET /files/{id}/versions` (DAG), `GET /files/{id}/heads` | — |

Rules:
- **Move cycle check:** walk up from the target parent. Reject the move if you reach the directory being moved.
- **Deletes are tombstones** (`deleted_at`), so events and Merkle hashes reflect them. A purge job hard-deletes them after N days (configurable).
- **Optional preconditions:** an `If-Match: <seq>` on rename/move rejects the request with `412` if the item changed since the client last saw it. Without a precondition, directory and placement changes are last-writer-wins. Content changes never are; they go through the DAG.

### 1.2 Version DAG (requirement 1.1)

There is one rule for every new version:

```
heads := (heads − parent_version_ids) ∪ {new_version}
```

- **Fast-forward:** the parent is the only head, so the head count stays at 1.
- **Concurrent update:** client B uploads with a parent that is no longer a head, because client A already advanced it. The new version becomes a second head, the file is in conflict (`heads > 1`), and the event carries `conflict: true`. This is how one parent gets several children.
- **Merge:** a client uploads a version whose parents are all current heads. The heads collapse back to 1. This is how one child gets several parents.
- **Restore an old version:** create a new version with the old content hash and the current heads as parents. History is never rewritten.

The server never merges content automatically. It records the fork and leaves resolution to clients and the web UI. Validation: every parent must belong to the same file; a duplicate `version_id` with identical content is an idempotent replay (returns 200), and a duplicate with different content returns 409.

### 1.3 Event log (requirement 1.2)

`events`: `library_id, seq, type, file_id?, dir_id?, version_id?, device_id, payload jsonb, created_at`, primary key `(library_id, seq)`.

- Types: `dir_created, dir_renamed, dir_moved, dir_deleted, dir_restored, file_created, file_renamed, file_moved, file_deleted, file_restored, version_created`. The current Postgres enum is too small; use a `text` column with a CHECK so adding types doesn't require `ALTER TYPE`.
- `payload` holds what a client needs to apply the event without fetching anything else: old/new name, old/new parent, version parents, size/hash, and the new head set.
- `device_id` is the origin device, so clients can skip events they caused.
- The event is written in the **same transaction** as the change it describes.

### 1.4 Merkle tree (requirement 1.3, large changes)

Write the hash definition down as a spec, because clients must compute the same values byte for byte:

```
file_hash = H("F" ‖ file_id ‖ sorted(head_version_ids) ‖ content_hash_of_each_head)
dir_hash  = H("D" ‖ for each live child sorted by id: type ‖ id ‖ len(name) ‖ name ‖ child_hash)
```

- The name is part of the parent's entry, so a rename changes the parent's hash and every ancestor's up to the root.
- `merkle_hash` is stored on every `files` and `directories` row and updated **incrementally**: after each write, recompute the parent chain up to the root, inside the transaction and under the library lock. The cost is O(depth × children per level). Add a batched recompute later if very wide folders become a problem.
- Ship golden test vectors ([`api/testdata/merkle_vectors.json`](api/testdata/merkle_vectors.json)) that the Go server and the Swift clients both test against.

### 1.5 Sync protocol (requirement 1.3)

```
POST /sync/{lib}/plan  { cursor_seq, root_hash }
→ { mode: "up_to_date" | "events" | "merkle", head_seq, root_hash }
```

| Condition | Mode |
|---|---|
| `root_hash == server root` | `up_to_date` (client just advances its cursor) |
| `cursor_seq ≥ min_retained_seq` and `head_seq − cursor_seq ≤ K` | `events` |
| otherwise | `merkle` |

- **Events:** `GET /sync/{lib}/events?after=<seq>&limit=` pages in sequence order. The client applies events and advances its cursor.
- **Merkle:** the client records `head_seq` as S0, then walks `POST /sync/{lib}/tree {dir_ids[]}`, which returns each directory's entries `{type, id, name, hash, heads}` in a batch to save round trips. It descends only into entries whose hash differs from its own. When the walk is done, it replays events after S0. Applying an event is idempotent, so any write that landed during the walk is reconciled.
- **Retention:** keep the last N events or D days per library (config, e.g. 10 000 / 30 days). A background job prunes older events and advances `libraries.min_retained_seq`. Events are also the audit history; if full audit history is wanted, move pruned rows to an archive table instead of deleting them.
- **Push notifications:** `GET /sync/{lib}/watch` (Server-Sent Events) sends `{head_seq}` when it changes. Fan-out in-process for now, or use Postgres `LISTEN/NOTIFY` once there is more than one server instance. Clients then pull. APNs comes in Phase 5.
- **Devices:** record `last_ack_seq` per device. This is used to report stale devices; it never holds back pruning.

### 1.6 Testing focus

- Property tests for the head rule: random sequences of fork and merge operations, checking that heads are always the DAG's sink nodes.
- Concurrency: N goroutines updating the same file must produce gap-free sequence numbers, the right fork count, and no lost events.
- Merkle: incremental hash == full recompute after every random operation; golden vectors.
- End-to-end: a scripted "client" in Go (in `internal/testclient`) syncs via events and via Merkle, and both paths converge on the same tree. This becomes the reference client the Swift clients are checked against.

**Done when:** two simulated clients, editing concurrently and syncing offline then online, converge to identical trees, with conflicts visible as multi-head files.

### Outcome (done)

All of 1.1–1.5 is built to `api/openapi.yaml` and `api/PROTOCOL.md`; `00002_phase1_sync.sql` adds `created_seq` and parent indexes. Where the build differs from the plan above, or settles something it left open:

- **One write path.** Every mutation runs in `treeStore.write`: lock the library row, take seqs, write rows and events, update Merkle hashes up to the root (stopping early once a hash comes out unchanged), store the new `event_seq`, commit, then wake watchers. Commit order is seq order, so the event log never has gaps a reader could skip.
- **Restore scope.** Restoring a directory brings back exactly the part of its subtree that the same delete removed (matched by `deleted_seq`). Items deleted earlier on their own stay deleted, and items restored elsewhere in the meantime stay where they are. A folder whose parent is still deleted needs a new `parent_id`. The restored subtree's hashes are recomputed, because they can be stale.
- **New error code:** `directory_deleted` (409), the directory counterpart of `file_deleted`, for renaming or moving a deleted folder.
- **Plan safety row.** `/sync/plan` sends a client that claims `cursor_seq == head_seq` with a different root hash to a Merkle walk, so a client that drifted (for example by breaking the cursor rule in PROTOCOL.md §3.3) repairs itself instead of staying wrong.
- **Watch fan-out is in-process** (`service.Broker`), so the server is single-instance for now. Running several instances needs Postgres `LISTEN/NOTIFY` behind the same interface.
- **Retention** is configured by `EVENT_RETENTION_COUNT` (10 000), `EVENT_RETENTION_AGE` (30d) and `EVENT_PRUNE_INTERVAL` (1h). An event is pruned only when it is past both limits.
- **Tuning constants:** K = 5000 pending events before the plan prefers a Merkle walk, and 5000 tree entries per directory page. `SyncService.SetTuning` lowers both in tests, so small trees exercise those paths.
- **Hand-written handlers, no oapi-codegen.** The contract tests already catch any drift from the spec, so generated types weren't needed.
- **Not done yet:** tombstones are never purged. Restore needs them; purging belongs with trash and snapshots in 5.1.

Tests:

- **Integration:** every endpoint, checked against the contract. Covers idempotent replays, `If-Match`/412, name rules, cycles, delete and restore, paging, fork and merge, pruning and 410, library roles and device checks, and the watch stream.
- **Invariants** (`testutil.CheckInvariants`): incremental Merkle hashes equal a full recompute, heads are exactly the DAG's sinks, and seqs have no gaps. Random operation sequences check them after every step.
- **Concurrency:** 12 simultaneous edits of one file give 12 heads and 12 events, and parallel structural writes lose nothing.
- **Convergence** (`internal/testclient`): offline edits by two clients, a stale client after pruning (a Merkle walk), a brand-new device, and three clients doing random edits with syncs and pruning in between. Every case ends with all clients' root hashes equal to the server's.
- **The tests catch real bugs.** Planted bugs that each of these caught: a stopped hash update, parents left in the heads, a skipped subtree recompute on restore, an off-by-one events page, a version event missing heads, and a tree page cursor that skips an entry.

---

## Phase 2 — Full file uploads

- **Storage:** implement `storage.Storage` against Garage using an S3 SDK (`minio-go` or `aws-sdk-go-v2`). Add an interface with a local-filesystem implementation for tests.
- **Content-addressed blobs:** `blobs/sha256/<hash>`. Identical content is stored once.
- **Design for Phase 4 now:** give each version a *manifest*: `version_chunks(version_id, idx, chunk_hash, offset, size)`. In Phase 2 every version has exactly one chunk, the whole file. Phase 4 then only changes how files are split, not the schema or the download path.
- **Upload flow:**
  1. `POST /files/{id}/versions` with metadata. The version is created as `pending` and the response says which blobs are missing.
  2. The client uploads the missing blobs, either through the server (`PUT /blobs/{hash}`, streamed and hash-verified) or with a presigned URL followed by a server-side verify.
  3. `POST /versions/{id}/commit`. Only now is the version added to `file_heads` and the event emitted.
  - Pending versions older than 24 hours are garbage-collected.
- **Downloads:** `GET /versions/{id}/content` with HTTP Range support; `GET /files/{id}/content` serves the single head and returns 409 with the head list if the file is in conflict.
- **Blob garbage collection:** a reference count in `blobs(hash, size, refcount)` plus a periodic mark-and-sweep to correct drift.
- **Limits:** per-file size limit, per-user quota (`libraries.bytes_used`), and S3 multipart for large single blobs.

**Done when:** a file uploads, downloads byte-identically, deduplicates, survives an interrupted upload, and orphaned blobs are collected.

### Outcome (done)

Built to `api/openapi.yaml` (1.0.0-phase2) and `api/PROTOCOL.md` §10; `00003_phase2_content.sql` adds `blobs`, `library_blobs`, `version_chunks` and `libraries.bytes_used`. Where the build differs from the plan above, or settles something it left open:

- **Upload first, then create the version.** Clients ask which hashes the library lacks (`POST /blobs/missing`), upload those (`PUT /blobs/{hash}`), then create the version as in Phase 1. A version whose content isn't in the library gets 409 `content_missing`. So there are no pending versions, no commit endpoint and nothing half-made to collect, and the Phase 1 write path is unchanged. The one break from Phase 1 is that versions now need their content.
- **Stored once, granted per library.** `blobs` holds each content once across the server; `library_blobs` records which libraries have uploaded it. A library gets a hash only by uploading the bytes itself, so knowing another library's hash reveals and grants nothing. A repeat upload to the same library returns 200 without reading the body.
- **Every upload writes a fresh object key** (`sha256/<hh>/<hash>/<uuid>`), and the database row decides which copy is kept. Two uploads of the same new content never write to one key, and a losing or failed upload deletes only its own object.
- **No reference counts.** Garbage collection asks the database directly: a library's upload is dropped once it is past `BLOB_GC_GRACE` (24h) and no version in that library uses it; stored content is deleted once no library holds it. Each library's pass runs under its row lock, the same lock as uploads and version creation, so content can't be collected between "the library has it" and "a version uses it". Without that lock the race test loses live content in every run.
- **Quota is per library** (`LIBRARY_QUOTA`, default unlimited), not per user: it counts each distinct content once, however many versions use it. Per-user totals can come with library management in 5.2.
- **Downloads** use `http.ServeContent` over the version's chunk list: single and multiple ranges, `If-None-Match`/`If-Range` on the content hash as ETag, 416 as a JSON error. Content is always sent as `application/octet-stream` with `nosniff`, a sandboxing CSP and `Content-Disposition: attachment`, so stored files can't run as pages on the API's origin. `/files/{id}/content` answers 409 `file_conflict` with the heads when there are several; version content is cached as immutable. Deleted files stay downloadable until they are purged.
- **Long transfers.** The upload route raises the 1 MiB JSON body limit to `MAX_FILE_SIZE` (10 GiB). Uploads, downloads and the watch stream move their read and write deadlines forward while data flows, and fail after 60 s without progress, so the server's fixed timeouts don't cut off large files.
- **Storage backends:** `local` (temp file, then rename) and `s3` (minio-go, multipart above 16 MiB). Both pass one conformance suite, which also runs against an in-process fake S3 and, when `GOSYNC_TEST_S3_*` is set, a real one; it passed against Garage v2.1.0.
- **Not done:** presigned uploads straight to S3, and resumable uploads. Every upload goes through the server, verified as it streams; an interrupted upload is simply retried. Both fit best with Phase 4's small chunks.

Docker: content goes in a `blob_data` volume by default. `docker compose --profile garage` adds a single-node Garage, plus a `garage-init` step that creates the layout, key and bucket from `.env` through Garage's admin API and is safe to re-run. CI runs the Docker smoke test once with each storage.

Tests:

- **Integration:** uploads (repeat, wrong bytes, bad hash, missing `Content-Length`, empty content), size limit and quota, `content_missing` and size mismatches, per-library access and cross-library dedup, every download path, readers' access, garbage collection, an upload cut off mid-body (no object left behind), and slow uploads, downloads and watch streams outliving the server's read timeout.
- **Invariants** now also check that `bytes_used` equals the library's distinct content and that every version's content is still held.
- **Concurrency:** uploads, version creation and garbage collection with no grace period run together; every version keeps readable content, and the stored objects end up exactly the ones versions use. Running it found a deadlock between uploads and library writes (lock order), now fixed: uploads lock the library row first, like every other library write.
- **Convergence:** the reference client uploads before creating versions, and every client downloads every head's content and checks its hash.
- **The tests catch real bugs.** Planted bugs that each of these caught: a version using another library's content, collection ignoring versions that use content, an upload skipping the hash check, collection without the library lock, and uploads without deadline extension.

---

## Phase 3 — Web UI

- **Stack:** a SPA (SvelteKit static or React + Vite) built into `web/dist` and served by the Go binary through `embed.FS`, so it stays one deployable.
- **Auth:** HTTP-only cookie session (refresh token) + CSRF token for the browser; keep bearer JWT for native clients.
- **Features, in order:**
  1. Browse, upload, download, rename, move, delete, trash and restore
  2. Version history graph per file; restore a version; resolve a conflict by picking a head or uploading a merged version
  3. Live updates through the SSE `watch` stream
  4. Devices list (last seen, last acked sequence)
  5. Activity feed (the event log)
- Playwright smoke tests in CI.

---

## Phase 4 — Content-defined chunking

- **Algorithm:** FastCDC (`github.com/jotfs/fastcdc-go` or `restic/chunker`). Target about 1 MiB chunks (min 256 KiB, max 4 MiB). Specify the parameters in the protocol so every client cuts identical boundaries.
- **Upload:** the client asks which of the file's chunks the library lacks (`POST /blobs/missing`), uploads only those, then creates the version with its ordered chunk list. That is Phase 2's flow with many chunks instead of one; the contract change is a `chunks` list in `NewVersion`.
- **Small chunks:** optionally bundle small chunks into pack objects to cut S3 request overhead. Measure before building this.
- **Migration:** existing single-chunk versions stay valid. Re-chunking is optional and lazy, done on the next edit.
- **Garbage collection:** the reference count moves from blobs to chunks.
- **Benchmark:** bytes uploaded for a 1-byte edit in a 100 MB file, Phase 2 vs Phase 4.

---

## Phase 5 — Extra features

### 5.1 Snapshots
- Persist immutable tree nodes keyed by their Merkle hash: `tree_nodes(hash, entries jsonb)`, written alongside the incremental hash updates (git-style). A snapshot is then just `{library_id, dir_id, root_hash, name, created_at}`, which is cheap to create.
- Browse a snapshot through the same tree API; restore it as a diff against the current state that generates ordinary events.
- Version and blob garbage collection must treat versions referenced by snapshots as live.
- Scheduled snapshots with retention (hourly / daily / weekly).

### 5.2 Multiple libraries
- The schema already supports this (Phase 0.1). What remains: library CRUD, quotas per library, and sharing (`library_members(library_id, user_id, role)` with read, write and owner roles). Auth middleware resolves the library and the caller's role.

### 5.3 Tags and search
- `tags(id, library_id, name)`, `file_tags(file_id, tag_id, source: user|llm, confidence, created_at)`.
- Tag changes emit events (`file_tagged` / `file_untagged`) so clients sync them. Tags are **not** included in the Merkle hash; they sync through events only, with a `GET /files/{id}/tags` fallback for clients doing a Merkle resync.
- Search: `pg_trgm` index on names plus tag filters; full-text search on extracted text if 5.6 stores it.

### 5.4 / 5.5 macOS and iPhone clients
- One shared Swift package (`GoSyncKit`): API client, Merkle hashing (checked against the golden vectors), event application, and a local SQLite state store.
- **macOS:** a File Provider extension (`NSFileProviderReplicatedExtension`) for a Finder-integrated, on-demand-download folder, plus a menu-bar app for status and settings. FSEvents is not needed for files inside the provider domain.
- **iOS:** the same File Provider extension, so files appear in the Files app, plus a SwiftUI app for browsing, history and conflict resolution. Use background app refresh.
- **Server work these need:** APNs push (silent notification on `head_seq` change), device push-token registration, and conflict copies named `name (conflict from <device>).ext` on the client side.

### 5.6 LLM auto-tagging
- **Separate worker service** (`cmd/tagger`). It reads jobs from a Postgres-backed queue (e.g. `riverqueue/river`); jobs are enqueued in the same transaction as `version_created` events.
- **Pipeline:** fetch content → extract text (plain text, PDF, Office docs) or send images to a vision model → prompt with the library's existing tag vocabulary → write `file_tags` with `source=llm`.
- **Provider interface** with two implementations:
  - Claude API (default `claude-haiku-5-5`, cheap and fast for classification; use structured JSON output)
  - a local model (Ollama) for self-hosters
- **Settings and resolution**, most specific wins: file override → nearest ancestor folder override → library default → user default.
  - Settings: `enabled`, `provider/model`, `max_tags`, `allowed_vocabulary` (closed or open), `min_confidence`, `include_content` (or names/metadata only).
  - Storage: `tagging_settings(scope_type: user|library|dir|file, scope_id, settings jsonb)`; resolve by walking up the directory tree. Cache per job.
- Rate limiting and per-library cost caps. Re-tag only when `content_hash` changes; never overwrite `source=user` tags.

---

## Cross-cutting
- **Security:** per-library authorization on every query (the API should not let a caller name a library they can't access), request size limits, rate limiting on auth, refresh-token rotation (already modeled).
- **Observability:** Prometheus metrics (sync mode chosen, events served, Merkle walk depth, upload bytes), plus `pprof` behind an admin flag.
- **API versioning:** the sync protocol is the contract with native clients. Keep `/api/v1` stable and add fields only; record the Merkle and CDC parameters in a `GET /meta/protocol` response.
- **Docs:** the contract lives in [`api/openapi.yaml`](api/openapi.yaml) and [`api/PROTOCOL.md`](api/PROTOCOL.md). Generate server types from it (e.g. `oapi-codegen` with chi) rather than maintaining parallel `swag` annotations.
