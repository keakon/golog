# golog
[![GoDoc](https://pkg.go.dev/badge/github.com/keakon/golog)](https://pkg.go.dev/github.com/keakon/golog)
[![Build Status](https://github.com/keakon/golog/actions/workflows/go.yml/badge.svg)](https://github.com/keakon/golog/actions)
[![Go Report Card](https://goreportcard.com/badge/github.com/keakon/golog)](https://goreportcard.com/report/github.com/keakon/golog)
[![codecov](https://codecov.io/gh/keakon/golog/branch/master/graph/badge.svg?token=dmE2GC9in2)](https://codecov.io/gh/keakon/golog)

## Features

1. Unstructured
2. Leveled
3. With caller (file path / name and line number)
4. Customizable output format
5. Rotating by size, date or hour
6. Cross platform, tested on Linux, macOS and Windows
7. No 3rd party dependency
8. Fast
9. Thread safe when logger configuration is completed before concurrent logging starts

## Installation

```
go get -u github.com/keakon/golog
```

## Examples

### Logging to console

```go
package main

import (
    "github.com/keakon/golog"
    "github.com/keakon/golog/log"
)

func main() {
    l := golog.NewStdoutLogger()
    defer l.Close()

    l.Infof("hello %d", 1)

    log.SetDefaultLogger(l)
    test()
}

func test() {
    log.Infof("hello %d", 2)
}
```

### Logging to file

```go
func main() {
    w, err := golog.NewBufferedFileWriter("test.log")
    if err != nil {
        panic(err)
    }
    l := golog.NewLoggerWithWriter(w)
    defer l.Close()

    l.Infof("hello world")
}
```

### Rotating

```go
func main() {
    w, err := golog.NewTimedRotatingFileWriter("test", golog.RotateByDate, 30)
    if err != nil {
        panic(err)
    }
    l := golog.NewLoggerWithWriter(w)
    defer l.Close()

    l.Infof("hello world")
}
```

### Formatting

```go
func main() {
    w := golog.NewStdoutWriter()

    f := golog.ParseFormat("[%l %D %T %S] %m")
    h := golog.NewHandler(golog.InfoLevel, f)
    h.AddWriter(w)

    l := golog.NewLogger(golog.InfoLevel)
    l.AddHandler(h)
    defer l.Close()

    l.Infof("hello world")
}
```

Check [document](https://pkg.go.dev/github.com/keakon/golog#Formatter.Format) for more format directives.

### Fast timer

```go
func main() {
    golog.StartFastTimer()
    defer golog.StopFastTimer()

    l := golog.NewStdoutLogger()
    defer l.Close()

    l.Infof("hello world")
}
```

In this sample, `DiscardLogger` measured 234.45 ns/op with the fast timer and `DiscardLoggerWithoutTimer` measured 314.45 ns/op, a 25% difference. These sequential benchmark results were collected on a shared host under uncontrolled load, so the difference cannot be attributed to `FastTimer`; the benchmarks can be rerun when the load is lower. The timer is race-safe, with these timing characteristics:
1. The timer updates every 1 second, so the logging time can be at most 1 second behind the real time.
2. Concurrent readers may observe adjacent snapshots within a few milliseconds of an update, so concurrent logging messages can temporarily differ by 1 second. eg:
```
[I 2021-09-13 14:31:25 log_test:206] test
[I 2021-09-13 14:31:24 log_test:206] test
[I 2021-09-13 14:31:25 log_test:206] test
```

### ConcurrentFileWriter *(experimental)*


```go
func main() {
    w, err := golog.NewConcurrentFileWriter("test.log")
    if err != nil {
        panic(err)
    }
    l := golog.NewLoggerWithWriter(w)
    defer l.Close()

    l.Infof("hello world")
}
```

The `ConcurrentFileWriter` is designed for high concurrency applications.
See [Benchmarks](#benchmarks) for the measurements. The file-writer benchmarks use different buffer sizes, so they are not a controlled head-to-head comparison.
**Note**: The order of logging records from different cpu cores within each 0.1 second is random.

## Notes

`Logger.Close`, `Handler.Close`, `BufferedFileWriter.Close`, and `ConcurrentFileWriter.Close` are idempotent. Writing to a closed file writer returns `os.ErrClosed`.

`ConsoleWriter.Close` and `DiscardWriter.Close` are no-op operations because they do not own an operating-system resource that should be closed by this package.

Configure loggers, handlers, and the package-level default logger before starting concurrent logging. For package-level logging, finish configuring the logger, all handlers, and their formatters before calling `log.SetDefaultLogger`; concurrent logging is safe after configuration is complete.

`SetDefaultLogger` builds package-level `log` functions from the logger's enabled levels and per-level caller requirements at that moment. This avoids checking the logger's enabled level and caller requirement on every package-level call, work identified in profiling and benchmarks as hot-path cost. A level disabled when `SetDefaultLogger` runs stays a no-op if a later `AddHandler` lowers the logger's minimum level. A source handler added later receives `???` rather than a caller captured by the package-level function. Call `SetDefaultLogger` again after configuration changes if the package-level functions must reflect them. Each generated function closes over that logger: copying `f := log.Info` preserves that logger even after a later `SetDefaultLogger` changes the package-level function variables. `SetDefaultLogger(nil)` sets the package-level variables to no-ops but does not change previously copied functions. Call `log.SetLogFunc` and `log.SetLogfFunc` after `SetDefaultLogger`; the next call to `SetDefaultLogger` replaces the functions they installed.

### Untrusted log content

The formatter writes message bytes and source names as provided, without escaping or validating newline, control, or invalid UTF-8 bytes. Newlines can make one message or source field appear as multiple log records, and terminal escape or control sequences can alter terminal or log viewer display. If the destination requires safe presentation, sanitize untrusted message and source values in the caller. The package does not escape them itself because an escaping pass over every record measured about 5% slower in `DiscardLogger` and 9% slower in `MultiLevels`.

### Log files

On every GOOS that satisfies Go's `unix` build tag (Linux, macOS, the BSDs, Solaris, illumos, AIX, Android and iOS), every file writer creates a log file with mode `0600`; the process umask may narrow that further, but it cannot widen it. On Windows the file is created without an explicit ACL, so it inherits the ACL of its parent directory: protect that directory or set the ACL your deployment needs. An existing file keeps its permissions on every platform, because the package never calls `chmod` or changes an ACL; add your own permissions step if a log collector has to read the file.

On Windows the first open attempt uses the path exactly as the caller passed it, so the normal Win32 translation still applies: a trailing dot or space in the file name reaches the normalized name, just like with `os.OpenFile`. A path above the default 260 character limit is retried once in the extended-length `\\?\` form, but only when the open fails with `ERROR_FILENAME_EXCED_RANGE` and no component of the path ends with a dot or a space: the extended form takes names literally, so converting such a path could reach a different file. The conversion resolves the path to absolute form first, so a long relative path under a UNC working directory is retried as `\\?\UNC\server\share\...`. Every other failure is final, including a system that reports an over-long path with another error code; a caller that needs such a path can pass an absolute extended-length path explicitly and accept that it is taken literally.

`NewFileWriter` returns the opened `*os.File`. On Windows that file is wrapped with `os.NewFile`, so it does not carry `os.OpenFile`'s append-mode flag: `WriteAt([]byte{}, off)` with `off > 0` returns `(0, nil)` instead of the error `WriteAt` returns on a file opened by `os.OpenFile` with `os.O_APPEND`. This is a compatibility limitation of the returned file and says nothing about non-empty `WriteAt` calls.

The final path component must not be a symbolic link. The Unix implementation rejects it in the `O_NOFOLLOW` open; Windows opens the final component with `FILE_FLAG_OPEN_REPARSE_POINT` and rejects the handle when it is a symbolic link, junction or another reparse point. Either way the decision is made on the handle the writer actually uses, so it cannot be raced by swapping the path between a check and the open. Rotation reopens the log file through the same helper, so rotated files get the same mode and the same check. Symbolic links in parent directories are still followed: the check covers the log file itself.

This also rejects device aliases that are symbolic links, such as `/dev/stdout` and `/dev/stderr` on Linux and macOS. Use `NewStdoutWriter` or `NewStderrWriter` to log to the standard streams.

Every other GOOS target except Windows (for example plan9, js/wasm and wasip1) uses a fail-closed implementation: rather than open a path whose final component is not checked atomically, the file writer constructors return `ErrUnsupportedPlatform`. Their argument checks that run before the file open still come first, so an invalid `maxSize`, `backupCount` or `rotateDuration` is reported instead of `ErrUnsupportedPlatform`.

### Backpressure

A `ConcurrentFileWriter` gives each of its shards (one per P, counted by `GOMAXPROCS` when the writer is created) a budget of the configured buffer size divided by the number of shards, but at least 4 KiB, so at most shards × per-shard budget bytes of records wait in the shard buffers: about the buffer size, or shards × 4 KiB when the buffer size is small. A `Write` appends to the shard of the P it runs on while holding only that shard's lock. When its record does not fit in that shard, it drains all shards itself and blocks for the duration of that drain instead of dropping records, so logging slows down to the disk speed. A single record larger than the per-shard budget is written straight to the file after the pending records have been drained. `Close` wakes a `Write` that is waiting to drain, and that call returns `os.ErrClosed`; when `Close` returns nil, every `Write` that already returned success is in the file, and I/O already in progress still completes. If writing to the file failed, `Close` returns that error and the records that could not be written are dropped.

## Benchmarks

### Platform

go1.27.5 darwin/arm64
cpu: Apple M1 Pro
GOMAXPROCS: 10

Command:

```
go test -run '^$' -bench . -benchmem -count=6 ./log
```

### Result

Samples were collected on a shared host. Time/op shows the median of six runs; the range in parentheses is the minimum and maximum. Parallel results vary with host load.

| Name | Time/op (median, range) | Alloc/op | Allocs/op |
| :--- | :---: | :---: | :---: |
| DiscardLogger | 239.65 ns (238.3–240.8) | 0B | 0 |
| DiscardLoggerNoSource | 78.48 ns (78.42–78.63) | 0B | 0 |
| MixedLevelCaller | 81.08 ns (80.94–81.41) | 0B | 0 |
| DiscardLoggerParallel | 36.735 ns (34.98–41.50) | 0B | 0 |
| DiscardLoggerWithArgs | 325.85 ns (325.6–327.4) | 40B | 2 |
| DiscardLoggerWithArgsParallel | 73.72 ns (72.66–75.86) | 40B | 2 |
| DiscardLoggerWithoutTimer | 317.15 ns (312.9–318.4) | 0B | 0 |
| DiscardLoggerWithoutTimerParallel | 52.46 ns (50.93–58.91) | 0B | 0 |
| NopLog | 0.97845 ns (0.9748–0.9821) | 0B | 0 |
| NopLogParallel | 0.2787 ns (0.2758–0.2833) | 0B | 0 |
| MultiLevels | 1.452 µs (1.443–1.472) | 0B | 0 |
| MultiLevelsParallel | 217.7 ns (203.8–233.1) | 0B | 0 |
| BufferedFileLogger | 239.3 ns (229.1–258.6) | 0B | 0 |
| BufferedFileLoggerParallel | 314.9 ns (310.4–337.1) | 0B | 0 |
| ConcurrentFileLogger | 242.55 ns (238.6–248.9) | 0B | 0 |
| ConcurrentFileLoggerParallel | 50.73 ns (48.43–53.69) | 0B | 0 |

* DiscardLogger: writes logs to `io.Discard`
* DiscardLoggerNoSource: same as above but using a format without caller (`%s`/`%S`)
* MixedLevelCaller: an Info handler without caller and an Error handler with caller; measures the Info path
* DiscardLoggerWithArgs: same as DiscardLogger but formats `Infof("count=%d name=%s", i, "test")`
* DiscardLoggerWithoutTimer: same as DiscardLogger but without fast timer
* NopLog: skips logs with lower level than the logger or handler
* MultiLevels: calls all five levels per iteration with one handler per level. The logger filters out Debug and Info, so it records only Warn, Error and Crit.
* BufferedFileLogger: writes logs to a disk file
* ConcurrentFileLogger: writes logs to a disk file with `ConcurrentFileWriter`
* `BufferedFileLogger` uses its default 4 MiB buffer; `ConcurrentFileLogger` uses an 8 MiB buffer

Where the formatter includes a source directive, the record contains the level, time, caller and message. This is an example output of `DiscardLogger`:

```
[I 2018-11-20 17:05:37 log_test:118] test
```
