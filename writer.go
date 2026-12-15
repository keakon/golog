package golog

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

const (
	defaultBufferSize = 1024 * 1024 * 4
	// minShardBufferSize is the floor for a ConcurrentFileWriter's per-shard
	// buffer capacity. Each shard preallocates bufferSize/cpuCount so the total
	// reserved across all shards stays ~bufferSize regardless of core count, but
	// it never drops below this floor (which also bounds how often a hot shard's
	// bytes.Buffer has to grow within a flush interval).
	minShardBufferSize = 4 * 1024

	fileFlag      = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	fileMode      = 0600
	flushDuration = time.Millisecond * 100

	rotateByDateFormat = "-20060102.log"   // -YYYYmmdd.log
	rotateByHourFormat = "-2006010215.log" // -YYYYmmddHH.log
)

// ErrUnsupportedPlatform is returned by the file writer constructors after
// their arguments have been validated, when this package's openLogFile
// implementation cannot reject a symbolic link as part of the open itself. The
// constructors fail closed instead of using a separate pre-open check.
var ErrUnsupportedPlatform = errors.New("golog: file log writers are not supported on this platform")

// RotateDuration specifies rotate duration type, should be either RotateByDate or RotateByHour.
type RotateDuration uint8

const (
	// RotateByDate set the log file to be rotated each day.
	RotateByDate RotateDuration = iota
	// RotateByHour set the log file to be rotated each hour.
	RotateByHour
)

// DiscardWriter is a WriteCloser which write everything to devNull
type DiscardWriter struct {
	io.Writer
}

// NewDiscardWriter creates a new DiscardWriter.
func NewDiscardWriter() *DiscardWriter {
	return &DiscardWriter{Writer: io.Discard}
}

// Close does nothing.
func (w *DiscardWriter) Close() error {
	return nil
}

// A ConsoleWriter is a writer which should not be actually closed.
type ConsoleWriter struct {
	*os.File // faster than io.Writer
}

// NewConsoleWriter creates a new ConsoleWriter.
func NewConsoleWriter(f *os.File) *ConsoleWriter {
	return &ConsoleWriter{File: f}
}

// NewStdoutWriter creates a new stdout writer.
func NewStdoutWriter() *ConsoleWriter {
	return NewConsoleWriter(os.Stdout)
}

// NewStderrWriter creates a new stderr writer.
func NewStderrWriter() *ConsoleWriter {
	return NewConsoleWriter(os.Stderr)
}

// Close does nothing.
func (w *ConsoleWriter) Close() error {
	return nil
}

// NewFileWriter creates a FileWriter by its path.
func NewFileWriter(path string) (*os.File, error) {
	return openLogFile(path)
}

type bufferedFileWriter struct {
	file       *os.File
	buffer     *bufio.Writer
	bufferSize uint32
}

type BufferedFileWriterOption func(*bufferedFileWriter)

// BufferSize sets the buffer size.
func BufferSize(size uint32) BufferedFileWriterOption {
	return func(w *bufferedFileWriter) {
		if size >= 1024 {
			w.bufferSize = size
		}
	}
}

// A BufferedFileWriter is a buffered file writer.
// The written bytes will be flushed to the log file every 0.1 second,
// or when reaching the buffer capacity (4 MB).
type BufferedFileWriter struct {
	bufferedFileWriter
	lock        sync.Mutex
	stopChan    chan struct{}
	stoppedChan chan struct{}
	updateChan  chan struct{}
	closeOnce   sync.Once
	closeErr    error
	updated     bool
	// bufferErrClaimed is guarded by lock and applies to the current buffer
	// generation. It prevents a sticky buffer error from being reported again
	// after Write returned it or another asynchronous path reported it.
	bufferErrClaimed bool
}

// initBufferedFileWriter populates the embedded BufferedFileWriter inside any of the
// three buffered-file writer variants (BufferedFileWriter, RotatingFileWriter,
// TimedRotatingFileWriter). It centralises the common boilerplate so the constructors
// only need to declare their own outer fields.
func initBufferedFileWriter(w *BufferedFileWriter, f *os.File, options []BufferedFileWriterOption) {
	w.file = f
	w.bufferSize = defaultBufferSize
	w.updateChan = make(chan struct{}, 1)
	w.stopChan = make(chan struct{})
	w.stoppedChan = make(chan struct{})

	for _, option := range options {
		option(&w.bufferedFileWriter)
	}
	w.buffer = bufio.NewWriterSize(f, int(w.bufferSize))
}

// NewBufferedFileWriter creates a new BufferedFileWriter.
func NewBufferedFileWriter(path string, options ...BufferedFileWriterOption) (*BufferedFileWriter, error) {
	f, err := openLogFile(path)
	if err != nil {
		return nil, err
	}
	w := &BufferedFileWriter{}
	initBufferedFileWriter(w, f, options)
	go w.schedule()
	return w, nil
}

// schedule runs in its own goroutine and flushes the buffer 100ms after the most
// recent write. The single-select form is equivalent to the older "wait-for-update,
// then wait-for-flush" two-phase loop because BufferedFileWriter.Write rate-limits
// updateChan to one notification per flush cycle (controlled by w.updated).
func (w *BufferedFileWriter) schedule() {
	timer := time.NewTimer(flushDuration)
	stopTimer(timer) // start dormant; only fire after the first update

	for {
		select {
		case <-w.updateChan:
			stopTimer(timer)
			timer.Reset(flushDuration)
		case <-timer.C:
			if err := w.flushOnTimer(); err != nil {
				logError(err)
			}
		case <-w.stopChan:
			stopTimer(timer)
			close(w.stoppedChan)
			return
		}
	}
}

// flushOnTimer flushes the buffer for a flush timer tick if a Write added data
// since the last flush. It returns the flush error only when no Write or other
// timer has claimed the sticky error of the current buffer generation, and
// claims it; the schedule goroutine reports the returned error after the lock
// is released.
func (w *BufferedFileWriter) flushOnTimer() error {
	w.lock.Lock()
	defer w.lock.Unlock()
	if w.file == nil || !w.updated { // closed, or nothing new to flush
		return nil
	}
	w.updated = false
	err := w.buffer.Flush()
	if err == nil || w.bufferErrClaimed {
		return nil
	}
	w.bufferErrClaimed = true
	return err
}

// Write writes a byte slice to the buffer.
func (w *BufferedFileWriter) Write(p []byte) (n int, err error) {
	w.lock.Lock()
	if w.file == nil {
		w.lock.Unlock()
		return 0, os.ErrClosed
	}
	n, err = w.buffer.Write(p)
	if err != nil {
		w.updated = false
		w.bufferErrClaimed = true
		w.lock.Unlock()
	} else if !w.updated && n > 0 && w.buffer.Buffered() > 0 { // checks w.updated to prevent notifying w.updateChan twice
		w.updated = true
		w.lock.Unlock()

		select { // ignores if blocked
		case w.updateChan <- struct{}{}:
		default:
		}
	} else {
		w.lock.Unlock()
	}
	return
}

// Close flushes the buffer, then closes the file writer. Idempotent.
//
// Concurrent Close calls are serialised: the first one stops the schedule goroutine,
// flushes the remaining buffer, and closes the file; subsequent calls return the
// recorded result without re-running the close path.
func (w *BufferedFileWriter) Close() error {
	w.closeOnce.Do(func() {
		close(w.stopChan)
		<-w.stoppedChan // wait for schedule() to exit so it cannot race with the final flush

		w.lock.Lock()
		if w.file == nil {
			w.lock.Unlock()
			return
		}
		err := w.buffer.Flush()
		w.buffer = nil
		closeErr := w.file.Close()
		w.file = nil
		w.lock.Unlock()

		// Logging must happen after unlocking: the internal logger may write
		// through this same writer. The flush error is the primary one and is
		// returned for the caller to report; the file-close error is secondary
		// and is reported here exactly once, because closeOnce keeps this path
		// single-shot.
		if err == nil {
			err = closeErr
		} else if closeErr != nil {
			logError(closeErr)
		}
		w.closeErr = err
	})
	return w.closeErr
}

// maxPendingBackupErrors bounds the backup rename errors a RotatingFileWriter
// keeps for its schedule goroutine to report. Reporting is best effort: errors
// that arrive while this many are already pending are dropped.
const maxPendingBackupErrors = 256

// A RotatingFileWriter is a buffered file writer which will rotate before reaching its maxSize.
// An exception is when a record is larger than maxSize, it won't be separated into 2 files.
// It keeps at most backupCount backups.
type RotatingFileWriter struct {
	BufferedFileWriter
	path    string
	pos     uint64
	maxSize uint64
	// backupErrs holds backup rename errors waiting to be reported by
	// schedule() or Close(); reportingBackupErrs is set while schedule() reports
	// a batch. Both are guarded by lock.
	backupErrs          []error
	backupErrChan       chan struct{} // wakes schedule() to report backupErrs
	reportingBackupErrs bool
	backupCount         uint8
}

// NewRotatingFileWriter creates a new RotatingFileWriter.
func NewRotatingFileWriter(path string, maxSize uint64, backupCount uint8, options ...BufferedFileWriterOption) (*RotatingFileWriter, error) {
	if maxSize == 0 {
		return nil, errors.New("maxSize cannot be 0")
	}

	if backupCount == 0 {
		return nil, errors.New("backupCount cannot be 0")
	}

	f, err := openLogFile(path)
	if err != nil {
		return nil, err
	}

	stat, err := f.Stat()
	if err != nil {
		if e := f.Close(); e != nil {
			logError(e)
		}
		return nil, err
	}

	w := &RotatingFileWriter{
		path:          path,
		pos:           uint64(stat.Size()),
		maxSize:       maxSize,
		backupCount:   backupCount,
		backupErrChan: make(chan struct{}, 1),
	}
	initBufferedFileWriter(&w.BufferedFileWriter, f, options)
	go w.schedule()
	return w, nil
}

// schedule mirrors BufferedFileWriter.schedule and also reports the backup
// rename errors queued by Write.
func (w *RotatingFileWriter) schedule() {
	timer := time.NewTimer(flushDuration)
	stopTimer(timer)

	for {
		select {
		case <-w.updateChan:
			stopTimer(timer)
			timer.Reset(flushDuration)
		case <-timer.C:
			if err := w.flushOnTimer(); err != nil {
				logError(err)
			}
		case <-w.backupErrChan:
			w.reportBackupErrs()
		case <-w.stopChan:
			stopTimer(timer)
			close(w.stoppedChan)
			return
		}
	}
}

// queueBackupErrs records backup rename errors for schedule() to report. It
// must be called with w.lock held, so it must not report them itself: the
// internal logger may write through this writer. Errors beyond
// maxPendingBackupErrors are dropped.
//
// schedule() is not woken while it is reporting a batch. The internal logger
// may write the report through this writer, and that write may rotate and
// fail a backup move again; waking schedule() for it would let one rotation
// feed reports forever. Errors queued during a report therefore wait for the
// next Write that queues a backup error, or for Close. If every report rotates
// again and the backup failure persists, each such wake-up reports the previous
// batch plus the new error, so a batch can grow up to maxPendingBackupErrors.
func (w *RotatingFileWriter) queueBackupErrs(errs []error) {
	room := maxPendingBackupErrors - len(w.backupErrs)
	if len(errs) > room {
		errs = errs[:room]
	}
	w.backupErrs = append(w.backupErrs, errs...)
	if !w.reportingBackupErrs {
		select { // a pending wake-up already covers these errors
		case w.backupErrChan <- struct{}{}:
		default:
		}
	}
}

// takeBackupErrs removes and returns the pending backup rename errors. It must
// be called with w.lock held.
func (w *RotatingFileWriter) takeBackupErrs() []error {
	errs := w.backupErrs
	w.backupErrs = nil
	return errs
}

// reportBackupErrs reports one batch of pending backup rename errors after
// releasing w.lock. It runs on the schedule goroutine.
func (w *RotatingFileWriter) reportBackupErrs() {
	w.lock.Lock()
	errs := w.takeBackupErrs()
	if len(errs) == 0 {
		w.lock.Unlock()
		return
	}
	w.reportingBackupErrs = true
	w.lock.Unlock()

	for _, err := range errs {
		logError(err)
	}

	w.lock.Lock()
	w.reportingBackupErrs = false
	w.lock.Unlock()
}

// Write writes a byte slice to the buffer and rotates if reaching its maxSize.
//
// Write never reports an error through the internal logger. The main rotation
// error is returned unchanged unless the buffered write already failed, and the
// calling Handler reports it. Backup rename errors do not fail the write; they
// are queued and reported asynchronously by the schedule goroutine, or by
// Close, after the lock is released.
//
// An internal logger may write through this writer during ordinary write-through
// reporting after the writer lock is released. Its Handler never reports the
// errors its writes return, and after a main rotation error the writer cannot
// rotate again: later writes return os.ErrClosed, or the latched error of the
// failed buffer, without rotating. A schedule report callback must not
// synchronously call this writer's Close, because Close waits for the schedule
// goroutine itself. Backup errors come only from a rotation, at most
// backupCount-1 per rotation, and at most maxPendingBackupErrors wait at a time;
// schedule() reports one batch per wake-up and is not woken by the rotations its
// own reports cause (see queueBackupErrs). Each wake-up therefore comes from a
// Write that queued a backup error while no report was running, and Close
// reports what is left after closing the file, when the internal logger's
// writes can no longer rotate.
func (w *RotatingFileWriter) Write(p []byte) (n int, err error) {
	w.lock.Lock()
	if w.file == nil {
		w.lock.Unlock()
		return 0, os.ErrClosed
	}

	n, err = w.buffer.Write(p)
	var rotateErr error
	if n > 0 {
		w.pos += uint64(n)

		if w.pos >= w.maxSize {
			var backupErrs []error
			backupErrs, rotateErr = w.rotate()
			if len(backupErrs) > 0 {
				w.queueBackupErrs(backupErrs)
			}
			if rotateErr != nil {
				// A timer armed before this write must not flush and report a
				// latched buffer error a second time.
				w.updated = false
			}
		} else if err == nil && !w.updated && w.buffer.Buffered() > 0 {
			w.updated = true

			select { // ignores if blocked
			case w.updateChan <- struct{}{}:
			default:
			}
		}
	}
	if err != nil {
		// The synchronous buffered write error is returned to the caller; do
		// not leave a pending timer flush to report the same latched error
		// again.
		w.updated = false
		w.bufferErrClaimed = true
	}
	w.lock.Unlock()

	if rotateErr != nil && err == nil { // don't shadow the Write() error
		err = rotateErr
	}
	return
}

// Close flushes the buffer and closes the file like BufferedFileWriter.Close,
// then reports the backup rename errors that schedule() has not reported. The
// file is closed first, so an internal logger writing through this writer gets
// os.ErrClosed instead of rotating again.
//
// A schedule report callback must not synchronously call Close on this writer:
// Close waits for the schedule goroutine to exit, so the callback waits for
// itself. If a custom writer calls runtime.Goexit while schedule is reporting,
// the schedule goroutine may terminate after taking a batch, discarding the
// batch's remaining errors; Close then waits forever for that goroutine.
func (w *RotatingFileWriter) Close() error {
	err := w.BufferedFileWriter.Close() // also waits for schedule() to exit

	w.lock.Lock()
	errs := w.takeBackupErrs()
	w.lock.Unlock()
	for _, e := range errs {
		logError(e)
	}
	return err
}

// rotate rotates the log file. It should be called within a lock block.
//
// Backup rename errors are collected in move order and do not stop the
// rotation; the main error that leaves the writer without a file is returned
// separately, so the caller can queue the backups and return the main one.
func (w *RotatingFileWriter) rotate() (backupErrs []error, err error) {
	if w.file == nil { // was closed
		return nil, os.ErrClosed
	}

	err = w.buffer.Flush()
	if err != nil {
		w.bufferErrClaimed = true
		return nil, err
	}

	err = w.file.Close()
	w.pos = 0
	if err != nil {
		w.file = nil
		w.buffer = nil
		return nil, err
	}

	for i := w.backupCount; i > 1; i-- {
		oldPath := fmt.Sprintf("%s.%d", w.path, i-1)
		newPath := fmt.Sprintf("%s.%d", w.path, i)
		if e := os.Rename(oldPath, newPath); e != nil && !os.IsNotExist(e) {
			backupErrs = append(backupErrs, e)
		}
	}

	err = os.Rename(w.path, w.path+".1")
	if err != nil {
		w.file = nil
		w.buffer = nil
		return backupErrs, err
	}

	f, err := openLogFile(w.path)
	if err != nil {
		w.file = nil
		w.buffer = nil
		return backupErrs, err
	}

	w.file = f
	w.buffer.Reset(f)
	w.bufferErrClaimed = false
	return backupErrs, nil
}

// A TimedRotatingFileWriter is a buffered file writer which will rotate by time.
// Its rotateDuration can be either RotateByDate or RotateByHour.
// It keeps at most backupCount backups.
type TimedRotatingFileWriter struct {
	BufferedFileWriter
	pathPrefix     string
	rotateDuration RotateDuration
	backupCount    uint8
}

// NewTimedRotatingFileWriter creates a new TimedRotatingFileWriter.
func NewTimedRotatingFileWriter(pathPrefix string, rotateDuration RotateDuration, backupCount uint8, options ...BufferedFileWriterOption) (*TimedRotatingFileWriter, error) {
	if backupCount == 0 {
		return nil, errors.New("backupCount cannot be 0")
	}

	f, err := openTimedRotatingFile(pathPrefix, rotateDuration)
	if err != nil {
		return nil, err
	}

	w := &TimedRotatingFileWriter{
		pathPrefix:     pathPrefix,
		rotateDuration: rotateDuration,
		backupCount:    backupCount,
	}
	initBufferedFileWriter(&w.BufferedFileWriter, f, options)
	go w.schedule()
	return w, nil
}

// schedule runs in its own goroutine. The single-select form merges the older
// two-phase loop because BufferedFileWriter.Write rate-limits updateChan to one
// notification per flush cycle (controlled by w.updated).
func (w *TimedRotatingFileWriter) schedule() {
	flushTimer := time.NewTimer(flushDuration)
	stopTimer(flushTimer) // start dormant; only fire after the first update

	rotateTimer := time.NewTimer(nextRotateDuration(w.rotateDuration))

	for {
		select {
		case <-w.updateChan:
			stopTimer(flushTimer)
			flushTimer.Reset(flushDuration)
		case <-flushTimer.C:
			if err := w.flushOnTimer(); err != nil {
				logError(err)
			}
		case <-rotateTimer.C:
			if err, report := w.rotate(rotateTimer); report {
				logError(err)
			}
		case <-w.stopChan:
			stopTimer(flushTimer)
			stopTimer(rotateTimer)
			close(w.stoppedChan)
			return
		}
	}
}

// rotate rotates the log file.
func (w *TimedRotatingFileWriter) rotate(timer *time.Timer) (error, bool) {
	w.lock.Lock()
	if w.file == nil { // was closed
		w.lock.Unlock()
		return nil, false // usually happens when program exits, should be ignored
	}

	err := w.buffer.Flush()
	if err != nil {
		report := !w.bufferErrClaimed
		w.bufferErrClaimed = true
		w.lock.Unlock()
		return err, report
	}

	err = w.file.Close()
	if err != nil {
		w.lock.Unlock()
		return err, true
	}

	f, err := openTimedRotatingFile(w.pathPrefix, w.rotateDuration)
	if err != nil {
		w.buffer = nil
		w.file = nil
		w.lock.Unlock()
		return err, true
	}

	w.file = f
	w.buffer.Reset(f)
	w.bufferErrClaimed = false

	duration := nextRotateDuration(w.rotateDuration)
	timer.Reset(duration)
	w.lock.Unlock()

	go w.purge()
	return nil, false
}

// purge removes the outdated backups.
func (w *TimedRotatingFileWriter) purge() {
	pathes, err := filepath.Glob(w.pathPrefix + "*")
	if err != nil {
		logError(err)
		return
	}

	pathes = filterTimedRotatingFiles(pathes, w.pathPrefix, w.rotateDuration)
	count := len(pathes) - int(w.backupCount) - 1
	if count > 0 {
		var name string
		w.lock.Lock()
		if w.file != nil { // not closed
			name = w.file.Name()
		}
		w.lock.Unlock()
		sort.Strings(pathes)
		for i := 0; i < count; i++ {
			path := pathes[i]
			if path != name {
				err = os.Remove(path)
				if err != nil {
					logError(err)
				}
			}
		}
	}
}

func filterTimedRotatingFiles(pathes []string, pathPrefix string, rotateDuration RotateDuration) []string {
	filtered := pathes[:0]
	for _, path := range pathes {
		if isTimedRotatingFile(path, pathPrefix, rotateDuration) {
			filtered = append(filtered, path)
		}
	}
	return filtered
}

// isTimedRotatingFile reports whether path matches the rotation suffix pattern for
// the given duration: "<prefix>-DDDDDDDD.log" for date or "<prefix>-DDDDDDDDDD.log"
// for hour, where each D is an ASCII digit.
func isTimedRotatingFile(path string, pathPrefix string, rotateDuration RotateDuration) bool {
	if !strings.HasPrefix(path, pathPrefix) {
		return false
	}
	suffix := path[len(pathPrefix):]

	var digitCount int
	switch rotateDuration {
	case RotateByDate:
		digitCount = 8 // YYYYMMDD
	case RotateByHour:
		digitCount = 10 // YYYYMMDDHH
	default:
		return false
	}

	// Expected layout: '-' + N digits + ".log"
	if len(suffix) != 1+digitCount+4 {
		return false
	}
	if suffix[0] != '-' || !strings.HasSuffix(suffix, ".log") {
		return false
	}
	for i := 1; i <= digitCount; i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

// openTimedRotatingFile opens a log file for TimedRotatingFileWriter
func openTimedRotatingFile(path string, rotateDuration RotateDuration) (*os.File, error) {
	var pathSuffix string
	t := now()
	switch rotateDuration {
	case RotateByDate:
		pathSuffix = t.Format(rotateByDateFormat)
	case RotateByHour:
		pathSuffix = t.Format(rotateByHourFormat)
	default:
		return nil, errors.New("invalid rotateDuration")
	}

	return openLogFile(path + pathSuffix)
}

// nextRotateDuration returns the next rotate duration for the rotateTimer.
// It is defined as a variable in order to mock it in the unit testing.
var nextRotateDuration = func(rotateDuration RotateDuration) time.Duration {
	now := now()
	var nextTime time.Time
	if rotateDuration == RotateByDate {
		nextTime = time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	} else {
		nextTime = time.Date(now.Year(), now.Month(), now.Day(), now.Hour()+1, 0, 0, 0, now.Location())
	}
	return nextTime.Sub(now)
}

// A ConcurrentFileWriter spreads writes over one buffer per P and flushes the
// buffers to the file every 0.1 second.
//
// Each shard buffer holds at most shardLimit bytes: the configured buffer size
// divided by the number of shards, but at least minShardBufferSize. The bytes
// waiting in the shards are therefore bounded by shards × shardLimit. A Write
// whose record does not fit in its shard drains the shards itself instead of
// dropping records, so an overloaded writer is slowed down to the disk speed
// and blocks its caller for the duration of the drain. A record larger than
// shardLimit is written straight to the file after the pending shards have
// been drained.
type ConcurrentFileWriter struct {
	// Every Write reads the fields up to drainWaitHook. They are set by the
	// constructor, except closing and failed, which are set at most once, so
	// they share cache lines without contention. The per-write mutable state
	// lives in the padded shard locks and in the separately allocated shard
	// buffers.
	bufferedFileWriter // file and buffer are only used while holding the drain right
	cpuCount           int
	shardLimit         int // per-shard budget in bytes, also the capacity of a shard buffer
	locks              []shardMutex
	buffers            []*bytes.Buffer // buffers[i] is guarded by locks[i]
	// closing is set by Close before its final drain and never cleared. Write
	// checks it while holding its shard lock; see Close.
	closing atomic.Bool
	// failed is set by the first aggregate drain error, after drainErr was
	// written, so a Write that observes it can read drainErr without a lock.
	failed atomic.Bool
	// drainReady carries the single drain right. Receiving takes it and
	// sending returns it; drains, direct writes and the final close all share
	// it, so only one of them touches the aggregate buffer or the file at a
	// time.
	drainReady chan struct{}
	// closeChan is closed by Close. A write waiting for the drain right selects
	// on it, so Close wakes that write without waiting for the current
	// holder's slow I/O.
	closeChan chan struct{}
	// drainWaitHook is nil in production. Tests set it to observe that a write
	// is about to wait for the drain right.
	drainWaitHook func()

	// The fields below are only used by the drain right holder, the flush
	// goroutine and Close.
	drainErr    error // first aggregate shard->buffer or buffer->file error; written once by the drain right holder
	stopChan    chan struct{}
	stoppedChan chan struct{}
	closeOnce   sync.Once
	closeErr    error
}

// A 128-byte stride avoids false sharing between shard locks on mainstream
// x86 and ARM64 CPUs with 64- or 128-byte cache lines.
type shardMutex struct {
	sync.Mutex
	_ [128 - unsafe.Sizeof(sync.Mutex{})]byte
}

// NewConcurrentFileWriter creates a new ConcurrentFileWriter.
func NewConcurrentFileWriter(path string, options ...BufferedFileWriterOption) (*ConcurrentFileWriter, error) {
	f, err := openLogFile(path)
	if err != nil {
		return nil, err
	}

	// One shard per P. The slices are sized to the GOMAXPROCS value seen here;
	// runtime_procPin may later return an id outside this range if GOMAXPROCS
	// grows, so Write maps the P id back in with a modulo. Shard locks and
	// buffer pointer slots are allocated up front; each buffer is allocated
	// lazily on its shard's first write (see Write).
	cpuCount := runtime.GOMAXPROCS(0)

	w := &ConcurrentFileWriter{
		bufferedFileWriter: bufferedFileWriter{
			file:       f,
			bufferSize: defaultBufferSize,
		},
		cpuCount:    cpuCount,
		locks:       make([]shardMutex, cpuCount),
		buffers:     make([]*bytes.Buffer, cpuCount),
		drainReady:  make(chan struct{}, 1),
		closeChan:   make(chan struct{}),
		stopChan:    make(chan struct{}),
		stoppedChan: make(chan struct{}),
	}
	w.drainReady <- struct{}{}

	for _, option := range options {
		option(&w.bufferedFileWriter)
	}

	// The shard budget and the aggregate buffer size are ints. BufferSize
	// accepts the full uint32 range, which overflows int on 32-bit platforms;
	// reject it before the conversion instead of getting a negative budget
	// that sends every record down the direct path.
	maxInt := uint64(^uint(0) >> 1)
	if uint64(w.bufferSize) > maxInt {
		if err := f.Close(); err != nil {
			logError(err)
		}
		return nil, fmt.Errorf("golog: buffer size %d cannot be represented as int on this platform", w.bufferSize)
	}

	// Split the buffer budget across shards so the total queued memory stays
	// ~bufferSize no matter how many cores the machine has, instead of one full
	// bufferSize buffer per shard. The floor keeps tiny budgets usable on many
	// cores, so the bound is max(bufferSize, cpuCount*minShardBufferSize)
	// rounded down to whole shards. A shard buffer is allocated with exactly
	// this capacity and never grows: Write only appends what still fits. The
	// aggregate w.buffer below keeps the full bufferSize.
	shardLimit := w.bufferSize / uint32(cpuCount)
	if shardLimit < minShardBufferSize {
		shardLimit = minShardBufferSize
	}
	w.shardLimit = int(shardLimit)

	w.buffer = bufio.NewWriterSize(f, int(w.bufferSize))

	go w.schedule()
	return w, nil
}

func (w *ConcurrentFileWriter) schedule() {
	timer := time.NewTimer(flushDuration)
	defer func() {
		stopTimer(timer)
		close(w.stoppedChan)
	}()

	for {
		select {
		case <-timer.C:
			if !w.scheduledDrain() {
				return
			}
			timer.Reset(flushDuration)
		case <-w.stopChan:
			return
		}
	}
}

// scheduledDrain performs one timer-driven drain. It reports the first
// aggregate error once, after releasing the drain right, and returns false so
// the timer loop stops: a failed aggregate bufio.Writer keeps returning its
// first error, so later ticks have nothing new to report.
//
// The latched error is checked only while holding the drain right, so a tick
// that follows a synchronous write failure sees that error and stays silent
// instead of reporting it a second time.
func (w *ConcurrentFileWriter) scheduledDrain() bool {
	w.acquireDrain()
	if w.failed.Load() {
		w.releaseDrain()
		return false
	}

	err := w.drainLocked()
	w.releaseDrain()
	if err != nil {
		logError(err)
		return false
	}
	return true
}

// acquireDrain takes the drain right, blocking until it is free.
func (w *ConcurrentFileWriter) acquireDrain() {
	<-w.drainReady
}

// releaseDrain returns the drain right. Every acquired right must be returned.
func (w *ConcurrentFileWriter) releaseDrain() {
	w.drainReady <- struct{}{}
}

// acquireDrainOrClose takes the drain right like acquireDrain, but gives up
// and reports false as soon as Close starts, so a waiting write does not
// depend on the current holder's I/O to learn that the writer is closing.
func (w *ConcurrentFileWriter) acquireDrainOrClose() bool {
	if hook := w.drainWaitHook; hook != nil {
		hook()
	}
	select {
	case <-w.drainReady:
		return true
	case <-w.closeChan:
		return false
	}
}

// drainLocked moves every shard, in index order, into the aggregate buffer and
// flushes it. The caller must hold the drain right. It returns the first
// error and latches it.
//
// Bytes that the aggregate buffer does not accept stay in their shard buffer,
// so a failed write never discards records that were already accepted; a shard
// buffer is only reset once its bytes were handed to w.buffer.
func (w *ConcurrentFileWriter) drainLocked() error {
	var firstErr error
	for shard := 0; shard < w.cpuCount; shard++ {
		if err := w.drainShard(shard); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if w.buffer.Buffered() > 0 {
		if err := w.buffer.Flush(); err != nil {
			w.latchDrainErr(err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// drainShard moves one shard buffer into the aggregate buffer. The caller must
// hold the drain right.
func (w *ConcurrentFileWriter) drainShard(shard int) error {
	lock := &w.locks[shard]
	lock.Lock()
	defer lock.Unlock()

	buffer := w.buffers[shard]
	if buffer == nil || buffer.Len() == 0 {
		return nil
	}

	n, err := w.buffer.Write(buffer.Bytes())
	if err != nil {
		// Latch while still holding the shard lock, so no Write appends to a
		// shard whose bytes can no longer be handed over.
		w.latchDrainErr(err)
	}
	buffer.Next(n) // keep the bytes the aggregate buffer did not accept
	if buffer.Len() == 0 {
		buffer.Reset()
	}
	return err
}

// latchDrainErr records the first aggregate drain error. bufio.Writer keeps
// returning its first error, so once this is set no queued byte can be
// persisted and Write must stop accepting records. The caller must hold the
// drain right, which serialises every write of drainErr; drainErr is written
// before failed is set, so a reader that observes failed also observes it.
func (w *ConcurrentFileWriter) latchDrainErr(err error) {
	if w.failed.Load() {
		return
	}
	w.drainErr = err
	w.failed.Store(true)
}

// hasRoom reports whether n more bytes fit in a shard buffer that already
// holds used bytes. Both values are within [0, shardLimit], so the subtraction
// cannot overflow, while used+n could on a 32-bit platform with a 2 GiB budget.
func (w *ConcurrentFileWriter) hasRoom(used, n int) bool {
	return n <= w.shardLimit-used
}

// Write writes a byte slice to the buffer.
//
// The fast path only takes the lock of the current P's shard: no global lock
// and no shared counter is written, so parallel writers on different Ps do not
// contend.
func (w *ConcurrentFileWriter) Write(p []byte) (n int, err error) {
	if len(p) > w.shardLimit {
		return w.writeDirect(p)
	}

	for {
		proc := runtime_procPin()
		runtime_procUnpin() // can't hold the lock for long
		shard := proc % w.cpuCount

		lock := &w.locks[shard]
		lock.Lock()
		if w.closing.Load() {
			lock.Unlock()
			return 0, os.ErrClosed
		}
		if w.failed.Load() {
			lock.Unlock()
			return 0, w.drainErr
		}
		buffer := w.buffers[shard]
		if buffer == nil {
			buffer = bytes.NewBuffer(make([]byte, 0, w.shardLimit))
			w.buffers[shard] = buffer
		}
		if w.hasRoom(buffer.Len(), len(p)) {
			buffer.Write(p) // fits in the capacity, so the buffer never grows
			lock.Unlock()
			return len(p), nil
		}
		lock.Unlock()

		if err := w.makeRoom(shard, len(p)); err != nil {
			return 0, err
		}
		// Pick the shard again: the goroutine may run on another P now.
	}
}

// makeRoom is Write's slow path for an n-byte record that does not fit in the
// given shard. It waits for the drain right, returning os.ErrClosed as soon as
// Close starts, and drains every shard unless another drain already made room
// in this shard while it was waiting; then the waiter must not drain again,
// which would flush records that were only just accepted. A drain error is
// latched, so Write's next attempt returns it.
//
// Progress: n <= shardLimit, and a successful drain leaves every shard empty.
func (w *ConcurrentFileWriter) makeRoom(shard, n int) error {
	if !w.acquireDrainOrClose() {
		return os.ErrClosed
	}
	defer w.releaseDrain()

	// Close releases the shard buffers while holding the drain right, so this
	// check also keeps the room check below away from released buffers.
	if w.closing.Load() {
		return os.ErrClosed
	}

	lock := &w.locks[shard]
	lock.Lock()
	buffer := w.buffers[shard]
	room := buffer == nil || w.hasRoom(buffer.Len(), n)
	lock.Unlock()
	if room {
		return nil
	}

	_ = w.drainLocked() // latched; Write's retry returns it
	return nil
}

// writeDirect writes a record larger than the per-shard budget: it drains the
// pending shards first, so the records this goroutine queued earlier precede
// it, then writes the record to the file synchronously, so a successful return
// means the file accepted all of it.
func (w *ConcurrentFileWriter) writeDirect(p []byte) (n int, err error) {
	if w.closing.Load() {
		return 0, os.ErrClosed
	}
	if w.failed.Load() {
		return 0, w.drainErr
	}
	if !w.acquireDrainOrClose() {
		return 0, os.ErrClosed
	}
	defer w.releaseDrain()

	// Close drains and closes the file while holding the drain right, and a
	// drain may have failed while this write waited for it, so check again.
	if w.closing.Load() {
		return 0, os.ErrClosed
	}
	if w.failed.Load() {
		return 0, w.drainErr
	}
	if err := w.drainLocked(); err != nil {
		return 0, err
	}

	// A failed file.Write is only returned: it does not latch, because the
	// aggregate buffer did not fail and the queue can still be persisted.
	//
	// The error goes back to the caller, which reports it once through
	// logError. Logging it here would bypass the isInternal guard in
	// Handler.Handle and recurse when the internal logger itself writes a large
	// record through this writer.
	return w.file.Write(p)
}

// releaseShards drops every shard buffer. Each slot is cleared under its shard
// lock and the slices themselves are kept: a Write that started before Close
// may still lock a shard afterwards, and then it finds closing set before it
// touches the slot.
func (w *ConcurrentFileWriter) releaseShards() {
	for shard := 0; shard < w.cpuCount; shard++ {
		w.locks[shard].Lock()
		w.buffers[shard] = nil
		w.locks[shard].Unlock()
	}
}

// Close stops the schedule goroutine, drains the shards, flushes the buffer and
// closes the file. It's safe to call this method more than once; every call
// returns the result of the first one.
//
// Close linearises against Write: once it starts, writers waiting for the
// drain right are woken and return os.ErrClosed, later writes return
// os.ErrClosed, and every Write that returned success is handed to the drain
// before the file is closed. When Close returns nil, all of those bytes are in
// the file. When the aggregate buffer has failed, Close returns that error and
// the bytes that could no longer be written are dropped with the shard buffers.
func (w *ConcurrentFileWriter) Close() error {
	w.closeOnce.Do(func() {
		// closing is set before the final drain takes any shard lock, and
		// Write checks it and appends while holding its shard lock. For each
		// shard, a Write either holds that lock before the final drain does,
		// so it appended with closing still unset and the drain sees its
		// bytes, or it takes the lock after the drain released it, so it sees
		// closing and returns os.ErrClosed. Either way no acknowledged record
		// is left behind.
		w.closing.Store(true)
		close(w.closeChan) // wakes writes waiting for the drain right

		close(w.stopChan) // stops schedule()
		<-w.stoppedChan   // waits for schedule() to finish, so the rest code can run without its flush loop

		w.acquireDrain()
		defer w.releaseDrain()

		// Return the first aggregate error to the caller; Handler.Close logs the
		// returned error, so logging it here would duplicate the report. Only a
		// secondary file-close error is logged, as BufferedFileWriter.Close does.
		err := w.drainLocked()
		if w.failed.Load() {
			err = w.drainErr
		}
		w.releaseShards()
		w.buffer = nil
		if closeErr := w.file.Close(); closeErr != nil {
			if err == nil {
				err = closeErr
			} else {
				logError(closeErr)
			}
		}
		w.file = nil
		w.closeErr = err
	})
	return w.closeErr
}

// runtime_procPin / runtime_procUnpin are used by ConcurrentFileWriter to obtain a
// stable per-P shard index without atomic contention. The public runtime API does not
// expose this primitive, and any alternative (atomic round-robin, hash of goroutine
// ID, sync.Pool indirection) is measurably slower or requires its own linkname.
//
// If a future Go version blocks this linkname, build with -ldflags=-checklinkname=0
// (Go 1.23+) or fall back to atomic round-robin and accept the contention overhead.
//
//go:noescape
//go:linkname runtime_procPin runtime.procPin
func runtime_procPin() int

//go:noescape
//go:linkname runtime_procUnpin runtime.procUnpin
func runtime_procUnpin()
