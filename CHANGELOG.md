# Changelog

All notable changes to this project will be documented in this file.

## Unreleased

### Fixed

- `%s` source formatting now strips only the final extension. A base name with
  earlier dots such as `my.module.go` rendered as `my`; it now renders as
  `my.module`. Names without an extension are kept verbatim.
- `ConcurrentFileWriter` no longer risks indexing past its shard slices if
  `GOMAXPROCS` increases after the writer is created; shard selection now
  defensively maps the runtime P id into the configured shard count.
- File writer tests and benchmarks now use per-test temporary directories instead
  of shared `os.TempDir()` paths, eliminating cross-test interference when suites
  are run concurrently.
- Windows file writers now request the write access rights of `os.OpenFile`
  with `O_APPEND` on current Go releases: `FILE_APPEND_DATA` plus the rest of
  `GENERIC_WRITE` except `FILE_WRITE_DATA`. The `*os.File` returned by
  `NewFileWriter` can call `Sync()` (FlushFileBuffers) while writes stay
  append-only; `GENERIC_WRITE` is not used because it may grant
  `FILE_WRITE_DATA`.
- When the extended-length path retry fails on Windows, the returned
  `*os.PathError` now reports the retry failure as its cause, with the original
  caller path and the first error kept as context, instead of returning the
  initial `ERROR_FILENAME_EXCED_RANGE`.
- A long relative path that qualifies for the extended-length retry is resolved
  before the retry, so a relative path under a UNC working directory is retried
  as `\\?\UNC\server\share\...`.
- When `BufferedFileWriter.Close` encounters both a flush error and a
  file-close error, it reports the close error only after releasing the lock, so
  an internal logger that writes through the same writer cannot deadlock it.
- `ConcurrentFileWriter` no longer logs a permanent aggregate flush error on
  every flush tick. The timer reports the first one once and stops scheduling;
  a tick that follows a synchronous write failure stays silent, because that
  error was already returned to its caller. Later `Write` and `Close` calls keep
  returning the original error.
- `RotatingFileWriter` no longer reports rotation errors through the internal
  logger while holding its lock, so an internal logger that writes through the
  same writer cannot deadlock it. The main rotation error is still returned
  from `Write` unchanged, but the writer no longer logs it as well:
  `Handler.Handle` reports it once, like any other write error, the internal
  logger's own Handlers never report it, and a direct `Write` call outside a
  Handler only gets it returned. Backup rename errors do not
  fail the write; they are queued, at most 256 at a time (more are dropped),
  and the writer's background goroutine reports them after releasing the lock.
  `Close` reports the ones still queued after closing the file. Backup errors
  raised while the background goroutine is reporting, including those of
  rotations caused by an internal logger writing the report through the same
  writer, wait for the next queued backup error or `Close` instead of starting
  another report, so reporting cannot feed itself. If every report rotates
  again (a `maxSize` smaller than one internal log record) and the backup
  failure persists, each later rotation may still report up to 256 queued
  errors. Not covered: a Write error, including a main rotation or buffered
  write error, that a wrapping writer discards before it reaches its caller or
  Handler is not reported; direct Write callers and Handlers are responsible for
  reporting errors they receive. A writer that calls back into a golog Handler
  while holding its own lock must not be the internal logger's writer, because
  it can deadlock as before; an internal logger whose writer forwards records to
  a normal golog logger with a failing writer recurses, but at most 64 reports
  are in flight at once, so the recursion stops instead of overflowing the
  stack (a burst of more than 64 concurrent reports drops the excess); and
  panics or `runtime.Goexit` in writers get no special handling. A schedule
  report callback must not synchronously reenter the same writer's `Close`:
  `Close` waits for schedule to exit and therefore waits for itself. If a
  custom writer calls `runtime.Goexit` while schedule is reporting a batch,
  schedule may terminate after taking the batch, dropping its remaining errors,
  and `Close` waits forever.
- A partial `bufio.Writer` failure that reaches the rotation threshold returns
  the original write error when there is one, and the Handler reports it once.
  The write also cancels the pending timer flush of that failed buffer, so the
  timer cannot report the same latched error again.
- `BufferedFileWriter`, `RotatingFileWriter`, and `TimedRotatingFileWriter`
  now claim a sticky `bufio.Writer` error when `Write` returns it, so their
  timers do not report that error again for the same buffer generation. `Close`
  still returns the error; a later `Handler.Close` may separately report that
  `Close` result.

### Changed

- The logging methods now decide per level whether the source location is
  rendered, so a record whose level is covered only by formatters without a
  `%s`/`%S` directive skips the `Caller()` stack walk, while a level covered by a
  source-rendering handler still captures it. `Caller()` is the dominant cost of
  a discarded log call. `SetDefaultLogger` makes the same per-level choice for
  the package-level `log` functions when it runs, and still captures the
  enabled levels then, so configure the logger, its handlers and formatters
  first and call `SetDefaultLogger` again after changing them. The functions it
  installs now also capture the logger itself: a copied function such as
  `f := log.Info` keeps using that logger after a later `SetDefaultLogger` call,
  including `SetDefaultLogger(nil)`, instead of reading the current default
  logger on each call. Complete all configuration before concurrent logging
  starts.
- The default formatter, timed rotating formatter, and common no-source formatter
  now use direct fast paths instead of the generic `FormatPart` interface loop.
  This removes the default-path overhead introduced by on-demand caller detection:
  on Apple M1 Pro / Go 1.26.3, `BenchmarkDiscardLogger` is ~3% faster and
  `BenchmarkMultiLevels` is ~7% faster than v0.3.0.
- Buffers whose capacity exceeds 64 KiB are no longer returned to `bufPool`, so a
  single oversized record can no longer pin that capacity for the process
  lifetime; normal-sized buffers are still pooled.
- `Record.message` and `Record.file` are now cleared before the record is
  returned to `recordPool` (extending the existing `r.args = nil`), so a pooled
  record no longer pins the previous message or file name in memory.
- The `uintBytes2` / `uintBytes4` / `uintBytes` digit tables now point into three
  contiguous backing arrays instead of ~1200 individually heap-allocated slices,
  improving cache locality and reducing the number of GC-scanned objects. The
  rendered bytes are identical.
- `ConcurrentFileWriter` now allocates shard buffers on first write instead of
  preallocating one `bufferSize` buffer per shard, and each shard's capacity is
  `bufferSize/GOMAXPROCS` (floored at 4 KiB) so the total reserved memory stays
  ~`bufferSize` regardless of core count. Closed writers also release their shard
  buffers.
- File writer constructors now create new log files with mode `0600` instead of
  `0644` on the Unix implementation used by every GOOS with the `unix` build
  tag (Linux, macOS, the BSDs, Solaris, illumos, AIX, Android and iOS); the
  process umask may narrow that further. On Windows the file is created without
  an explicit ACL and inherits the ACL of its parent directory. Existing files
  keep their permissions on every platform.
- File writer constructors now reject a symbolic link in the final path
  component as part of the open: the Unix implementation uses `O_NOFOLLOW`;
  Windows opens with `FILE_FLAG_OPEN_REPARSE_POINT` and rejects a symbolic link,
  junction or other reparse point on the returned handle. Symbolic links in
  parent directories are still followed, and rotation reopens through the same
  check. Device aliases that are symbolic links, such as `/dev/stdout` and
  `/dev/stderr` on Linux and macOS, are rejected too; use `NewStdoutWriter` or
  `NewStderrWriter` for the standard streams. Every other GOOS (for example
  plan9, js/wasm and wasip1) uses the fail-closed implementation and returns
  `ErrUnsupportedPlatform` after their pre-open argument checks pass.
- `ConcurrentFileWriter` now bounds the bytes queued in its shard buffers. Each
  shard may hold at most its per-shard budget, the configured buffer size
  divided by the number of shards (floored at 4 KiB), so the total is bounded by
  shards × per-shard budget. A shard buffer is allocated with that capacity and
  never grows. The budget is checked under the shard's own lock, so the write
  path takes no global lock. When a record does not fit in its shard, `Write`
  drains all shards synchronously and blocks instead of dropping records; a
  record larger than the per-shard budget is written directly after the drain.
- `ConcurrentFileWriter.Close` now stops accepting writes, drains the shard
  buffers, flushes, and only then closes the file. When `Close` returns nil,
  every `Write` that returned success is in the file; if the aggregate buffer
  failed, `Close` returns that error instead. A `Write` that starts after
  `Close` returns `os.ErrClosed`, and so does one that is waiting to drain a
  full shard when `Close` starts: `Close` wakes it without waiting for I/O
  already in progress. Concurrent or repeated calls are serialised and return
  the first result.

### Added

- `Formatter.NeedsCaller()` and `Logger.NeedsCaller()` report whether the source
  location is rendered (i.e. whether `Caller()` is needed).
- `Logger.NeedsCallerFor(level)` reports whether a record of that level has its
  source file and line rendered by at least one handler, so a mixed logger can
  skip `Caller()` only for the levels without a source-rendering handler.
- `ErrUnsupportedPlatform` is returned by the file writer constructors on GOOS
  targets that are neither Unix nor Windows, after their pre-open argument
  checks pass.
- `BenchmarkDiscardLoggerNoSource` measures the logging hot path on a format
  without a source directive, as a control for `BenchmarkDiscardLogger`.
- CI gained a `lint` job that runs `gofmt`, `go vet`, and `staticcheck`.

## v0.3.0

### Fixed

- `FastTimer` is now race-free: snapshots are stored in `atomic.Pointer`, eliminating
  the torn read at the day boundary that previously caused mismatched date/time pairs
  (the README "behavior #3" example no longer occurs).
- `StopFastTimer` now waits for any in-flight background update before returning, so
  stopping the timer cannot republish a cached snapshot after it has been cleared or
  race with an immediate restart.
- `Formatter.appendBytes` now merges with a preceding `*ByteFormatPart` instead of
  appending a separate `*BytesFormatPart`. Format strings of the form
  `directive + single-character literal + unknown directive` (e.g. `"%lx%da"`)
  reach this path, which earlier comments incorrectly claimed was unreachable.
  Output is unchanged; the formatter just emits one fewer `Write` call per record.

### Changed

- Module bumped from `go 1.16` to `go 1.19`. The new floor lets the package use
  `atomic.Bool` / `atomic.Pointer` for race-safe internal state.
- `FastTimer` is now built on `atomic.Pointer[snapshot]`. The hot read path costs a
  single atomic load with no measurable per-call regression on either x86_64 or
  Apple Silicon (`DiscardLogger` benchmarks unchanged within noise).
- `ConcurrentFileWriter.closed` is now `atomic.Bool` instead of a `uint32` accessed
  via `atomic.LoadUint32` / `atomic.StoreUint32`.
- All test files now run with `-race` enabled. The historical `//go:build !race`
  guard on `log_test.go` and `log/log_test.go` has been removed.
- Buffered writer constructors share a single internal helper
  (`initBufferedFileWriter`), removing ~30 lines of duplicated initialisation across
  `BufferedFileWriter`, `RotatingFileWriter`, and `TimedRotatingFileWriter`.
- `BufferedFileWriter.Close` now waits for its scheduling goroutine to exit before
  performing the final flush, matching the behaviour of `ConcurrentFileWriter.Close`.
  Concurrent calls are serialised via `sync.Once`.
- `TimedRotatingFileWriter.schedule` collapses its previous two-phase loop with
  `updateLoop` / `flushLoop` labels into a single `select`, with the same observable
  behaviour (writers rate-limit notifications via `w.updated`).
- `Formatter.findParts` is now iterative.
- `log/log.go` `SetDefaultLogger`, `SetLogFunc`, and `SetLogfFunc` now dispatch
  through `[5]*func` indexed by `Level`, eliminating the previous nested switches.
- `isTimedRotatingFile` rewritten as a single digit/suffix check; previous
  per-character switch (~80 lines) reduced to ~20.
- `utils.go` split into `conv.go` (numeric tables / `writeUintToBuf`),
  `caller.go` (`Caller` + `frameCache` + `runtime.callers` linkname), and
  `timer.go` (`FastTimer` + `now`); `recordPool` and `bufPool` moved next to
  the types that consume them.
- `uintBytes` is now indexed directly by value (`uintBytes[x]` instead of
  `uintBytes[x-2]`); `uintBytes4` extended from 1970-2038 to 1970-2099 (~5 KB
  total table size) so reasonable future timestamps stay on the fast path.
- All `io/ioutil` usages replaced with their `os` equivalents (`os.ReadFile` /
  `os.WriteFile`).

### Added

- `BenchmarkCallerRuntimeCallers` benchmarks the public `runtime.Callers` against the
  linkname'd `Caller`, providing a regression guard for the linkname optimisation.
  Current measurements (Apple M1 Pro): linkname is ~44% faster and zero-alloc, vs.
  ~237 ns/op + 248 B/op + 2 allocs/op for the supported API.
- Comments on `runtime_procPin` / `runtime_procUnpin` and the `callers` linkname
  document why each is necessary and what to do if a future Go version blocks them
  (Go 1.23+ `-checklinkname=0` flag, or fall back to the supported API at the
  documented performance cost).

## v0.2.0

### Fixed

- Avoid panics when formatting years outside the cached `1970-2038` range.
- Avoid panics when formatting records with invalid log levels.
- Avoid panics when creating a handler with a nil formatter; `DefaultFormatter` is used instead.
- Make `BufferedFileWriter.Close` and `ConcurrentFileWriter.Close` idempotent.
- Return `os.ErrClosed` instead of panicking when writing to closed buffered, rotating, or timed rotating file writers.
- Ignore missing old backup files during size-based rotation.
- Prevent timed rotation purge from deleting unrelated files with the same path prefix.
- Make `StartFastTimer` and `StopFastTimer` idempotent.

### Changed

- `ConsoleWriter.Close` and `DiscardWriter.Close` are now no-op operations, so repeated closes and later accidental writes do not panic due to nil internal fields.
- Clarified that logger configuration should be completed before concurrent logging starts.
- Clarified that the fast timer is not race-free.
- Updated CI to test newer Go versions and run race tests for all packages.
- Replace `fastUint2DynamicBytes` with `writeUintToBuf` that writes line numbers directly into the buffer, eliminating heap allocation for line numbers > 1000.
- Set `r.args = nil` before returning `Record` to pool, reducing GC pressure by preventing pooled objects from retaining external references.

## v0.1.0

- Initial public version baseline.
