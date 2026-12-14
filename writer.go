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
	_ "unsafe"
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
			var err error
			w.lock.Lock()
			if w.file != nil { // not closed
				w.updated = false
				err = w.buffer.Flush()
			}
			w.lock.Unlock()
			if err != nil {
				logError(err)
			}
		case <-w.stopChan:
			stopTimer(timer)
			close(w.stoppedChan)
			return
		}
	}
}

// Write writes a byte slice to the buffer.
func (w *BufferedFileWriter) Write(p []byte) (n int, err error) {
	w.lock.Lock()
	if w.file == nil {
		w.lock.Unlock()
		return 0, os.ErrClosed
	}
	n, err = w.buffer.Write(p)
	if !w.updated && n > 0 && w.buffer.Buffered() > 0 { // checks w.updated to prevent notifying w.updateChan twice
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
		defer w.lock.Unlock()
		if w.file == nil {
			return
		}
		err := w.buffer.Flush()
		w.buffer = nil
		if err == nil {
			err = w.file.Close()
		} else {
			if e := w.file.Close(); e != nil {
				logError(e)
			}
		}
		w.file = nil
		w.closeErr = err
	})
	return w.closeErr
}

// A RotatingFileWriter is a buffered file writer which will rotate before reaching its maxSize.
// An exception is when a record is larger than maxSize, it won't be separated into 2 files.
// It keeps at most backupCount backups.
type RotatingFileWriter struct {
	BufferedFileWriter
	path        string
	pos         uint64
	maxSize     uint64
	backupCount uint8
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
		path:        path,
		pos:         uint64(stat.Size()),
		maxSize:     maxSize,
		backupCount: backupCount,
	}
	initBufferedFileWriter(&w.BufferedFileWriter, f, options)
	go w.schedule()
	return w, nil
}

// Write writes a byte slice to the buffer and rotates if reaching its maxSize.
func (w *RotatingFileWriter) Write(p []byte) (n int, err error) {
	w.lock.Lock()
	defer w.lock.Unlock()

	if w.file == nil {
		return 0, os.ErrClosed
	}

	n, err = w.buffer.Write(p)
	if n > 0 {
		w.pos += uint64(n)

		if w.pos >= w.maxSize {
			e := w.rotate()
			if e != nil {
				logError(e)
				if err == nil { // don't shadow Write() error
					err = e
				}
			}
			return // w.rotate() also calls w.buffer.Flush(), no need to notify w.updateChan
		}

		if !w.updated && w.buffer.Buffered() > 0 {
			w.updated = true

			select { // ignores if blocked
			case w.updateChan <- struct{}{}:
			default:
			}
		}
	}

	return
}

// rotate rotates the log file. It should be called within a lock block.
func (w *RotatingFileWriter) rotate() error {
	if w.file == nil { // was closed
		return os.ErrClosed
	}

	err := w.buffer.Flush()
	if err != nil {
		return err
	}

	err = w.file.Close()
	w.pos = 0
	if err != nil {
		w.file = nil
		w.buffer = nil
		return err
	}

	for i := w.backupCount; i > 1; i-- {
		oldPath := fmt.Sprintf("%s.%d", w.path, i-1)
		newPath := fmt.Sprintf("%s.%d", w.path, i)
		e := os.Rename(oldPath, newPath)
		if e != nil && !os.IsNotExist(e) {
			logError(e)
		}
	}

	err = os.Rename(w.path, w.path+".1")
	if err != nil {
		w.file = nil
		w.buffer = nil
		return err
	}

	f, err := openLogFile(w.path)
	if err != nil {
		w.file = nil
		w.buffer = nil
		return err
	}

	w.file = f
	w.buffer.Reset(f)
	return nil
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
			var err error
			w.lock.Lock()
			if w.file != nil { // not closed
				w.updated = false
				err = w.buffer.Flush()
			}
			w.lock.Unlock()
			if err != nil {
				logError(err)
			}
		case <-rotateTimer.C:
			if err := w.rotate(rotateTimer); err != nil {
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
func (w *TimedRotatingFileWriter) rotate(timer *time.Timer) error {
	w.lock.Lock()
	if w.file == nil { // was closed
		w.lock.Unlock()
		return nil // usually happens when program exits, should be ignored
	}

	err := w.buffer.Flush()
	if err != nil {
		w.lock.Unlock()
		return err
	}

	err = w.file.Close()
	if err != nil {
		w.lock.Unlock()
		return err
	}

	f, err := openTimedRotatingFile(w.pathPrefix, w.rotateDuration)
	if err != nil {
		w.buffer = nil
		w.file = nil
		w.lock.Unlock()
		return err
	}

	w.file = f
	w.buffer.Reset(f)

	duration := nextRotateDuration(w.rotateDuration)
	timer.Reset(duration)
	w.lock.Unlock()

	go w.purge()
	return nil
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
// The bytes waiting in the shard buffers are limited to the configured buffer
// size in total. A Write that would exceed that budget drains the shards itself
// instead of dropping records, so an overloaded writer is slowed down to the
// disk speed and blocks its caller for the duration of the drain. A record
// larger than the whole budget is written straight to the file after the
// pending shards have been drained.
type ConcurrentFileWriter struct {
	bufferedFileWriter
	cpuCount        int
	shardBufferSize uint32
	locks           []sync.Mutex
	buffers         []*bytes.Buffer
	stopChan        chan struct{}
	stoppedChan     chan struct{}
	closeOnce       sync.Once
	closeErr        error

	// queueMu guards queuedBytes and the queue progress notification, and makes
	// an admission atomic with closing, so Close can never miss an admitted
	// Write. It is a leaf lock: it is never held while taking a shard lock or
	// the drain right.
	queueMu     sync.Mutex
	queuedBytes int   // bytes accepted into the shard buffers but not drained yet
	queueLimit  int   // upper bound of queuedBytes, from the configured buffer size
	drainErr    error // first aggregate shard->buffer or buffer->file error; guarded by queueMu

	// closing is set by Close under queueMu and never cleared, so a finishing
	// Write can test it atomically without taking the lock.
	closing atomic.Bool
	// admitted counts the Write calls that passed admission and have not
	// returned yet. Close waits for it to drop to zero before the final drain,
	// so no record can be appended to a shard buffer after that drain.
	admitted atomic.Int64
	// closeDone is signalled by the last admitted Write while closing, to wake
	// Close.
	closeDone chan struct{}

	// drainReady carries the single drain right. Receiving takes it and
	// sending returns it; drains, direct writes and the final close all share
	// it, so only one of them touches the aggregate buffer or the file at a
	// time.
	drainReady chan struct{}
	// closeChan is closed by Close under queueMu. Only a write that is waiting
	// for the drain right without being admitted selects on it, so Close can
	// wake that write without waiting for the current holder's slow I/O.
	closeChan chan struct{}
	// drainWaitHook is nil in production. Tests set it to observe that a
	// write has reached the real wait for the drain right.
	drainWaitHook func()

	// queueWaiters counts writes that may be waiting for queue progress. A
	// publisher checks it atomically, so the normal write path does not take
	// queueMu when nobody waits.
	queueWaiters atomic.Int32
	// queueVersion counts queue progress that a waiter could otherwise miss:
	// bytes published to a shard, released queue budget, the first drain error
	// and Close. queueCond broadcasts the same progress to all waiters.
	// queueVersion and queueCond are guarded by queueMu.
	queueVersion uint64
	queueCond    *sync.Cond
}

// NewConcurrentFileWriter creates a new ConcurrentFileWriter.
func NewConcurrentFileWriter(path string, options ...BufferedFileWriterOption) (*ConcurrentFileWriter, error) {
	f, err := openLogFile(path)
	if err != nil {
		return nil, err
	}

	// One shard per P. The slices are sized to the GOMAXPROCS value seen here;
	// runtime_procPin may later return an id outside this range if GOMAXPROCS
	// grows, so Write maps the P id back in with a modulo. Shard buffers are
	// allocated lazily on first write (see Write), so an unused shard costs
	// nothing.
	cpuCount := runtime.GOMAXPROCS(0)

	w := &ConcurrentFileWriter{
		bufferedFileWriter: bufferedFileWriter{
			file:       f,
			bufferSize: defaultBufferSize,
		},
		cpuCount:    cpuCount,
		locks:       make([]sync.Mutex, cpuCount),
		buffers:     make([]*bytes.Buffer, cpuCount),
		stopChan:    make(chan struct{}),
		stoppedChan: make(chan struct{}),
		closeDone:   make(chan struct{}, 1),
		drainReady:  make(chan struct{}, 1),
		closeChan:   make(chan struct{}),
	}
	w.drainReady <- struct{}{}
	w.queueCond = sync.NewCond(&w.queueMu)

	for _, option := range options {
		option(&w.bufferedFileWriter)
	}

	// queueLimit is the queue budget in bytes and must be a non-negative int.
	// BufferSize accepts the full uint32 range, which overflows int on 32-bit
	// platforms; reject it before the conversion instead of getting a negative
	// limit that disables backpressure.
	maxInt := uint64(^uint(0) >> 1)
	if uint64(w.bufferSize) > maxInt {
		if err := f.Close(); err != nil {
			logError(err)
		}
		return nil, fmt.Errorf("golog: buffer size %d cannot be represented as int on this platform", w.bufferSize)
	}

	// The queue budget is the configured buffer size in total, whatever the
	// number of shards.
	w.queueLimit = int(w.bufferSize)

	// Split the buffer budget across shards so the total preallocated memory
	// stays ~bufferSize no matter how many cores the machine has, instead of one
	// full bufferSize buffer per shard. The aggregate w.buffer below keeps the
	// full bufferSize. A shard buffer is only a starting capacity: the queue
	// budget above is what bounds the bytes waiting in the shards.
	w.shardBufferSize = w.bufferSize / uint32(cpuCount)
	if w.shardBufferSize < minShardBufferSize {
		w.shardBufferSize = minShardBufferSize
	}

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

	w.queueMu.Lock()
	failed := w.drainErr != nil
	w.queueMu.Unlock()
	if failed {
		w.releaseDrain()
		return false
	}

	_, err := w.drainLocked()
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

// notifyQueueProgressLocked wakes every writer waiting for queue progress.
// It is called with queueMu held. When no writer is waiting there is nothing
// to wake, and a later waiter will see the new room or error after taking
// queueMu itself, so it can skip the shared version write and broadcast.
func (w *ConcurrentFileWriter) notifyQueueProgressLocked() {
	if w.queueWaiters.Load() == 0 {
		return
	}
	w.queueVersion++
	w.queueCond.Broadcast()
}

// signalQueueProgress wakes every write waiting for queue room. It is called
// after an admitted write publishes bytes to its shard. The atomic check keeps
// this off queueMu in the common case where nobody is waiting.
func (w *ConcurrentFileWriter) signalQueueProgress() {
	if w.queueWaiters.Load() == 0 {
		return
	}
	w.queueMu.Lock()
	w.notifyQueueProgressLocked()
	w.queueMu.Unlock()
}

// drainLocked drains the shards and flushes the aggregate buffer. The caller
// must hold the drain right before calling it. It reports whether it moved any
// bytes out of the shards, so a caller can let admission re-check the freed
// budget without taking queueMu again.
//
// Bytes that the aggregate buffer does not accept stay in their shard buffer,
// so a failed write never discards records that were already accepted; a shard
// buffer is only released once its bytes were handed to w.buffer. A buffer that
// grew past its nominal capacity is dropped instead of reset, so a burst is not
// pinned for the lifetime of the writer.
func (w *ConcurrentFileWriter) drainLocked() (moved bool, firstErr error) {
	for shard := 0; shard < w.cpuCount; shard++ {
		n, err := w.drainShard(shard)
		if err != nil && firstErr == nil {
			firstErr = err
			// Publish before returning the queue budget so a concurrent
			// admission cannot succeed after the aggregate buffer failed.
			w.latchDrainErr(err)
		}
		if n > 0 {
			moved = true
			w.releaseQueued(n)
		}
	}

	if w.buffer.Buffered() > 0 {
		if err := w.buffer.Flush(); err != nil && firstErr == nil {
			firstErr = err
			w.latchDrainErr(err)
		}
	}
	return moved, firstErr
}

// drainShard moves one shard buffer into the aggregate buffer and returns how
// many bytes were accepted.
func (w *ConcurrentFileWriter) drainShard(shard int) (int, error) {
	w.locks[shard].Lock()
	defer w.locks[shard].Unlock()

	buffer := w.buffers[shard]
	if buffer == nil || buffer.Len() == 0 {
		return 0, nil
	}

	grown := buffer.Cap() > int(w.shardBufferSize)
	n, err := w.buffer.Write(buffer.Bytes())
	if n > 0 {
		buffer.Next(n) // keep the bytes the aggregate buffer did not accept
	}
	if buffer.Len() == 0 {
		if grown {
			w.buffers[shard] = nil
		} else {
			buffer.Reset()
		}
	}
	return n, err
}

// latchDrainErr records the first aggregate drain error. bufio.Writer keeps
// returning its first error, so once this is set no queued byte can be
// persisted and admission must stop. The caller must not hold queueMu.
func (w *ConcurrentFileWriter) latchDrainErr(err error) {
	if err == nil {
		return
	}
	w.queueMu.Lock()
	if w.drainErr == nil {
		w.drainErr = err
		w.notifyQueueProgressLocked()
	}
	w.queueMu.Unlock()
}

// admit reserves room for an n-byte record in the shard queue and marks the
// write as admitted, so Close waits for it before the final drain.
//
// The queue budget is bounded by the configured buffer size. When it is
// exhausted, admit drains the shards itself instead of waiting for the flush
// timer: the call blocks for the duration of the drain, and nothing that was
// already accepted is dropped. It returns os.ErrClosed once Close has started,
// or the drain error if the queued bytes cannot be written at all.
func (w *ConcurrentFileWriter) admit(n int) error {
	for {
		w.queueMu.Lock()
		if w.closing.Load() {
			w.queueMu.Unlock()
			return os.ErrClosed
		}
		if w.drainErr != nil {
			err := w.drainErr
			w.queueMu.Unlock()
			return err
		}
		if w.hasQueueRoom(n) {
			w.queuedBytes += n
			w.admitted.Add(1)
			w.queueMu.Unlock()
			return nil
		}
		w.queueMu.Unlock()

		if !w.awaitDrain(n) {
			return os.ErrClosed
		}
	}
}

// awaitDrain waits for room in the queue for an n-byte record. The caller is
// not admitted yet, so Close can wake it through closeChan instead of making it
// wait for the current drain right holder's I/O. It scans at most once, returns
// the drain right, and sleeps only when the version, closing state, first error
// and available room all stayed unchanged. It reports false when the writer is
// closing; a drain error is latched and reported by the admission loop, which
// re-checks closing first.
func (w *ConcurrentFileWriter) awaitDrain(n int) bool {
	if hook := w.drainWaitHook; hook != nil {
		hook()
	}

	select {
	case <-w.drainReady:
	case <-w.closeChan:
		return false
	}

	w.queueMu.Lock()
	if w.closing.Load() {
		w.queueMu.Unlock()
		w.releaseDrain()
		return false
	}
	if w.drainErr != nil || w.hasQueueRoom(n) {
		w.queueMu.Unlock()
		w.releaseDrain()
		return true
	}

	// Register and snapshot the version in the same critical section: a shard
	// publication or a released budget during the scan then changes the version
	// instead of being lost.
	w.queueWaiters.Add(1)
	defer w.queueWaiters.Add(-1)
	version := w.queueVersion
	w.queueMu.Unlock()

	moved, _ := w.drainLocked()
	w.releaseDrain()
	if moved {
		// releaseQueued already notified other sleepers under queueMu. Let the
		// admission loop re-check closing, the latched error and room instead
		// of taking queueMu again here.
		return true
	}

	w.queueMu.Lock()
	for w.queueVersion == version && !w.closing.Load() && w.drainErr == nil && !w.hasQueueRoom(n) {
		w.queueCond.Wait()
	}
	closing := w.closing.Load()
	w.queueMu.Unlock()
	return !closing
}

// admitDirect marks a write that bypasses the queue as in flight, so Close
// waits for it before draining and closing the file.
func (w *ConcurrentFileWriter) admitDirect() error {
	w.queueMu.Lock()
	defer w.queueMu.Unlock()

	if w.closing.Load() {
		return os.ErrClosed
	}
	if w.drainErr != nil {
		return w.drainErr
	}
	w.admitted.Add(1)
	return nil
}

// finishAdmitted marks an admitted write as complete and wakes Close when it
// was waiting for the last one.
func (w *ConcurrentFileWriter) finishAdmitted() {
	if w.admitted.Add(-1) == 0 && w.closing.Load() {
		select {
		case w.closeDone <- struct{}{}:
		default:
		}
	}
}

// releaseQueued returns drained bytes to the queue budget and wakes writers
// waiting for that progress.
func (w *ConcurrentFileWriter) releaseQueued(n int) {
	w.queueMu.Lock()
	w.queuedBytes -= n
	w.notifyQueueProgressLocked()
	w.queueMu.Unlock()
}

// hasQueueRoom reports whether n more bytes fit in the queue budget. The
// subtraction cannot overflow because the caller holds queueMu and keeps
// queuedBytes within [0, queueLimit].
func (w *ConcurrentFileWriter) hasQueueRoom(n int) bool {
	return n <= w.queueLimit-w.queuedBytes
}

// Write writes a byte slice to the buffer.
func (w *ConcurrentFileWriter) Write(p []byte) (n int, err error) {
	if len(p) > w.queueLimit {
		return w.writeDirect(p)
	}
	if err := w.admit(len(p)); err != nil {
		return 0, err
	}

	proc := runtime_procPin()
	runtime_procUnpin() // can't hold the lock for long
	shard := proc % w.cpuCount

	w.locks[shard].Lock()
	buffer := w.buffers[shard]
	if buffer == nil {
		buffer = bytes.NewBuffer(make([]byte, 0, w.shardBufferSize))
		w.buffers[shard] = buffer
	}
	buffer.Write(p) // admitted bytes always fit in the queue budget
	w.locks[shard].Unlock()

	if len(p) > 0 {
		w.signalQueueProgress()
	}

	w.finishAdmitted()
	return len(p), nil
}

// writeDirect writes a record larger than the whole queue budget: it drains the
// pending shards first, then writes the record to the file synchronously, so a
// successful return means the file accepted all of it.
func (w *ConcurrentFileWriter) writeDirect(p []byte) (n int, err error) {
	if err := w.admitDirect(); err != nil {
		return 0, err
	}

	// Close cannot release the buffer while this write is admitted: it waits
	// for admitted to drop to zero before the final drain.
	w.acquireDrain()
	_, err = w.drainLocked()
	if err == nil {
		// A concurrent drain may have published an error after admitDirect
		// checked it; do not report success for a direct write that follows a
		// failed queue drain.
		w.queueMu.Lock()
		err = w.drainErr
		w.queueMu.Unlock()
	}
	if err == nil {
		n, err = w.file.Write(p)
	}
	w.releaseDrain()

	w.finishAdmitted()
	// The error goes back to the caller, which reports it once through
	// logError. Logging it here would bypass the isInternal guard in
	// Handler.Handle and recurse when the internal logger itself writes a large
	// record through this writer.
	return n, err
}

// Close stops the schedule goroutine, drains the queue, flushes the buffer and
// closes the file. It's safe to call this method more than once; every call
// returns the result of the first one.
//
// Close linearises against Write: once it starts, writers blocked on a full
// queue are woken and return os.ErrClosed, no new write is admitted, and every
// Write that returned success has its bytes drained into the file before the
// file is closed.
func (w *ConcurrentFileWriter) Close() error {
	w.closeOnce.Do(func() {
		w.queueMu.Lock()
		w.closing.Store(true)
		close(w.closeChan)
		if w.queueWaiters.Load() > 0 {
			w.queueVersion++
		}
		w.queueCond.Broadcast()
		w.queueMu.Unlock()

		for w.admitted.Load() > 0 {
			<-w.closeDone // woken by the last admitted Write
		}

		close(w.stopChan) // stops schedule()
		<-w.stoppedChan   // waits for schedule() to finish, so the rest code can run without its flush loop

		w.acquireDrain()
		defer w.releaseDrain()

		// Return the first aggregate error to the caller; Handler.Close logs the
		// returned error, so logging it here would duplicate the report. Only a
		// secondary file-close error is logged, as BufferedFileWriter.Close does.
		_, err := w.drainLocked()
		w.queueMu.Lock()
		if w.drainErr != nil {
			err = w.drainErr
		}
		w.queueMu.Unlock()
		w.buffers = nil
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
