# Architecture

## 1. The Shape

The project is a single Go web service (`cmd/app`) backed by two small internal packages: `internal/storage` for the SQLite database and `internal/version` for build info.

- **How a request flows**: Every HTTP request goes through Go's standard `net/http.ServeMux` router. It sends requests either to the four common contract routes (`GET /health`, `GET /version`, `GET /`, `POST /reset`) or to the shortener routes (`POST /links`, `GET /links`, `GET /links/{code}/stats`, `DELETE /links/{code}`, and `GET /{code}`).

- **The redirect path**: When someone opens `GET /{code}`, the handler calls `storage.GetAndTrackLink`. That runs a single SQL `UPDATE` query to add 1 to `visits`, update `last_visit_at`, and return the original URL, then immediately sends back a `302 Found` redirect with the `Location` header.

- **Stats, listing, and deletion**: `GET /links/{code}/stats` runs a read-only `SELECT` query (`GetLinkStats`), so checking stats never changes the visit count. `GET /links` returns all saved links newest first, and `DELETE /links/{code}` deletes one link and returns `404` if it does not exist.

## 2. The Data

- **What is stored**: A single `links` table in SQLite with columns for `id`, `code`, `url`, `visits`, `last_visit_at`, and `created_at`, plus an index on `code` for fast lookups.

- **Where it lives**: Everything is saved in an SQLite database file on disk set by `DB_PATH` (defaulting to `/data/shortener.db` in Docker and `shortener.db` when running locally).

- **Surviving restarts**: Yes, links and click counts survive restarts. When `/data` is mounted as a Docker volume (`-v $(pwd)/data:/data`), the database stays on disk across container restarts until `POST /reset` is called.

## 3. Three Decisions

1. **Using embedded SQLite (`modernc.org/sqlite`) instead of PostgreSQL**
   - _What I chose_: A pure-Go SQLite driver stored directly on disk.

   - _What I rejected_: Running a separate PostgreSQL container alongside the app.

   - _Why_: Keeping everything inside one static Go binary and one small container is much simpler to deploy and has no extra network overhead.

2. **Counting visits inside the redirect query**
   - _What I chose_: Incrementing `visits` and setting `last_visit_at` in `GetAndTrackLink` right before returning the `302` redirect.

   - _What I rejected_: Counting clicks asynchronously in a background goroutine.

   - _Why_: Stats stay accurate right away on the next `GET /links/{code}/stats` call, and no visits are lost if the container restarts right after a redirect.

3. **Using SQLite WAL mode with a single open connection**
   - _What I chose_: Enabling `journal_mode=WAL`, a 5-second `busy_timeout`, and `SetMaxOpenConns(1)`.

   - _What I rejected_: Default SQLite locking with multiple concurrent connections.

   - _Why_: It prevents `SQLITE_BUSY` database lock errors when two requests arrive at the exact same moment for the same custom code.

## 4. What Is Not Built Yet

All required features for Milestone 1, Milestone 2, and the final specification (`POST /links`, `GET /{code}`, `GET /links`, `GET /links/{code}/stats`, `DELETE /links/{code}`, and the four common routes) are built and tested.
