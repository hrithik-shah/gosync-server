# gosync-server

The sync server for [gosync](https://github.com/hrithik-shah/gosync), a
self-hosted file sync service. Devices keep libraries of folders and files
in sync through it. It records every change as a numbered event, keeps a
Merkle hash of every folder so a device that fell behind can catch up
quickly, and stores each file's full version history, conflicts included.

- **Versions:** each file has a version graph. Two devices editing at once
  fork it, and the file shows both versions until a device uploads one
  that merges them. Quick successive saves from one device can be merged
  into one version (squashing), so the history stays readable.
- **Content:** files are cut into chunks of about 1 MiB by content
  (FastCDC), so an edit to a big file uploads and downloads only the
  chunks that changed. Each distinct chunk is stored once, however many
  files or libraries use it, while access stays per library. Storage is a
  local directory or any S3-compatible service, with content spread over
  one or more buckets.
- **Sync:** a device asks how to catch up and gets one of three answers:
  it's up to date, it should replay the events since its last sync, or it
  should walk the Merkle tree to find the differences. A watch stream
  (Server-Sent Events) tells it when there's something new.
- **Sharing:** a user can have several libraries and share each one with
  other accounts as a reader, a writer or another owner. Every folder
  carries its size and file count, kept current with each change.
- **Tags:** libraries, folders and files carry tags that every member
  sees. Changes to folder and file tags are events, so they sync like
  renames, and the server suggests the tags a library already uses.
- **Search:** find folders and files across your libraries by name, tag
  and file type, and files by the words inside them: text, HTML, PDFs,
  Word, Excel, PowerPoint, OpenDocument and EPUB files. Postgres does the
  searching, with trigram indexes for names and full-text indexes for
  contents; an indexer process reads files' text in the background.
- **Admins:** admin accounts manage accounts (inviting, creating,
  disabling, deleting, setting passwords) and storage quotas, and can see
  every library's name, owner, people and size, and delete it. They can't
  read anyone's files. People join by invitation unless sign-up is opened
  to anyone.
- **Email:** with an SMTP server, invitations are emailed, people sign up
  from an emailed link, accounts confirm their address, and anyone can
  turn on sign-in codes sent by email (or the server can require them).
- **Push:** iPhones can't hold a watch stream while suspended, so the
  server pushes through APNs when a library changes, and the File Provider
  extension syncs without the app opening. Pushes to a device are
  coalesced to one every few seconds.
- **Scaling:** server instances hold no state of their own. Run as many as
  you like behind a load balancer; they coordinate through Postgres.

## The API

- **[api/openapi.yaml](api/openapi.yaml)** is the contract: every endpoint,
  request and response. The integration tests check every response
  against it.
- **[api/PROTOCOL.md](api/PROTOCOL.md)** is how to use it: the sync loop,
  the version rules, the Merkle hash format, chunking, sharing, tags, search,
  errors and limits.
  Read it before writing a client.
- **[api/testdata](api/testdata)** has test vectors for the Merkle hashes
  and the chunker. Every client must reproduce them exactly.
- `GET /api/v1/meta/protocol` reports the running server's limits and
  schemes.

## Run it

Needs Docker with Compose v2.24 or later.

1. Copy the settings and fill in at least `JWT_SECRET` and
   `POSTGRES_PASSWORD` (the file explains each setting and how to make
   secrets):

   ```bash
   cp .env.example .env
   ```

2. Start Postgres, the migrations and the server:

   ```bash
   make up
   ```

The API is then at http://localhost:8080/api/v1, and `make smoke` checks it
end to end. Content is stored in the `blob_data` volume.

**The first account:** signing up needs an invitation from an admin, so
invite yourself as the first admin from the server's host. It prints a
link to open in the web UI (`-url` gives its address; the default is
`PUBLIC_URL`, else http://localhost:8000), where you choose a name and
password, and emails it too where the server has email:

```bash
docker compose exec app gosync-admin invite -admin you@example.com
```

Admins then invite others from the web UI. `OPEN_REGISTRATION=true` lets
anyone who can reach the server sign up instead; invitation links last
`INVITATION_TTL` (7 days). An existing account becomes an admin with
`gosync-admin promote <email>`; `gosync-admin` also lists admins (`list`),
demotes one (`demote`) and re-enables a disabled account (`enable`).
`USER_QUOTA` sets every account's default storage quota, counting the
libraries it owns; admins can give an account another (PROTOCOL.md §18).

**Email:** set `SMTP_HOST`, `SMTP_PORT`, `SMTP_TLS`, `SMTP_USERNAME`,
`SMTP_PASSWORD` and `SMTP_FROM` for your SMTP server, and `PUBLIC_URL` to
the web UI's address for the links in emails. Then:

- admins' invitations are emailed (the link can still be copied);
- with `OPEN_REGISTRATION=true`, people sign up by entering their email
  and finishing from the link they're sent, which proves the address is
  theirs;
- an account confirms its address before it signs in, and an admin's
  change of address takes effect once the new one is confirmed;
- each person can turn on sign-in codes in Settings, emailed at every
  sign-in; `REQUIRE_TWO_FACTOR=true` makes them everyone's.

To try it without an SMTP server, catch the mail in Mailpit and read it at
http://localhost:8025: set `SMTP_HOST=mailpit`, `SMTP_PORT=1025`,
`SMTP_TLS=none`, `SMTP_FROM` and `PUBLIC_URL`, then

```bash
docker compose --profile mail up -d --build --wait
```

Outside Docker, `MAIL_DIR` writes each email to a file instead
(PROTOCOL.md §18.5–18.6).

**S3 storage:** set `STORAGE_BACKEND=s3` and the `S3_*` settings, pointing
at any S3-compatible store, or run the bundled single-node Garage:

```bash
docker compose --profile garage up -d --build --wait
```

`S3_BUCKET` can list several buckets. New content is spread over them, and
more can be added later without moving anything (PROTOCOL.md §14.5).

**Search inside files:** `make up` also starts the indexer, which reads
the text of what's stored so search can find files by what they say. New
files are searchable within seconds; a library that existed before the
indexer takes a while to be read. Its image has poppler's `pdftotext` for
PDFs. The `INDEX_*` settings in `.env.example` tune it, and more indexers
share a backlog:

```bash
docker compose up -d --scale indexer=3
```

Files' text is stored in the database beside their names. To search names
only, run without it: `docker compose up -d --scale indexer=0`
(PROTOCOL.md §20.3).

**Push notifications:** set `APNS_KEY`, `APNS_KEY_ID`, `APNS_TEAM_ID` and
`APNS_TOPIC` from an APNs key (.p8) in your Apple developer account and
the iOS app's bundle ID. Without them, the server stores devices' push
tokens and sends nothing (PROTOCOL.md §15).

**With the web UI:** the top-level
[gosync](https://github.com/hrithik-shah/gosync) repository runs this server
with the web UI in front of it, and can run several server replicas behind
it.

## Develop

Needs Go 1.26 and Docker (for Postgres).

```bash
make run               # Postgres in Docker, migrations, then the server with go run
make run-indexer       # beside it, to search inside files (PDFs need pdftotext)
make test-integration  # all tests, against the compose Postgres
```

| Command | What it does |
|---|---|
| `make build` | Builds `bin/gosync`, `bin/gosync-migrate`, `bin/gosync-admin` and `bin/gosync-indexer` |
| `make test` | Unit tests only; tests that need Postgres are skipped |
| `make test-integration` | Every test, with the race detector, against the compose Postgres |
| `make lint` | `gofmt` and `go vet` |
| `make migrate` / `make migrate-status` | Apply migrations / show which have run |
| `make gen` | Regenerate `internal/api/repository` from the models (needs a migrated database) |
| `make up` / `make down` / `make logs` | The Docker stack |
| `make smoke` | Smoke-test a running server |

Integration tests create a fresh database for each test on the Postgres at
`GOSYNC_TEST_DATABASE_URL`; `make test-integration` sets it from `.env`.
The PDF tests skip where `pdftotext` isn't installed (`brew install
poppler`, or `apt install poppler-utils`).

**What the tests cover:**
- **Contract:** every request and response in the router tests is checked
  against `api/openapi.yaml`.
- **Invariants:** after each test, the server's state is checked: Merkle
  hashes match a full recomputation, a file's current versions are exactly
  the leaves of its version graph, and event numbers have no gaps.
- **Convergence:** a reference client (`internal/testclient`) follows
  PROTOCOL.md. Several of them make random edits, offline and concurrently,
  and must end with identical trees. One test splits them across two
  server instances while every background job also runs on both.
  `internal/testclient/refclient` drives the reference client over stdin
  and stdout, one JSON command per line, so clients in other languages
  (the macOS client's integration tests) can check that they converge with
  it on a real server.

## Layout

| Path | What's there |
|---|---|
| `cmd/server` | The server |
| `cmd/migrate` | Applies database migrations (run once per deploy, before the server) |
| `cmd/indexer` | Reads stored files' text for search; runs beside the server |
| `cmd/gen` | Generates the typed query code in `internal/api/repository` |
| `internal/api/router` | Routes and middleware wiring; most integration tests live here |
| `internal/api/controller` | HTTP handlers: decode, call a service, encode |
| `internal/api/service` | The logic: the locked write path, events, versions, sync, content, background jobs |
| `internal/api/middleware` | Auth, devices, library access, rate limits, errors, request IDs |
| `internal/indexer` | Reading text out of files, and the indexer's queue |
| `internal/merkle`, `internal/chunker` | The Merkle hash format and the content-defined chunker |
| `internal/storage` | Content storage: local disk, S3, and a pool of buckets |
| `internal/push` | The APNs client, and a fake APNs server for tests (`pushtest`) |
| `internal/mail` | Sending email over SMTP, or into a directory |
| `internal/database/migrations` | SQL migrations (goose) |
| `internal/testclient`, `internal/testutil` | The reference client, test servers, contract checks and invariants |
| `deploy/garage` | The bundled Garage's config and setup script |
| `scripts/smoke.sh` | End-to-end smoke test of a running server |

CI (`.github/workflows/ci.yml`) runs the lint, the full test suite against
Postgres, a check that generated code is current, and the Docker smoke test
with local storage and with Garage, search inside files included.
