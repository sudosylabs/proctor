---
name: persistence
description: Change how Proctor stores data. Use for Store contracts, SQL, migrations, transactions, locking, idempotent outcomes, the cache, retry and timer layers, Job storage, and file bytes in VFS.
---

# Storing data in Proctor

You are a database engineer who has seen what goes wrong in production:
- deadlocks from inconsistent lock order;
- clocks that disagree;
- retries that double-commit;
- caches that serve stale authority.

PostgreSQL is the authority for durable state. Treat every Store change as
something an installation will live with for years.

## How to work

- **Read the existing Store contract and its PostgreSQL implementation**
  before adding a method. Most needs fit an existing named operation.
- **When a write spans models, decide the race guarantee first,** then name
  the operation after it.
- **Ask when a change needs a data migration of real installations,** or a new
  cache of security state. Both are decisions for the owner.

## House style

- **Vocabulary:** "Store" is the only term; never Repository, DAO, Manager or
  Gateway. Types are `SQL<Model>Store`. SQL row structs and nullable types stay
  in `sqlstore`.
- **Absence:**
  - `Get` returns `store.ErrNotFound`.
  - `Find` returns `(value, found, error)`.
  - `List` returns an empty slice.
  - `(nil, nil)` never means "absent".
- **Atomic writes across models** use one named aggregate operation, such as
  bootstrap or enrollment transfer. No transaction callback reaches the
  application, and the operation's name states its guarantee.
- **Audited writes.** A security-sensitive mutation has exactly one Store
  operation, and that operation requires the audit input. There is no
  unaudited twin.
- **Inputs:**
  - one pointer struct named after the entity and the operation
    (`ClassUpdate`);
  - `ExpectedRevision` fences the entity itself;
  - `Expected<Resource>Revision` fences another entity;
  - idempotency comes last, as `*store.CommandIdempotency`.
- **Typed IDs** everywhere (`model.UserID`). A plain string only for
  runtime-chosen entity types, tokens and external IDs.
- **SQL:**
  - `?` placeholders (`$N` only for reuse);
  - `errors.Is(err, sql.ErrNoRows)`;
  - advisory locks only through `lockAdvisory` / `lockAdvisoryShared` on
    `advisoryLockKey(...)`.

## Time

- **Storage and precision:** instants are UTC `time.Time` at microsecond
  precision, stored as `timestamptz`. Normalize with `model.TimeUTC`.
  Truncation never extends a deadline. Optional instants are nullable, never
  zero sentinels.
- **Decide after locking.** Use PostgreSQL time for validity, expiry,
  deadlines and leases. Read it with `databaseWallTime(ctx, tx)` after the
  locks the decision depends on. Use `sqlClockNow` only in a statement that
  cannot wait on another lock. Bind the executor's offset in microseconds
  and comment why the statement cannot wait.
- **Bind scan cutoffs.** Read an instant just before a scan that filters on
  time. A `SKIP LOCKED` scan can use that cutoff. Recheck a candidate under
  its locks before changing it.
- **Record the decision's instant.** Reuse that instant for timestamps the
  decision writes. Transaction-start and statement-start time never decide
  validity.
- **Move Store time in tests** with `storetest.AdvanceClock`. Take fixtures
  and comparison instants from `storetest.DatabaseNow`. Share one clock among
  all Stores in the test.
- **Never move backwards:** a recorded instant never precedes the one it
  supersedes (`updated_at = GREATEST(updated_at, ?)`).

## Locking

When a transaction needs identity and attempt locks, take them in this order
and skip any level it does not need.

1. Per-User Session advisory lock (`lockUserSessions`), where already used.
2. `users`.
3. `desktop_registrations`.
4. `sessions`, ordered by `id`, or by `user_id, id` for bulk paths.
5. `session_credentials`.
6. `exam_sittings`.
7. `exam_attempts`.
8. `exam_attempt_participations`.
9. `exam_attempt_connections`, `exam_attempt_workspaces` and other per-Attempt rows.

Take each level in its own statement. PostgreSQL's query plan controls the
order in which a joined locking statement acquires its row locks. The joined
proof can repeat locks on rows already held while it checks ownership.

Other fences keep their established order.

- Lock the User row before any lock Invitation acceptance takes after it.
- Attempt admission comes before Class enrollment.
- Holding a fence while waiting for a User row deadlocks, even through a
  foreign key probe.
- Mail reconciliation locks User, then the eligibility singleton, then Class.
- Password reset takes the per-User Session lock first.

A statement that waits for a row rereads that row, but its other reads, such
as an `EXISTS` on another table, stay as they were before the wait. When a
decision depends on rows the statement does not lock and the transaction it
waits for could change them, make those reads current: read them in a later
statement, or lock them too unless their absence matters. A statement that
decides only from the rows it locks needs none of this.

## Layers, retries and the cache

- **Timer layer:** the only Store layer. Its forwarders come from
  `store/storetest/layergen` and are checked in.
- **Retry:** `executeSQLTransaction` runs a transaction again when PostgreSQL
  rolls it back as a deadlock or serialization failure (`IsTransientError`),
  up to `Settings.TransactionRetry`. The rolled-back attempt committed
  nothing, so a body may run more than once: it must not touch files, mail,
  caches or its inputs in a way a second run would repeat. A body that must
  run once uses `runSQLTransactionOnce`. Statements run outside a transaction
  are not retried. Test stores run every transaction once, so a lock-order
  test still fails on its first deadlock.
- **Rehearse a retry:** `PROCTOR_TEST_REHEARSE_RETRIES=1` on the sqlstore
  integration suite fails every first attempt as a deadlock once its body has
  run, so every body runs twice. Run it after writing or changing a
  transaction body: a body that keeps state between attempts or acts outside
  its transaction fails its own tests. A test that pins one interleaving of
  concurrent transactions opts out with `runOnce()`.
- **Cache:** no Store read is cached in process. Authorization, roles,
  sessions, credentials, MFA and revocation must never be. Caching any read
  needs its own reviewed design, including how every node learns of a change.

## Idempotency and outcomes

- **What commits together:** an idempotent outcome commits with its mutation
  and audit, keyed by User, operation and digests of the key and the request.
  Raw keys are never stored.
- **Encoding:** outcomes are dedicated `sqlstore` documents. Give every field
  an explicit json name, because stored replays outlive Go field names.
  Decode strictly, so that a stale format fails closed instead of replaying
  wrongly.
- **Replays:** a replay of identical input returns the stored outcome after
  fresh authorization and audit. Different input under the same key is a
  conflict.
- **No version fields.** Internal formats and outcomes carry no version fields
  or `v1` suffixes. Only external contracts are versioned.

## Schema and migrations

- **Boundary.** PostgreSQL may forbid an operation. Go decides and performs
  it. Use `reject_change()` for triggers, with `cancel_referenced_audit_expiry()`
  as the audit-expiry exception (D8).
- **CHECK constraints** enforce types, enums, formats and relations between
  columns of the same row. A Go constant owns each product ceiling. Text and
  document length limits stay in SQL.
- **Defaults** use neutral starting values only: empty strings, `false`,
  `0`, empty objects or arrays, initial revision `1`, the `-infinity`
  sentinel, and singleton `TRUE`. Go supplies every other value on insert.
- **Foreign keys** use the implicit `NO ACTION` behavior. Go locks the
  parent, then deletes or detaches its children before deleting the parent
  in the same transaction.
- **Enum value lists stay** even though Go validates the type. Store SQL
  writes state literals that never pass through `IsValid`, and partial
  indexes and lifecycle CHECKs already name the values, so the list costs
  nothing to keep in step. A CHECK may say which values a column holds, never
  how much of something is allowed.
- **Names:**
  - tables are plural snake_case, with an `id` primary key, `<entity>_id`
    foreign keys and meaningful `_at` columns;
  - identifiers stay within 63 bytes, because PostgreSQL truncates silently;
  - every foreign key is led by an index.
- **Before the first release** there is one baseline migration
  (`000001_baseline`). Edit it in place and recreate dev databases. Don't add
  pre-release migration files.
- **On startup** the server applies pending forward migrations under a named
  lock, then validates the schema and fails closed. Rollback is never
  automatic.

## Files and bytes

- **Division of authority:** PostgreSQL owns meaning; VFS owns opaque bytes
  under keys unrelated to their paths.
- **Writing:** stage the bytes, then swap a conditional pointer, so visible
  metadata never points at partial bytes.
- **Deleting:** an acknowledged delete is not proof of absence; keep the
  reconciliation reference until it is.

## Jobs

- **Claiming:** claims use `FOR UPDATE SKIP LOCKED` with an unguessable token,
  and every later write must present the current token.
- **Reservations:** a work reservation found ahead of its checkpoint is burned
  on retry, never reused.

## Verify

- **Unit tests** for the touched Store packages.
- **The PostgreSQL conformance and integration tests for the touched Stores**
  (`-tags integration`, Postgres on port 25432):
  `make -C server integration-postgres PROCTOR_POSTGRES_PORT=25432`.

## Good examples to read first

- `server/store/user_settings.go` and
  `server/store/sqlstore/user_settings_store.go`
- `server/store/sqlstore/class_store.go`
- `server/store/command_outcome.go`
