package golog

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const maxRetryCount = 10

func checkFileSize(t *testing.T, path string, size int64) {
	t.Helper()

	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if stat.Size() != size {
		t.Fatalf("file size are %d bytes", stat.Size())
	}
}

func checkFileSizeN(t *testing.T, path string, size int64) {
	t.Helper()

	for i := 0; i < maxRetryCount; i++ {
		time.Sleep(flushDuration)

		stat, err := os.Stat(path)
		if err != nil {
			if i == maxRetryCount-1 {
				t.Fatal(err)
			} else {
				continue
			}
		}

		if stat.Size() != size {
			if i == maxRetryCount-1 {
				t.Errorf("file size are %d bytes", stat.Size())
			} else {
				continue
			}
		} else {
			break
		}
	}
}

// requireLinesExactlyOnce checks that content holds exactly the expected lines,
// once each and in any order.
func requireLinesExactlyOnce(t *testing.T, content string, expected []string) {
	t.Helper()

	if content != "" && !strings.HasSuffix(content, "\n") {
		start := len(content) - 32
		if start < 0 {
			start = 0
		}
		t.Fatalf("content does not end with a newline: %q", content[start:])
	}
	var got []string
	if content != "" {
		got = strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	}
	if len(got) != len(expected) {
		t.Fatalf("content holds %d lines, expected %d", len(got), len(expected))
	}

	counts := make(map[string]int, len(expected))
	for _, line := range expected {
		counts[line]++
	}
	for _, line := range got {
		if counts[line] == 0 {
			t.Fatalf("unexpected or repeated line %q", line)
		}
		counts[line]--
	}
	for line, count := range counts {
		if count != 0 {
			t.Fatalf("line %q is missing", line)
		}
	}
}

func TestMain(m *testing.M) {
	SetInternalLogger(NewStderrLogger())
	os.Exit(m.Run())
}

func TestConsoleWriterCloseIdempotent(t *testing.T) {
	w := NewConsoleWriter(os.Stdout)
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if w.File == nil {
		t.Error("ConsoleWriter.Close() closed its file")
	}
}

func TestDiscardWriterCloseIdempotent(t *testing.T) {
	w := NewDiscardWriter()
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if w.Writer == nil {
		t.Error("DiscardWriter.Close() closed its writer")
	}
}

func TestBufferedFileWriter(t *testing.T) {
	const bufferSize = 1024

	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewBufferedFileWriter(path, BufferSize(bufferSize))
	requireFileWriter(t, err)

	f, err := os.Open(path)
	if err != nil {
		t.Error(err)
	}
	stat, err := f.Stat()
	if err != nil {
		t.Error(err)
	}
	if stat.Size() != 0 {
		t.Errorf("file size are %d bytes", stat.Size())
	}

	n, err := w.Write([]byte("test"))
	if err != nil {
		t.Error(err)
	}
	if n != 4 {
		t.Errorf("write %d bytes, expected 4", n)
	}

	buf := make([]byte, bufferSize*2)

	for i := 0; i < maxRetryCount; i++ {
		n, err = f.Read(buf)
		if err != nil {
			if i == maxRetryCount-1 {
				t.Error(err)
			} else {
				time.Sleep(flushDuration)
				continue
			}
		} else {
			break
		}
	}
	if n != 4 {
		t.Errorf("read %d bytes, expected 4", n)
	}
	bs := string(buf[:4])
	if bs != "test" {
		t.Error("read bytes are " + bs)
	}

	for i := 0; i < bufferSize; i++ {
		w.Write([]byte{'1'})
	}
	w.Write([]byte{'2'}) // writes over bufferSize cause flushing
	n, err = f.Read(buf)
	if err != nil {
		t.Error(err)
	}
	if n != bufferSize {
		t.Errorf("read %d bytes", n)
	}
	if buf[bufferSize-1] != '1' {
		t.Errorf("last byte is %d", buf[bufferSize-1])
	}
	if buf[bufferSize] != 0 {
		t.Errorf("next byte is %d", buf[bufferSize-1])
	}

	for i := 0; i < maxRetryCount; i++ {
		n, err = f.Read(buf)
		if err != nil {
			if i == maxRetryCount-1 {
				t.Error(err)
			} else {
				time.Sleep(flushDuration)
				continue
			}
		} else {
			break
		}
	}

	if n != 1 {
		t.Errorf("read %d bytes", n)
	}
	if buf[0] != '2' {
		t.Errorf("first byte is %d", buf[0])
	}
	if buf[1] != '1' {
		t.Errorf("next byte is %d", buf[1])
	}

	f.Close()
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if _, err := w.Write([]byte("closed")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("Write() after Close() error is %v, expected %v", err, os.ErrClosed)
	}
}

// TestBufferedFileWriterCloseReportsSecondaryErrorOnce drives a Close where
// the buffer flush fails and the underlying file is already closed, so both
// the flush and the file close fail. Close must return the flush error, report
// the secondary close error exactly once, and must not log while holding the
// writer lock: the internal logger writes through the same writer, which would
// deadlock. A second Close must return the recorded error without reporting
// again.
func TestBufferedFileWriterCloseReportsSecondaryErrorOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewBufferedFileWriter(path, BufferSize(1024))
	requireFileWriter(t, err)

	flushErr := errors.New("controlled buffered flush failure")
	w.lock.Lock()
	w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: flushErr}, 16)
	if _, err := w.buffer.Write([]byte("pending")); err != nil {
		w.lock.Unlock()
		t.Fatal(err)
	}
	f := w.file
	w.lock.Unlock()

	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	closeErr := f.Close()
	if closeErr == nil {
		t.Skip("the platform does not report an error when closing a closed file")
	}

	capture := &captureWriter{}
	internal := NewLoggerWithWriter(w) // the same writer is part of the internal logger
	internal.handlers[0].AddWriter(capture)
	oldLogger := internalLogger
	SetInternalLogger(internal)
	// Do not close the internal logger: the same writer's Close is what this
	// test exercises, and a failed attempt must not block cleanup.
	defer SetInternalLogger(oldLogger)

	done := make(chan error, 1)
	go func() { done <- w.Close() }()

	select {
	case err := <-done:
		if !errors.Is(err, flushErr) {
			t.Fatalf("Close returned %v, expected the flush error %v", err, flushErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close deadlocked while reporting the secondary close error")
	}

	if got := strings.Count(capture.String(), closeErr.Error()); got != 1 {
		t.Fatalf("internal logger recorded the secondary close error %d times, expected once: %q", got, capture.String())
	}

	if err := w.Close(); !errors.Is(err, flushErr) {
		t.Fatalf("second Close returned %v, expected the recorded flush error %v", err, flushErr)
	}
	if got := strings.Count(capture.String(), closeErr.Error()); got != 1 {
		t.Fatalf("second Close recorded the secondary close error again (%d times): %q", got, capture.String())
	}
}

func TestRotatingFileWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.log")

	_, err := NewRotatingFileWriter(path, 0, 2)
	if err == nil {
		t.Errorf("NewRotatingFileWriter with maxSize 0 is invalid")
	}

	_, err = NewRotatingFileWriter(path, 128, 0)
	if err == nil {
		t.Errorf("NewRotatingFileWriter with backupCount 0 is invalid")
	}

	w, err := NewRotatingFileWriter(path, 128, 2)
	requireFileWriter(t, err)
	stat, err := os.Stat(path)
	if err != nil {
		t.Error(err)
	}
	if stat.Size() != 0 {
		t.Errorf("file size are %d bytes", stat.Size())
	}

	bs := []byte("0123456789")
	for i := 0; i < 20; i++ {
		w.Write(bs)
	}

	checkFileSize(t, path, 0)

	checkFileSize(t, path+".1", 130)

	_, err = os.Stat(path + ".2")
	if !os.IsNotExist(err) {
		t.Error(err)
	}

	checkFileSizeN(t, path, 70)

	// second write
	for i := 0; i < 20; i++ {
		w.Write(bs)
	}

	checkFileSize(t, path, 0)
	checkFileSize(t, path+".1", 130)
	checkFileSize(t, path+".2", 130)
	checkFileSizeN(t, path, 10)

	bs = make([]byte, 200)
	for i := 0; i < 200; i++ {
		bs[i] = '1'
	}
	w.Write(bs)

	checkFileSize(t, path, 0)
	checkFileSize(t, path+".1", 210)
	checkFileSize(t, path+".2", 130)
	checkFileSizeN(t, path, 0)

	w.Write(bs)

	checkFileSize(t, path, 0)
	checkFileSize(t, path+".1", 200)
	checkFileSize(t, path+".2", 210)
	checkFileSizeN(t, path, 0)

	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if _, err := w.Write([]byte("closed")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("Write() after Close() error is %v, expected %v", err, os.ErrClosed)
	}
}

// writeResult carries one Write return value between a goroutine and its test.
type writeResult struct {
	n   int
	err error
}

// writeWithTimeout runs one RotatingFileWriter.Write with a deadline, so a
// lock-order regression fails the test instead of hanging it.
func writeWithTimeout(t *testing.T, w *RotatingFileWriter, p []byte) (int, error) {
	t.Helper()

	done := make(chan writeResult, 1)
	go func() {
		n, err := w.Write(p)
		done <- writeResult{n: n, err: err}
	}()

	select {
	case result := <-done:
		return result.n, result.err
	case <-time.After(5 * time.Second):
		t.Fatal("Write deadlocked while reporting a rotation error")
		return 0, nil
	}
}

// prepareFailingBackups lays out path.1 and path.2 as files and path.3 as a
// directory, so a descending rotation move of .2 onto .3 fails while the other
// moves and the main rename can still proceed. It returns the error the writer
// will encounter, obtained by attempting the same move once.
func prepareFailingBackups(t *testing.T, path string) error {
	t.Helper()

	if err := os.WriteFile(path+".1", []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".2", []byte("two"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".3", 0700); err != nil {
		t.Fatal(err)
	}

	err := os.Rename(path+".2", path+".3")
	if err == nil {
		t.Skip("the platform allows renaming a file over a directory")
	}
	return err
}

// waitForCount polls content until want appears exactly n times, failing the
// test after a bounded wait. It returns early only on an exact match, so a
// count that overshoots n is reported when the wait expires.
func waitForCount(t *testing.T, content func() string, want string, n int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for {
		got := strings.Count(content(), want)
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%q appears %d times, expected %d: %q", want, got, n, content())
		}
		time.Sleep(time.Millisecond)
	}
}

// stopFileWriterSchedule stops the schedule goroutine before a test injects a
// buffer or performs a synchronous Write. Its cleanup resumes the goroutine
// first, so a later writer Close cannot wait forever if the test fails, skips,
// or panics before calling resume. The schedule argument preserves the
// concrete writer variant when an embedded BufferedFileWriter is passed.
func stopFileWriterSchedule(t *testing.T, w *BufferedFileWriter, schedule func()) (resume func()) {
	t.Helper()

	resumed := false
	resume = func() {
		if resumed {
			return
		}
		go schedule()
		resumed = true
	}
	t.Cleanup(resume)

	close(w.stopChan)
	<-w.stoppedChan
	w.stopChan = make(chan struct{})
	w.stoppedChan = make(chan struct{})
	return resume
}

// requireCountStableFor checks a report count throughout a bounded timer
// window. It lets timer tests wait for their deadline without depending on one
// fixed scheduler sleep.
func requireCountStableFor(t *testing.T, content func() string, want string, n int, duration time.Duration) {
	t.Helper()

	deadline := time.Now().Add(duration)
	for {
		if got := strings.Count(content(), want); got != n {
			t.Fatalf("%q appears %d times, expected %d: %q", want, got, n, content())
		}
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// closeWithTimeout runs one RotatingFileWriter.Close with a deadline, so a
// lock-order regression fails the test instead of hanging it.
func closeWithTimeout(t *testing.T, w *RotatingFileWriter) error {
	t.Helper()

	done := make(chan error, 1)
	go func() { done <- w.Close() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Close deadlocked while reporting backup errors")
		return nil
	}
}

// handleWithTimeout runs one Handler.Handle with a deadline.
func handleWithTimeout(t *testing.T, h *Handler, r *Record) bool {
	t.Helper()

	done := make(chan bool, 1)
	go func() { done <- h.Handle(r) }()
	select {
	case handled := <-done:
		return handled
	case <-time.After(5 * time.Second):
		t.Fatal("Handle deadlocked while reporting a rotation error")
		return false
	}
}

// pendingBackupErrs returns the number of queued backup errors and whether the
// schedule goroutine is reporting a batch.
func pendingBackupErrs(w *RotatingFileWriter) (int, bool) {
	w.lock.Lock()
	defer w.lock.Unlock()
	return len(w.backupErrs), w.reportingBackupErrs
}

// blockingInternalWriter records internal log records. Its first Write
// signals entered and blocks until release is closed, so a test can hold the
// schedule goroutine inside a report.
type blockingInternalWriter struct {
	lockedCaptureWriter
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func newBlockingInternalWriter() *blockingInternalWriter {
	return &blockingInternalWriter{entered: make(chan struct{}), release: make(chan struct{})}
}

func (w *blockingInternalWriter) Write(p []byte) (int, error) {
	w.once.Do(func() {
		close(w.entered)
		<-w.release
	})
	return w.lockedCaptureWriter.Write(p)
}

// TestRotatingFileWriterSameWriterBackupErrorRecursionBound installs the
// rotating writer itself in the internal logger, with maxSize 1 and a backup
// move that fails on every rotation. Each report is written through the writer
// and rotates it again, raising one more backup error. The report must not
// deadlock, must not wake the schedule goroutine for the error its own report
// caused, and Close must report that last error once after closing the file.
func TestRotatingFileWriterSameWriterBackupErrorRecursionBound(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	path := filepath.Join(t.TempDir(), "test.log")
	backupErr := prepareFailingBackups(t, path)

	w, err := NewRotatingFileWriter(path, 1, 3, BufferSize(1024))
	requireFileWriter(t, err)

	capture := &lockedCaptureWriter{}
	internal := NewLoggerWithWriter(w) // the same writer is part of the internal logger
	internal.handlers[0].AddWriter(capture)
	oldLogger := internalLogger
	SetInternalLogger(internal)
	defer SetInternalLogger(oldLogger)

	// The backup failure is not a write failure: the record was accepted and
	// the main file rotated, so Write reports success.
	n, err := writeWithTimeout(t, w, []byte("x"))
	if n != 1 || err != nil {
		t.Fatalf("Write returned (%d, %v), expected (1, nil)", n, err)
	}
	waitForCount(t, capture.String, backupErr.Error(), 1)

	// The report rotated the writer and queued exactly one new backup error,
	// which must stay pending instead of feeding another report.
	time.Sleep(flushDuration * 3)
	requireCount(t, capture.String(), backupErr.Error(), 1)
	if pending, reporting := pendingBackupErrs(w); pending != 1 || reporting {
		t.Fatalf("pending backup errors = %d, reporting = %t; expected 1, false", pending, reporting)
	}

	// The first rotation moved "x" to .1, the report's rotation moved it to .2
	// and the report line to .1, then reopened the main file empty.
	if content, err := os.ReadFile(path); err != nil || len(content) != 0 {
		t.Fatalf("main file content is %q, err %v, expected an empty reopened file", content, err)
	}
	if content, err := os.ReadFile(path + ".2"); err != nil || string(content) != "x" {
		t.Errorf(".2 content is %q, err %v, expected the first record %q", content, err, "x")
	}
	if content, err := os.ReadFile(path + ".1"); err != nil || strings.Count(string(content), backupErr.Error()) != 1 {
		t.Errorf(".1 content %q, err %v, expected the reported backup error once", content, err)
	}

	// Close reports the pending error; its write through the closed writer
	// returns os.ErrClosed, which the internal Handler does not report.
	if err := closeWithTimeout(t, w); err != nil {
		t.Fatal(err)
	}
	requireCount(t, capture.String(), backupErr.Error(), 2)
	requireCount(t, capture.String(), os.ErrClosed.Error(), 0)
	if pending, _ := pendingBackupErrs(w); pending != 0 {
		t.Fatalf("Close left %d backup errors pending", pending)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	requireCount(t, capture.String(), backupErr.Error(), 2)
}

// TestRotatingFileWriterReportsBackupErrorsAsynchronously checks that Write
// returns before its backup error is reported, that the schedule goroutine
// reports every backup error exactly once, and that Close does not report them
// again.
func TestRotatingFileWriterReportsBackupErrorsAsynchronously(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	path := filepath.Join(t.TempDir(), "test.log")
	backupErr := prepareFailingBackups(t, path)

	w, err := NewRotatingFileWriter(path, 1, 3, BufferSize(1024))
	requireFileWriter(t, err)

	capture := newBlockingInternalWriter()
	oldLogger := internalLogger
	SetInternalLogger(NewLoggerWithWriter(capture))
	defer SetInternalLogger(oldLogger)

	// A synchronous report would block this Write in the internal writer.
	n, err := writeWithTimeout(t, w, []byte("x"))
	if n != 1 || err != nil {
		t.Fatalf("Write returned (%d, %v), expected (1, nil)", n, err)
	}
	select {
	case <-capture.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the schedule goroutine did not report the backup error")
	}
	requireCount(t, capture.String(), backupErr.Error(), 0)
	close(capture.release)
	waitForCount(t, capture.String, backupErr.Error(), 1)

	for i := 2; i <= 3; i++ {
		if n, err := writeWithTimeout(t, w, []byte("x")); n != 1 || err != nil {
			t.Fatalf("Write %d returned (%d, %v), expected (1, nil)", i, n, err)
		}
		waitForCount(t, capture.String, backupErr.Error(), i)
	}

	if err := closeWithTimeout(t, w); err != nil {
		t.Fatal(err)
	}
	requireCount(t, capture.String(), backupErr.Error(), 3)
}

// TestRotatingFileWriterPendingBackupErrorsCap holds the schedule goroutine in
// its first report while 300 more rotations fail a backup move. The writer
// keeps maxPendingBackupErrors of them, drops the rest, does not wake the busy
// reporter, and Close reports exactly the kept ones.
func TestRotatingFileWriterPendingBackupErrorsCap(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	path := filepath.Join(t.TempDir(), "test.log")
	backupErr := prepareFailingBackups(t, path)

	w, err := NewRotatingFileWriter(path, 1, 3, BufferSize(1024))
	requireFileWriter(t, err)

	capture := newBlockingInternalWriter()
	oldLogger := internalLogger
	SetInternalLogger(NewLoggerWithWriter(capture))
	defer SetInternalLogger(oldLogger)

	if n, err := writeWithTimeout(t, w, []byte("x")); n != 1 || err != nil {
		t.Fatalf("Write returned (%d, %v), expected (1, nil)", n, err)
	}
	select {
	case <-capture.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the schedule goroutine did not report the backup error")
	}

	const writes = 300
	for i := 0; i < writes; i++ {
		if n, err := writeWithTimeout(t, w, []byte("x")); n != 1 || err != nil {
			t.Fatalf("Write %d returned (%d, %v), expected (1, nil)", i, n, err)
		}
	}
	if pending, reporting := pendingBackupErrs(w); pending != maxPendingBackupErrors || !reporting {
		t.Fatalf("pending backup errors = %d, reporting = %t; expected %d, true", pending, reporting, maxPendingBackupErrors)
	}

	close(capture.release)
	waitForCount(t, capture.String, backupErr.Error(), 1)
	time.Sleep(flushDuration * 3)
	requireCount(t, capture.String(), backupErr.Error(), 1)
	if pending, reporting := pendingBackupErrs(w); pending != maxPendingBackupErrors || reporting {
		t.Fatalf("pending backup errors = %d, reporting = %t; expected %d, false", pending, reporting, maxPendingBackupErrors)
	}

	if err := closeWithTimeout(t, w); err != nil {
		t.Fatal(err)
	}
	requireCount(t, capture.String(), backupErr.Error(), 1+maxPendingBackupErrors)
}

// TestRotatingFileWriterReportsWithoutHoldingLock checks every path that
// reports a RotatingFileWriter error through the internal logger: the
// schedule goroutine's backup report, Close's pending report, and a Handler
// reporting the returned main error. The internal writer tries the rotating
// writer's lock on each record and fails the test if it is held.
func TestRotatingFileWriterReportsWithoutHoldingLock(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	backupPath := filepath.Join(t.TempDir(), "backup.log")
	backupErr := prepareFailingBackups(t, backupPath)
	backupWriter, err := NewRotatingFileWriter(backupPath, 1, 3, BufferSize(1024))
	requireFileWriter(t, err)
	mainWriter, mainPath := newMainFailRotatingWriter(t)

	var mu sync.Mutex
	var records []string
	var heldLocks int
	checked := []*RotatingFileWriter{backupWriter, mainWriter}
	internalWriter := writeFunc(func(p []byte) (int, error) {
		for _, w := range checked {
			if w.lock.TryLock() {
				w.lock.Unlock()
			} else {
				mu.Lock()
				heldLocks++
				mu.Unlock()
			}
		}
		mu.Lock()
		records = append(records, string(p))
		mu.Unlock()
		return len(p), nil
	})
	content := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(records, "")
	}
	oldLogger := internalLogger
	SetInternalLogger(NewLoggerWithWriter(internalWriter))
	defer SetInternalLogger(oldLogger)

	// Schedule goroutine report.
	if n, err := writeWithTimeout(t, backupWriter, []byte("x")); n != 1 || err != nil {
		t.Fatalf("Write returned (%d, %v), expected (1, nil)", n, err)
	}
	waitForCount(t, content, backupErr.Error(), 1)

	// Close report of an error queued without waking the schedule goroutine.
	closePending := errors.New("pending backup error reported by Close")
	backupWriter.lock.Lock()
	backupWriter.backupErrs = append(backupWriter.backupErrs, closePending)
	backupWriter.lock.Unlock()
	if err := closeWithTimeout(t, backupWriter); err != nil {
		t.Fatal(err)
	}
	requireCount(t, content(), closePending.Error(), 1)

	// Handler report of the returned main error.
	h := NewHandler(InfoLevel, ParseFormat("%m"))
	h.AddWriter(mainWriter)
	if !handleWithTimeout(t, h, &Record{level: InfoLevel, message: "x", tm: now()}) {
		t.Fatal("handler ignored an info record")
	}
	requireCount(t, content(), mainPath+".1", 1)

	mu.Lock()
	held, total := heldLocks, len(records)
	mu.Unlock()
	if total != 3 {
		t.Fatalf("internal logger recorded %d records, expected 3: %q", total, content())
	}
	if held != 0 {
		t.Fatalf("%d internal log records were written while a rotating writer lock was held", held)
	}
}

// TestRotatingFileWriterSameWriterMainError covers a main rename failure
// (path.1 is a directory) with the same writer installed in the internal
// logger. Write returns the original *os.LinkError without reporting it; a
// Handler reports it exactly once, and the internal logger's write of that
// report returns os.ErrClosed, which the internal Handler does not report.
func TestRotatingFileWriterSameWriterMainError(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	for _, viaHandler := range []bool{false, true} {
		name := "direct"
		if viaHandler {
			name = "handler"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "test.log")
			if err := os.Mkdir(path+".1", 0700); err != nil {
				t.Fatal(err)
			}

			w, err := NewRotatingFileWriter(path, 1, 1, BufferSize(1024))
			requireFileWriter(t, err)

			capture := &lockedCaptureWriter{}
			internal := NewLoggerWithWriter(w) // the same writer is part of the internal logger
			internal.handlers[0].AddWriter(capture)
			oldLogger := internalLogger
			SetInternalLogger(internal)
			defer SetInternalLogger(oldLogger)

			var n int
			if viaHandler {
				forwarder := &recordingForwarder{RotatingFileWriter: w}
				h := NewHandler(InfoLevel, ParseFormat("%m"))
				h.AddWriter(forwarder)
				if !handleWithTimeout(t, h, &Record{level: InfoLevel, message: "x", tm: now()}) {
					t.Fatal("handler ignored an info record")
				}
				if forwarder.writes != 1 {
					t.Fatalf("the Handler wrote %d times, expected once", forwarder.writes)
				}
				n, err = forwarder.n, forwarder.err
			} else {
				n, err = writeWithTimeout(t, w, []byte("x\n"))
			}
			if n != 2 {
				t.Errorf("Write returned %d bytes, expected 2", n)
			}
			linkErr, ok := err.(*os.LinkError)
			if !ok {
				t.Fatalf("Write returned %T, expected the original *os.LinkError", err)
			}
			if linkErr.Old != path || linkErr.New != path+".1" {
				t.Errorf("LinkError paths are (%q, %q), expected (%q, %q)", linkErr.Old, linkErr.New, path, path+".1")
			}
			want := 0
			if viaHandler {
				want = 1
			}
			requireCount(t, capture.String(), linkErr.Error(), want)
			requireCount(t, capture.String(), os.ErrClosed.Error(), 0)

			// The buffer was flushed before the rename failed, so the record is
			// in the file that could not be renamed.
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(content) != "x\n" {
				t.Errorf("main file content is %q, expected %q", content, "x\n")
			}

			if err := closeWithTimeout(t, w); err != nil {
				t.Fatal(err)
			}
			requireCount(t, capture.String(), linkErr.Error(), want)
		})
	}
}

// TestRotatingFileWriterHandlerReportsMainErrorOnce checks that the Handler
// reports the main rotation error once when its Write also returns it.
func TestRotatingFileWriterHandlerReportsMainErrorOnce(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.Mkdir(path+".1", 0700); err != nil {
		t.Fatal(err)
	}

	capture := &captureWriter{}
	internal := NewLoggerWithWriter(capture)
	oldLogger := internalLogger
	SetInternalLogger(internal)
	defer SetInternalLogger(oldLogger)

	w, err := NewRotatingFileWriter(path, 1, 1, BufferSize(1024))
	requireFileWriter(t, err)

	h := NewHandler(InfoLevel, ParseFormat("%m"))
	h.AddWriter(w)
	if !h.Handle(&Record{level: InfoLevel, message: "x", tm: now()}) {
		t.Fatal("handler ignored an info record")
	}

	if got := strings.Count(capture.String(), path+".1"); got != 1 {
		t.Fatalf("internal logger recorded the main error %d times, expected once: %q", got, capture.String())
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "x\n" {
		t.Errorf("main file content is %q, expected %q", content, "x\n")
	}

	h.Close()
}

// writeFunc adapts a function to io.WriteCloser, so a test can inject Write
// behavior without a named wrapper type.
type writeFunc func([]byte) (int, error)

func (f writeFunc) Write(p []byte) (int, error) { return f(p) }
func (f writeFunc) Close() error                { return nil }

// requireCount checks that want appears exactly n times in content.
func requireCount(t *testing.T, content, want string, n int) {
	t.Helper()
	if got := strings.Count(content, want); got != n {
		t.Fatalf("%q appears %d times, expected %d: %q", want, got, n, content)
	}
}

// newMainFailRotatingWriter returns a writer whose first write rotates into a
// directory, so the main rename fails with a real *os.LinkError.
func newMainFailRotatingWriter(t *testing.T) (*RotatingFileWriter, string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.Mkdir(path+".1", 0700); err != nil {
		t.Fatal(err)
	}
	w, err := NewRotatingFileWriter(path, 1, 1, BufferSize(1024))
	requireFileWriter(t, err)
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return w, path
}

// multiWriteError is a test-only multi-error so the suite can exercise the
// Unwrap() []error shape while the module stays at Go 1.19.
type multiWriteError []error

func (e multiWriteError) Error() string {
	msgs := make([]string, len(e))
	for i, err := range e {
		msgs[i] = err.Error()
	}
	return strings.Join(msgs, "; ")
}

func (e multiWriteError) Unwrap() []error { return e }

// TestLogErrorKeepsMultiErrorWhole checks that a merged writer error keeps its
// original text and is logged once as a whole.
func TestLogErrorKeepsMultiErrorWhole(t *testing.T) {
	capture := &captureWriter{}
	oldLogger := internalLogger
	SetInternalLogger(NewLoggerWithWriter(capture))
	t.Cleanup(func() { SetInternalLogger(oldLogger) })

	err := fmt.Errorf("plain context: %w", multiWriteError{
		errors.New("first failure"),
		errors.New("second failure"),
	})
	h := NewHandler(InfoLevel, ParseFormat("%m"))
	h.AddWriter(&errorReturningWriter{err: err})
	if !h.Handle(&Record{level: InfoLevel, message: "x", tm: now()}) {
		t.Fatal("handler ignored an info record")
	}
	requireCount(t, capture.String(), err.Error(), 1)
}

// TestLogErrorBoundsRecursionThroughForwardingWriter covers an internal logger
// whose writer forwards every record to a normal logger with a failing writer:
// each report fails again and reports again. The in-flight bound must stop the
// recursion after maxLogErrorsInFlight nested reports instead of overflowing
// the stack, and the counter must be back to zero afterwards.
func TestLogErrorBoundsRecursionThroughForwardingWriter(t *testing.T) {
	var failures atomic.Int32
	failing := NewHandler(InfoLevel, ParseFormat("%m"))
	failing.AddWriter(writeFunc(func([]byte) (int, error) {
		failures.Add(1)
		return 0, errors.New("disk full")
	}))
	normal := NewLogger(InfoLevel)
	normal.AddHandler(failing)

	internal := NewLogger(InfoLevel)
	forward := NewHandler(InfoLevel, ParseFormat("%m"))
	forward.AddWriter(writeFunc(func(p []byte) (int, error) {
		normal.Log(ErrorLevel, "", 0, string(p))
		return len(p), nil
	}))
	internal.AddHandler(forward)

	oldLogger := internalLogger
	SetInternalLogger(internal)
	t.Cleanup(func() { SetInternalLogger(oldLogger) })

	normal.Log(InfoLevel, "", 0, "first record")

	// The first write fails, then every admitted report writes once more.
	if got, want := failures.Load(), int32(1+maxLogErrorsInFlight); got != want {
		t.Errorf("failing writer was called %d times, expected %d", got, want)
	}
	if got := logErrorsInFlight.Load(); got != 0 {
		t.Errorf("%d logError calls are still counted in flight", got)
	}

	// The bound is released, so a later independent report still goes through.
	failures.Store(0)
	normal.Log(InfoLevel, "", 0, "second record")
	if got, want := failures.Load(), int32(1+maxLogErrorsInFlight); got != want {
		t.Errorf("second record: failing writer was called %d times, expected %d", got, want)
	}
}

// TestLogErrorDropsReportsBeyondInFlightBound pins down the cost of the
// in-flight bound: it is shared by all goroutines, so while
// maxLogErrorsInFlight reports are blocked in a slow internal writer, another
// goroutine's report is dropped without reaching the writer, and reporting
// resumes once they finish.
func TestLogErrorDropsReportsBeyondInFlightBound(t *testing.T) {
	release := make(chan struct{})
	var writes atomic.Int32
	internal := NewLogger(InfoLevel)
	blocking := NewHandler(InfoLevel, ParseFormat("%m"))
	blocking.AddWriter(writeFunc(func(p []byte) (int, error) {
		writes.Add(1)
		<-release
		return len(p), nil
	}))
	internal.AddHandler(blocking)

	oldLogger := internalLogger
	SetInternalLogger(internal)
	t.Cleanup(func() { SetInternalLogger(oldLogger) })

	var wg sync.WaitGroup
	wg.Add(maxLogErrorsInFlight)
	for i := 0; i < maxLogErrorsInFlight; i++ {
		go func() {
			defer wg.Done()
			logError(errors.New("blocked report"))
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for writes.Load() < maxLogErrorsInFlight {
		if time.Now().After(deadline) {
			close(release)
			t.Fatalf("only %d reports reached the internal writer, expected %d", writes.Load(), maxLogErrorsInFlight)
		}
		time.Sleep(time.Millisecond)
	}

	logError(errors.New("dropped report")) // returns at once: the bound is full
	if got := writes.Load(); got != maxLogErrorsInFlight {
		t.Errorf("internal writer received %d reports, expected the extra one to be dropped", got)
	}

	close(release)
	wg.Wait()
	if got := logErrorsInFlight.Load(); got != 0 {
		t.Fatalf("%d logError calls are still counted in flight", got)
	}
	logError(errors.New("later report"))
	if got, want := writes.Load(), int32(maxLogErrorsInFlight+1); got != want {
		t.Errorf("internal writer received %d reports, expected %d after the bound was released", got, want)
	}
}

// uncomparableError is an error value whose dynamic type cannot be compared, so
// a writer that tests errors with == would panic on it.
type uncomparableError struct {
	message string
	extra   []int
}

func (e uncomparableError) Error() string { return e.message }

// partialFailWriter accepts n bytes and returns a fixed error, so bufio.Write
// reports a real partial failure with 0 < n < len(p) and latches the error for
// the rotation that follows.
type partialFailWriter struct {
	n   int
	err error
}

func (w *partialFailWriter) Write(p []byte) (int, error) {
	n := w.n
	if n > len(p) {
		n = len(p)
	}
	return n, w.err
}

// TestRotatingFileWriterPartialWriteAtThresholdReportsOnce covers a partial
// bufio.Write failure that reaches the rotation threshold. rotate's first Flush
// returns the same sticky error. Write returns the original uncomparable value
// without reporting it, and a Handler reports it exactly once.
func TestRotatingFileWriterPartialWriteAtThresholdReportsOnce(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	sticky := uncomparableError{message: "partial buffered failure", extra: []int{1}}
	newWriter := func(t *testing.T) *RotatingFileWriter {
		t.Helper()
		w, err := NewRotatingFileWriter(filepath.Join(t.TempDir(), "test.log"), 4, 1, BufferSize(1024))
		requireFileWriter(t, err)
		t.Cleanup(func() { w.Close() })
		w.lock.Lock()
		w.buffer = bufio.NewWriterSize(&partialFailWriter{n: 5, err: sticky}, 8)
		w.lock.Unlock()
		return w
	}
	newCapture := func(t *testing.T) *captureWriter {
		t.Helper()
		capture := &captureWriter{}
		oldLogger := internalLogger
		SetInternalLogger(NewLoggerWithWriter(capture))
		t.Cleanup(func() { SetInternalLogger(oldLogger) })
		return capture
	}

	t.Run("direct", func(t *testing.T) {
		capture := newCapture(t)
		w := newWriter(t)

		n, err := writeWithTimeout(t, w, []byte("0123456789abcdef"))
		if n != 5 {
			t.Errorf("Write wrote %d bytes, expected 5", n)
		}
		if err == nil || err.Error() != sticky.Error() {
			t.Fatalf("Write returned %v, expected the sticky write error %q", err, sticky.Error())
		}
		if _, ok := err.(uncomparableError); !ok {
			t.Errorf("Write returned %T, expected the original uncomparableError", err)
		}
		requireCount(t, capture.String(), sticky.Error(), 0)
	})

	t.Run("handler", func(t *testing.T) {
		capture := newCapture(t)
		w := newWriter(t)
		forwarder := &recordingForwarder{RotatingFileWriter: w}
		h := NewHandler(InfoLevel, ParseFormat("%m"))
		h.AddWriter(forwarder)
		if !h.Handle(&Record{level: InfoLevel, message: "0123456789abcdef", tm: now()}) {
			t.Fatal("handler ignored an info record")
		}
		if forwarder.n != 5 {
			t.Errorf("handler write wrote %d bytes, expected 5", forwarder.n)
		}
		if _, ok := forwarder.err.(uncomparableError); !ok {
			t.Fatalf("Handler received %T, expected the original uncomparableError", forwarder.err)
		}
		requireCount(t, capture.String(), sticky.Error(), 1)
	})
}

// TestLogErrorReportsTypedNilWithoutUnwrap covers a non-nil error interface
// holding a nil *net.OpError returned to a Handler. logError reports its
// nil-safe Error() text once and does not call Unwrap on the nil receiver.
func TestLogErrorReportsTypedNilWithoutUnwrap(t *testing.T) {
	var opErr *net.OpError
	var typedNil error = opErr
	cases := []struct {
		name string
		err  error
	}{
		{name: "direct", err: typedNil},
		{name: "wrapped", err: fmt.Errorf("write: %w", typedNil)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			capture := &captureWriter{}
			oldLogger := internalLogger
			SetInternalLogger(NewLoggerWithWriter(capture))
			t.Cleanup(func() { SetInternalLogger(oldLogger) })

			h := NewHandler(InfoLevel, ParseFormat("%m"))
			h.AddWriter(&errorReturningWriter{err: tc.err})
			if !h.Handle(&Record{level: InfoLevel, message: "x", tm: now()}) {
				t.Fatal("handler ignored an info record")
			}
			requireCount(t, capture.String(), tc.err.Error(), 1)
		})
	}
}

// TestRotatingFileWriterTimerDoesNotRepeatFlushError covers a small write that
// arms the flush timer, followed by a write that fails or reaches the threshold
// and rotates. The second Write returns the sticky error without reporting it,
// and the timer must not report it either after the failed rotate cancels the
// pending flush.
func TestRotatingFileWriterTimerDoesNotRepeatFlushError(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	cases := []struct {
		name    string
		sticky  error
		sink    func(error) io.Writer
		payload []byte
		wantN   int
	}{
		{
			name:   "partial write",
			sticky: uncomparableError{message: "timer sticky failure", extra: []int{1}},
			sink: func(err error) io.Writer {
				return &partialFailWriter{n: 5, err: err}
			},
			payload: []byte("0123456789abcdef"),
		},
		{
			name:   "rotate flush",
			sticky: errors.New("timer rotate flush failure"),
			sink: func(err error) io.Writer {
				return &alwaysFailWriter{err: err}
			},
			payload: []byte("bcd"),
			wantN:   3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			capture := &lockedCaptureWriter{}
			oldLogger := internalLogger
			SetInternalLogger(NewLoggerWithWriter(capture))
			t.Cleanup(func() { SetInternalLogger(oldLogger) })

			w, err := NewRotatingFileWriter(filepath.Join(t.TempDir(), "test.log"), 4, 1, BufferSize(1024))
			requireFileWriter(t, err)
			t.Cleanup(func() { w.Close() })

			w.lock.Lock()
			w.buffer = bufio.NewWriterSize(tc.sink(tc.sticky), 8)
			w.lock.Unlock()

			// The small write fits the buffer and arms the flush timer.
			if n, err := w.Write([]byte("a")); n != 1 || err != nil {
				t.Fatalf("first Write returned (%d, %v), expected (1, nil)", n, err)
			}

			n, err := writeWithTimeout(t, w, tc.payload)
			if n == 0 || (tc.wantN > 0 && n != tc.wantN) || err == nil || err.Error() != tc.sticky.Error() {
				t.Fatalf("second Write returned (%d, %v), expected a partial write with %q", n, err, tc.sticky)
			}
			w.lock.Lock()
			updated := w.updated
			w.lock.Unlock()
			if updated {
				t.Error("the failed rotate left a pending flush notification")
			}
			requireCount(t, capture.String(), tc.sticky.Error(), 0)

			time.Sleep(flushDuration * 3)
			requireCount(t, capture.String(), tc.sticky.Error(), 0)
		})
	}
}

// TestRotatingFileWriterBufferedWriteErrorReportsOnce checks a buffered write
// failure below the rotation threshold. The Handler reports the returned error,
// the pending timer flush stays silent, and Close still returns the same error.
func TestRotatingFileWriterBufferedWriteErrorReportsOnce(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	sticky := uncomparableError{message: "buffered write failure", extra: []int{1}}
	capture := &lockedCaptureWriter{}
	oldLogger := internalLogger
	SetInternalLogger(NewLoggerWithWriter(capture))
	defer SetInternalLogger(oldLogger)

	w, err := NewRotatingFileWriter(filepath.Join(t.TempDir(), "test.log"), 64, 1, BufferSize(1024))
	requireFileWriter(t, err)
	started := false
	t.Cleanup(func() {
		if !started {
			started = true
			go w.schedule()
		}
		w.Close()
	})

	// Stop the schedule before arming the timer, so the injected failure cannot
	// race the Handler write. The queued update is consumed after the schedule
	// is restarted below.
	close(w.stopChan)
	<-w.stoppedChan
	w.stopChan = make(chan struct{})
	w.stoppedChan = make(chan struct{})

	w.lock.Lock()
	w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: sticky}, 8)
	w.lock.Unlock()
	if n, writeErr := w.Write([]byte("a")); n != 1 || writeErr != nil {
		t.Fatalf("first Write returned (%d, %v), expected (1, nil)", n, writeErr)
	}

	h := NewHandler(InfoLevel, ParseFormat("%m"))
	h.AddWriter(w)
	if !h.Handle(&Record{level: InfoLevel, message: "0123456789", tm: now()}) {
		t.Fatal("handler ignored an info record")
	}
	if got := strings.Count(capture.String(), sticky.Error()); got != 1 {
		t.Fatalf("Handler reported the buffered write error %d times, expected once: %q", got, capture.String())
	}

	started = true
	go w.schedule()
	time.Sleep(flushDuration * 3)
	if got := strings.Count(capture.String(), sticky.Error()); got != 1 {
		t.Fatalf("timer reported the buffered write error %d times, expected no duplicate: %q", got, capture.String())
	}

	closeErr := closeWithTimeout(t, w)
	if closeErr == nil || closeErr.Error() != sticky.Error() {
		t.Fatalf("Close returned %v, expected the sticky buffered write error %q", closeErr, sticky.Error())
	}
}

// TestBufferedFileWriterHandlerWriteErrorTimerSilent checks that a synchronous
// Handler report claims the sticky buffer error before the pending flush timer
// can report it again.
func TestBufferedFileWriterHandlerWriteErrorTimerSilent(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	sticky := uncomparableError{message: "buffered timer sticky failure", extra: []int{1}}
	capture := &lockedCaptureWriter{}
	oldLogger := internalLogger
	SetInternalLogger(NewLoggerWithWriter(capture))
	t.Cleanup(func() { SetInternalLogger(oldLogger) })

	w, err := NewBufferedFileWriter(filepath.Join(t.TempDir(), "test.log"), BufferSize(1024))
	requireFileWriter(t, err)
	t.Cleanup(func() { w.Close() })
	resume := stopFileWriterSchedule(t, w, w.schedule)

	w.lock.Lock()
	w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: sticky}, 8)
	w.lock.Unlock()
	if n, writeErr := w.Write([]byte("a")); n != 1 || writeErr != nil {
		t.Fatalf("first Write returned (%d, %v), expected (1, nil)", n, writeErr)
	}

	h := NewHandler(InfoLevel, ParseFormat("%m"))
	h.AddWriter(w)
	if !h.Handle(&Record{level: InfoLevel, message: "0123456789", tm: now()}) {
		t.Fatal("handler ignored an info record")
	}
	if got := strings.Count(capture.String(), sticky.Error()); got != 1 {
		t.Fatalf("Handler reported the buffered write error %d times, expected once: %q", got, capture.String())
	}

	resume()
	requireCountStableFor(t, capture.String, sticky.Error(), 1, flushDuration*3)
	if closeErr := w.Close(); closeErr == nil || closeErr.Error() != sticky.Error() {
		t.Fatalf("Close returned %v, expected the sticky buffered write error %q", closeErr, sticky.Error())
	}
}

// TestTimedRotatingFileWriterHandlerWriteErrorFlushTimerSilent checks the
// ordinary flush timer after a synchronous Handler report.
func TestTimedRotatingFileWriterHandlerWriteErrorFlushTimerSilent(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	sticky := uncomparableError{message: "timed flush timer sticky failure", extra: []int{1}}
	capture := &lockedCaptureWriter{}
	oldLogger := internalLogger
	SetInternalLogger(NewLoggerWithWriter(capture))
	t.Cleanup(func() { SetInternalLogger(oldLogger) })

	oldNextRotateDuration := nextRotateDuration
	nextRotateDuration = func(RotateDuration) time.Duration { return time.Hour }
	t.Cleanup(func() { nextRotateDuration = oldNextRotateDuration })

	w, err := NewTimedRotatingFileWriter(filepath.Join(t.TempDir(), "test"), RotateByDate, 1)
	requireFileWriter(t, err)
	t.Cleanup(func() { w.Close() })
	resume := stopFileWriterSchedule(t, &w.BufferedFileWriter, w.schedule)

	w.lock.Lock()
	w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: sticky}, 8)
	w.lock.Unlock()
	if n, writeErr := w.Write([]byte("a")); n != 1 || writeErr != nil {
		t.Fatalf("first Write returned (%d, %v), expected (1, nil)", n, writeErr)
	}

	h := NewHandler(InfoLevel, ParseFormat("%m"))
	h.AddWriter(w)
	if !h.Handle(&Record{level: InfoLevel, message: "0123456789", tm: now()}) {
		t.Fatal("handler ignored an info record")
	}
	if got := strings.Count(capture.String(), sticky.Error()); got != 1 {
		t.Fatalf("Handler reported the timed buffered write error %d times, expected once: %q", got, capture.String())
	}

	resume()
	requireCountStableFor(t, capture.String, sticky.Error(), 1, flushDuration*3)
	if closeErr := w.Close(); closeErr == nil || closeErr.Error() != sticky.Error() {
		t.Fatalf("Close returned %v, expected the sticky buffered write error %q", closeErr, sticky.Error())
	}
}

// TestTimedRotatingFileWriterHandlerWriteErrorRotateTimerSilent checks the
// periodic rotation timer after a synchronous Handler report.
func TestTimedRotatingFileWriterHandlerWriteErrorRotateTimerSilent(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	sticky := uncomparableError{message: "timed rotate timer sticky failure", extra: []int{1}}
	capture := &lockedCaptureWriter{}
	oldLogger := internalLogger
	SetInternalLogger(NewLoggerWithWriter(capture))
	t.Cleanup(func() { SetInternalLogger(oldLogger) })

	oldNextRotateDuration := nextRotateDuration
	nextRotateDuration = func(RotateDuration) time.Duration { return flushDuration / 4 }
	t.Cleanup(func() { nextRotateDuration = oldNextRotateDuration })

	w, err := NewTimedRotatingFileWriter(filepath.Join(t.TempDir(), "test"), RotateByDate, 1)
	requireFileWriter(t, err)
	t.Cleanup(func() { w.Close() })
	resume := stopFileWriterSchedule(t, &w.BufferedFileWriter, w.schedule)

	w.lock.Lock()
	w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: sticky}, 8)
	w.lock.Unlock()
	if n, writeErr := w.Write([]byte("a")); n != 1 || writeErr != nil {
		t.Fatalf("first Write returned (%d, %v), expected (1, nil)", n, writeErr)
	}

	h := NewHandler(InfoLevel, ParseFormat("%m"))
	h.AddWriter(w)
	if !h.Handle(&Record{level: InfoLevel, message: "0123456789", tm: now()}) {
		t.Fatal("handler ignored an info record")
	}
	if got := strings.Count(capture.String(), sticky.Error()); got != 1 {
		t.Fatalf("Handler reported the timed buffered write error %d times, expected once: %q", got, capture.String())
	}

	resume()
	requireCountStableFor(t, capture.String, sticky.Error(), 1, flushDuration*3)
	if closeErr := w.Close(); closeErr == nil || closeErr.Error() != sticky.Error() {
		t.Fatalf("Close returned %v, expected the sticky buffered write error %q", closeErr, sticky.Error())
	}
}

// TestTimedRotatingFileWriterFlushAndRotateClaimStickyError checks that the
// ordinary flush and periodic rotation paths do not both report one sticky
// buffer error, whichever path runs first.
func TestTimedRotatingFileWriterFlushAndRotateClaimStickyError(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	for _, tc := range []struct {
		name        string
		rotateFirst bool
	}{
		{name: "rotate first", rotateFirst: true},
		{name: "flush first", rotateFirst: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sticky := uncomparableError{message: "timed async sticky failure", extra: []int{1}}
			capture := &lockedCaptureWriter{}
			oldLogger := internalLogger
			SetInternalLogger(NewLoggerWithWriter(capture))
			t.Cleanup(func() { SetInternalLogger(oldLogger) })

			w, err := NewTimedRotatingFileWriter(filepath.Join(t.TempDir(), "test"), RotateByDate, 1)
			requireFileWriter(t, err)
			t.Cleanup(func() { w.Close() })
			resume := stopFileWriterSchedule(t, &w.BufferedFileWriter, w.schedule)

			w.lock.Lock()
			w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: sticky}, 8)
			w.lock.Unlock()
			if n, writeErr := w.Write([]byte("a")); n != 1 || writeErr != nil {
				t.Fatalf("Write returned (%d, %v), expected (1, nil)", n, writeErr)
			}

			timer := time.NewTimer(time.Hour)
			defer timer.Stop()

			requireSticky := func(path string, got error) {
				t.Helper()
				if got == nil || got.Error() != sticky.Error() {
					t.Fatalf("%s returned %v, expected the sticky error %q", path, got, sticky.Error())
				}
				if _, ok := got.(uncomparableError); !ok {
					t.Fatalf("%s returned %T, expected the original uncomparableError", path, got)
				}
			}

			reportRotate := func() {
				rotateErr, report := w.rotate(timer)
				requireSticky("rotate", rotateErr)
				if !report {
					t.Fatal("rotate returned report = false for the first sticky error")
				}
				logError(rotateErr)
			}
			reportFlush := func() {
				flushErr := w.flushOnTimer()
				requireSticky("flushOnTimer", flushErr)
				logError(flushErr)
			}

			if tc.rotateFirst {
				reportRotate()
				if flushErr := w.flushOnTimer(); flushErr != nil {
					t.Fatalf("flushOnTimer returned %v after rotate claimed the sticky error, expected nil", flushErr)
				}
			} else {
				reportFlush()
				rotateErr, report := w.rotate(timer)
				requireSticky("rotate", rotateErr)
				if report {
					t.Fatal("rotate returned report = true after flushOnTimer claimed the sticky error")
				}
			}

			requireCount(t, capture.String(), sticky.Error(), 1)
			resume()
			if closeErr := w.Close(); closeErr == nil || closeErr.Error() != sticky.Error() {
				t.Fatalf("Close returned %v, expected the sticky buffered write error %q", closeErr, sticky.Error())
			}
		})
	}
}

// TestTimedRotatingFileWriterTimerReportsFileErrors checks that the sticky
// buffer marker does not suppress unrelated file close or open errors from a
// periodic rotation.
func TestTimedRotatingFileWriterTimerReportsFileErrors(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	for _, tc := range []struct {
		name string
		run  func(t *testing.T, capture *lockedCaptureWriter)
	}{
		{
			name: "close",
			run: func(t *testing.T, capture *lockedCaptureWriter) {
				pathPrefix := filepath.Join(t.TempDir(), "test")
				oldNextRotateDuration := nextRotateDuration
				nextRotateDuration = func(RotateDuration) time.Duration { return time.Hour }
				t.Cleanup(func() { nextRotateDuration = oldNextRotateDuration })

				w, err := NewTimedRotatingFileWriter(pathPrefix, RotateByDate, 1)
				requireFileWriter(t, err)
				t.Cleanup(func() { w.Close() })
				resume := stopFileWriterSchedule(t, &w.BufferedFileWriter, w.schedule)

				w.lock.Lock()
				f := w.file
				if err := f.Close(); err != nil {
					w.lock.Unlock()
					t.Fatal(err)
				}
				closeErr := f.Close()
				w.lock.Unlock()
				if closeErr == nil {
					t.Skip("the platform does not report an error when closing a closed file")
				}

				nextRotateDuration = func(RotateDuration) time.Duration { return time.Millisecond }
				resume()
				waitForCount(t, capture.String, closeErr.Error(), 1)

				if err := w.Close(); err == nil || err.Error() != closeErr.Error() {
					t.Fatalf("Close returned %v, expected the file close error %v", err, closeErr)
				}
			},
		},
		{
			name: "open",
			run: func(t *testing.T, capture *lockedCaptureWriter) {
				pathPrefix := filepath.Join(t.TempDir(), "test")
				oldNow := now
				var clockMu sync.Mutex
				tm := time.Date(2018, 11, 19, 16, 12, 34, 56, time.Local)
				setNowFunc(func() time.Time {
					clockMu.Lock()
					defer clockMu.Unlock()
					return tm
				})
				t.Cleanup(func() { setNowFunc(oldNow) })

				oldNextRotateDuration := nextRotateDuration
				nextRotateDuration = func(RotateDuration) time.Duration { return time.Hour }
				t.Cleanup(func() { nextRotateDuration = oldNextRotateDuration })

				w, err := NewTimedRotatingFileWriter(pathPrefix, RotateByDate, 1)
				requireFileWriter(t, err)
				t.Cleanup(func() { w.Close() })
				resume := stopFileWriterSchedule(t, &w.BufferedFileWriter, w.schedule)

				blockedPath := pathPrefix + "-20181120.log"
				if err := os.Mkdir(blockedPath, 0700); err != nil {
					t.Fatal(err)
				}
				clockMu.Lock()
				tm = time.Date(2018, 11, 20, 16, 12, 34, 56, time.Local)
				clockMu.Unlock()
				_, openErr := openTimedRotatingFile(pathPrefix, RotateByDate)
				if openErr == nil {
					t.Fatal("openTimedRotatingFile succeeded with a directory at the target path")
				}

				nextRotateDuration = func(RotateDuration) time.Duration { return time.Millisecond }
				resume()
				waitForCount(t, capture.String, openErr.Error(), 1)

				w.lock.Lock()
				file, buffer := w.file, w.buffer
				w.lock.Unlock()
				if file != nil || buffer != nil {
					t.Fatalf("rotation open failure left file %v and buffer %v, expected both nil", file, buffer)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := &lockedCaptureWriter{}
			oldLogger := internalLogger
			SetInternalLogger(NewLoggerWithWriter(capture))
			t.Cleanup(func() { SetInternalLogger(oldLogger) })
			tc.run(t, capture)
		})
	}
}

// cappedRotatingForwarder forwards synchronously to its RotatingFileWriter and
// stops after limit forwards, so a recursive-reporting regression stays
// bounded instead of reporting forever. The schedule goroutine and Close may
// call it, so its counter is atomic.
type cappedRotatingForwarder struct {
	*RotatingFileWriter
	writes atomic.Int32
	limit  int32
}

func (w *cappedRotatingForwarder) Write(p []byte) (int, error) {
	if w.writes.Add(1) > w.limit {
		return len(p), nil
	}
	return w.RotatingFileWriter.Write(p)
}

// recordingForwarder records the result of forwarding one Write.
type recordingForwarder struct {
	*RotatingFileWriter
	writes int
	n      int
	err    error
}

func (w *recordingForwarder) Write(p []byte) (int, error) {
	w.writes++
	w.n, w.err = w.RotatingFileWriter.Write(p)
	return w.n, w.err
}

// forwardingRotatingWriter adds a user-defined Write without any state, so it
// can be shared by concurrent writers.
type forwardingRotatingWriter struct {
	*RotatingFileWriter
}

func (w *forwardingRotatingWriter) Write(p []byte) (int, error) {
	return w.RotatingFileWriter.Write(p)
}

// lockedCaptureWriter is a captureWriter that is safe for concurrent writes.
type lockedCaptureWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedCaptureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *lockedCaptureWriter) Close() error { return nil }

func (w *lockedCaptureWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// TestRotatingFileWriterWrapperReportsBackupErrorOnce covers a backup failure
// when the internal logger reaches the same RotatingFileWriter through a
// user-defined Write wrapper: the record still rotates, Write reports
// (1, nil), and the schedule goroutine reports the backup error once. The
// report's own rotation fails again; that error waits for Close instead of
// starting another report.
func TestRotatingFileWriterWrapperReportsBackupErrorOnce(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	path := filepath.Join(t.TempDir(), "test.log")
	backupErr := prepareFailingBackups(t, path)

	w, err := NewRotatingFileWriter(path, 1, 3, BufferSize(1024))
	requireFileWriter(t, err)

	forwarder := &cappedRotatingForwarder{RotatingFileWriter: w, limit: 3}
	capture := &lockedCaptureWriter{}
	internal := NewLoggerWithWriter(forwarder)
	internal.handlers[0].AddWriter(capture)
	oldLogger := internalLogger
	SetInternalLogger(internal)
	defer SetInternalLogger(oldLogger)

	n, err := writeWithTimeout(t, w, []byte("x"))
	if n != 1 || err != nil {
		t.Fatalf("Write returned (%d, %v), expected (1, nil)", n, err)
	}
	waitForCount(t, capture.String, backupErr.Error(), 1)
	time.Sleep(flushDuration * 3)
	requireCount(t, capture.String(), backupErr.Error(), 1)
	if got := forwarder.writes.Load(); got != 1 {
		t.Fatalf("wrapper Write was called %d times, expected once", got)
	}

	if content, err := os.ReadFile(path); err != nil || len(content) != 0 {
		t.Fatalf("main file content is %q, err %v, expected an empty reopened file", content, err)
	}
	if content, err := os.ReadFile(path + ".2"); err != nil || string(content) != "x" {
		t.Errorf(".2 content is %q, err %v, expected the first record %q", content, err, "x")
	}
	if content, err := os.ReadFile(path + ".1"); err != nil || !strings.Contains(string(content), backupErr.Error()) {
		t.Errorf(".1 content %q, err %v, expected the reported backup error", content, err)
	}

	if err := closeWithTimeout(t, w); err != nil {
		t.Fatal(err)
	}
	requireCount(t, capture.String(), backupErr.Error(), 2)
	if got := forwarder.writes.Load(); got != 2 {
		t.Fatalf("wrapper Write was called %d times, expected twice", got)
	}
}

// TestRotatingFileWriterWrapperHandlerReportsMainErrorOnce covers a main rename
// failure when a normal Handler reaches the writer through a user-defined Write
// wrapper: the writer returns the error without reporting it, the wrapper
// returns its original value, and the Handler reports it once.
func TestRotatingFileWriterWrapperHandlerReportsMainErrorOnce(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.Mkdir(path+".1", 0700); err != nil {
		t.Fatal(err)
	}

	capture := &captureWriter{}
	internal := NewLoggerWithWriter(capture)
	oldLogger := internalLogger
	SetInternalLogger(internal)
	defer SetInternalLogger(oldLogger)

	w, err := NewRotatingFileWriter(path, 1, 1, BufferSize(1024))
	requireFileWriter(t, err)

	forwarder := &recordingForwarder{RotatingFileWriter: w}
	h := NewHandler(InfoLevel, ParseFormat("%m"))
	h.AddWriter(forwarder)
	if !h.Handle(&Record{level: InfoLevel, message: "x", tm: now()}) {
		t.Fatal("handler ignored an info record")
	}

	var linkErr *os.LinkError
	if !errors.As(forwarder.err, &linkErr) {
		t.Fatalf("wrapper Write returned %v, expected an *os.LinkError", forwarder.err)
	}
	if got := strings.Count(capture.String(), linkErr.Error()); got != 1 {
		t.Fatalf("internal logger recorded the main error %d times, expected once: %q", got, capture.String())
	}
	if forwarder.writes != 1 || forwarder.n != len("x\n") {
		t.Fatalf("wrapper Write was called %d times and returned (%d, %v), expected one call returning (%d, %v)", forwarder.writes, forwarder.n, forwarder.err, len("x\n"), linkErr)
	}
	if linkErr.Old != path || linkErr.New != path+".1" {
		t.Errorf("LinkError paths are (%q, %q), expected (%q, %q)", linkErr.Old, linkErr.New, path, path+".1")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "x\n" {
		t.Errorf("main file content is %q, expected %q", content, "x\n")
	}

	h.Close()
}

// errorReturningWriter returns a fixed error from Write so the Handler reports
// it through logError.
type errorReturningWriter struct {
	err error
}

func (w *errorReturningWriter) Write(p []byte) (int, error) { return 0, w.err }
func (w *errorReturningWriter) Close() error                { return nil }

// TestRotatingFileWriterConcurrentWritesReportBackupErrors checks that the
// backup errors of concurrent writes are each reported exactly once by the
// schedule goroutine or Close. The 200 errors stay below
// maxPendingBackupErrors, so none may be dropped.
func TestRotatingFileWriterConcurrentWritesReportBackupErrors(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(path+".1", []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".2", 0700); err != nil {
		t.Fatal(err)
	}
	backupErr := os.Rename(path+".1", path+".2")
	if backupErr == nil {
		t.Skip("the platform allows renaming a file over a directory")
	}

	w, err := NewRotatingFileWriter(path, 1, 2, BufferSize(1024))
	requireFileWriter(t, err)

	capture := &lockedCaptureWriter{}
	internal := NewLoggerWithWriter(capture)
	oldLogger := internalLogger
	SetInternalLogger(internal)
	defer SetInternalLogger(oldLogger)

	forwarder := &forwardingRotatingWriter{RotatingFileWriter: w}

	const (
		goroutines = 8
		writes     = 25
	)
	var wg sync.WaitGroup
	errs := make(chan error, goroutines*writes)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < writes; j++ {
				if n, err := forwarder.Write([]byte("x")); err != nil {
					errs <- err
				} else if n != 1 {
					errs <- fmt.Errorf("Write wrote %d bytes, expected 1", n)
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	if err := closeWithTimeout(t, w); err != nil {
		t.Fatal(err)
	}

	// Every write rotates and every rotation fails to move .1 onto the .2
	// directory, so every error must be reported.
	expected := goroutines * writes
	if got := strings.Count(capture.String(), backupErr.Error()); got != expected {
		t.Fatalf("internal logger recorded the backup error %d times, expected %d: %q", got, expected, capture.String())
	}
}

// recordingRotatingWriter overrides Write so a test can prove Handler calls
// the wrapper's method instead of bypassing it with the embedded writer.
type recordingRotatingWriter struct {
	*RotatingFileWriter
	writes int
}

func (w *recordingRotatingWriter) Write(p []byte) (int, error) {
	w.writes++
	return w.RotatingFileWriter.Write(p)
}

func TestHandlerUsesRotatingWrapperWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewRotatingFileWriter(path, 1024, 2)
	requireFileWriter(t, err)

	wrapper := &recordingRotatingWriter{RotatingFileWriter: w}
	h := NewHandler(InfoLevel, ParseFormat("%m"))
	h.AddWriter(wrapper)
	if !h.Handle(&Record{level: InfoLevel, message: "wrapped", tm: now()}) {
		t.Fatal("handler ignored an info record")
	}
	if wrapper.writes != 1 {
		t.Fatalf("wrapper Write was called %d times, expected once", wrapper.writes)
	}

	h.Close()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "wrapped\n" {
		t.Errorf("file content is %q, expected %q", content, "wrapped\n")
	}
}

func TestTimedRotatingFileWriterByDate(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	dir := t.TempDir()
	pathPrefix := filepath.Join(dir, "test")

	tm := time.Date(2018, 11, 19, 16, 12, 34, 56, time.Local)
	var lock sync.RWMutex
	setNowFunc(func() time.Time {
		lock.RLock()
		now := tm
		lock.RUnlock()
		return now
	})
	var setNow = func(now time.Time) {
		lock.Lock()
		tm = now
		lock.Unlock()
	}

	oldNextRotateDuration := nextRotateDuration
	nextRotateDuration = func(rotateDuration RotateDuration) time.Duration {
		return flushDuration * 3
	}

	_, err := NewTimedRotatingFileWriter(pathPrefix, RotateByDate, 0)
	if err == nil {
		t.Errorf("NewTimedRotatingFileWriter with backupCount 0 is invalid")
	}

	w, err := NewTimedRotatingFileWriter(pathPrefix, RotateByDate, 2)
	requireFileWriter(t, err)
	path := pathPrefix + "-20181119.log"
	checkFileSize(t, path, 0)

	w.Write([]byte("123"))
	checkFileSize(t, path, 0)

	setNow(time.Date(2018, 11, 20, 16, 12, 34, 56, time.Local))
	time.Sleep(flushDuration * 2)
	checkFileSizeN(t, path, 3)

	time.Sleep(flushDuration * 2)
	path = pathPrefix + "-20181120.log"
	checkFileSizeN(t, path, 0)

	w.Write([]byte("4567"))
	setNow(time.Date(2018, 11, 21, 16, 12, 34, 56, time.Local))

	time.Sleep(flushDuration * 2)
	checkFileSizeN(t, path, 4)

	time.Sleep(flushDuration * 3)
	checkFileSizeN(t, path, 4)
	checkFileSizeN(t, pathPrefix+"-20181121.log", 0)

	setNow(time.Date(2018, 11, 22, 16, 12, 34, 56, time.Local))
	time.Sleep(flushDuration * 3)
	checkFileSizeN(t, pathPrefix+"-20181121.log", 0)
	_, err = os.Stat(pathPrefix + "-20181119.log")
	if !os.IsNotExist(err) {
		t.Error(err)
	}

	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if _, err := w.Write([]byte("closed")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("Write() after Close() error is %v, expected %v", err, os.ErrClosed)
	}
	setNowFunc(time.Now)
	nextRotateDuration = oldNextRotateDuration
}

func TestTimedRotatingFileWriterByHour(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	dir := t.TempDir()
	pathPrefix := filepath.Join(dir, "test")

	tm := time.Date(2018, 11, 19, 16, 12, 34, 56, time.Local)
	var lock sync.RWMutex
	setNowFunc(func() time.Time {
		lock.RLock()
		now := tm
		lock.RUnlock()
		return now
	})
	var setNow = func(now time.Time) {
		lock.Lock()
		tm = now
		lock.Unlock()
	}

	oldNextRotateDuration := nextRotateDuration
	nextRotateDuration = func(rotateDuration RotateDuration) time.Duration {
		return flushDuration * 3
	}

	w, err := NewTimedRotatingFileWriter(pathPrefix, RotateByHour, 2)
	requireFileWriter(t, err)
	path := pathPrefix + "-2018111916.log"
	checkFileSize(t, path, 0)

	w.Write([]byte("123"))
	checkFileSize(t, path, 0)

	setNow(time.Date(2018, 11, 19, 17, 12, 34, 56, time.Local))
	time.Sleep(flushDuration * 3)
	checkFileSizeN(t, path, 3)

	time.Sleep(flushDuration * 3)
	path = pathPrefix + "-2018111917.log"
	checkFileSizeN(t, path, 0)

	w.Write([]byte("4567"))
	setNow(time.Date(2018, 11, 19, 18, 12, 34, 56, time.Local))
	time.Sleep(flushDuration * 3)
	checkFileSizeN(t, path, 4)
	checkFileSizeN(t, pathPrefix+"-2018111918.log", 0)

	setNow(time.Date(2018, 11, 22, 16, 12, 34, 56, time.Local))
	time.Sleep(flushDuration * 3)
	checkFileSizeN(t, pathPrefix+"-2018112216.log", 0)
	_, err = os.Stat(pathPrefix + "-2018111916.log")
	if !os.IsNotExist(err) {
		t.Error(err)
	}

	w.Close()
	setNowFunc(time.Now)
	nextRotateDuration = oldNextRotateDuration
}

type badWriter struct{}

func (w *badWriter) Write(p []byte) (n int, err error) {
	return 0, io.ErrShortWrite
}

func (w *badWriter) Close() error {
	return nil
}

func TestBadWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "error.log")
	w, err := NewBufferedFileWriter(path)
	requireFileWriter(t, err)

	newLogger := NewLoggerWithWriter(w)
	oldLogger := internalLogger
	SetInternalLogger(newLogger)
	defer func() {
		SetInternalLogger(oldLogger)
		newLogger.Close()
	}()

	l := NewLoggerWithWriter(&badWriter{})
	l.Log(InfoLevel, "", 0, "test")
	l.Close()

	time.Sleep(flushDuration * 2)

	content, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	size := len(content)
	if size == 0 {
		t.Error("log is empty")
		return
	}

	if !strings.Contains(string(content), io.ErrShortWrite.Error()) {
		t.Error("bad writer raised no error")
		return
	}
}

func TestTimedRotatingFileWriterPurgeKeepsUnrelatedFiles(t *testing.T) {
	dir := t.TempDir()
	pathPrefix := filepath.Join(dir, "test")

	files := []string{
		pathPrefix + "-20181119.log",
		pathPrefix + "-20181120.log",
		pathPrefix + "-20181121.log",
		pathPrefix + "-20181122.log",
		pathPrefix + "-keep.txt",
		pathPrefix + "-201811.log",
		pathPrefix + "-201811221.log",
	}
	for _, file := range files {
		if err := os.WriteFile(file, []byte("x"), 0644); err != nil {
			t.Error(err)
		}
	}

	w := &TimedRotatingFileWriter{
		pathPrefix:     pathPrefix,
		rotateDuration: RotateByDate,
		backupCount:    1,
	}
	w.purge()

	for _, file := range files[4:] {
		if _, err := os.Stat(file); err != nil {
			t.Errorf("%s should not be purged: %v", file, err)
		}
	}
}

func TestTimedRotatingFileWriterPurgeKeepsUnrelatedHourlyFiles(t *testing.T) {
	dir := t.TempDir()
	pathPrefix := filepath.Join(dir, "test")

	files := []string{
		pathPrefix + "-2018111916.log",
		pathPrefix + "-2018111917.log",
		pathPrefix + "-2018111918.log",
		pathPrefix + "-2018112216.log",
		pathPrefix + "-keep.txt",
		pathPrefix + "-20181122.log",
		pathPrefix + "-201811221.log",
		pathPrefix + "-201811221600.log",
	}
	for _, file := range files {
		if err := os.WriteFile(file, []byte("x"), 0644); err != nil {
			t.Error(err)
		}
	}

	w := &TimedRotatingFileWriter{
		pathPrefix:     pathPrefix,
		rotateDuration: RotateByHour,
		backupCount:    1,
	}
	w.purge()

	for _, file := range files[4:] {
		if _, err := os.Stat(file); err != nil {
			t.Errorf("%s should not be purged: %v", file, err)
		}
	}
}

func TestNextRotateDuration(t *testing.T) {
	if nextRotateDuration(RotateByDate) > time.Hour*24 {
		t.Errorf("nextRotateDuration(RotateByDate) longer than 1 day")
	}
	if nextRotateDuration(RotateByHour) > time.Hour {
		t.Errorf("nextRotateDuration(RotateByHour) longer than 1 hour")
	}
}

func TestConcurrentFileWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewConcurrentFileWriter(path, BufferSize(1024*1024))
	requireFileWriter(t, err)

	f, err := os.Open(path)
	if err != nil {
		t.Error(err)
	}
	stat, err := f.Stat()
	if err != nil {
		t.Error(err)
	}
	if stat.Size() != 0 {
		t.Errorf("file size are %d bytes", stat.Size())
	}

	n, err := w.Write([]byte("test"))
	if err != nil {
		t.Error(err)
	}
	if n != 4 {
		t.Errorf("write %d bytes, expected 4", n)
	}

	buf := make([]byte, defaultBufferSize)
	for i := 0; i < maxRetryCount; i++ {
		n, err = f.Read(buf)
		if err != nil {
			if i == maxRetryCount-1 {
				t.Error(err)
			} else {
				time.Sleep(flushDuration)
				continue
			}
		} else {
			break
		}
	}
	if n != 4 {
		t.Errorf("read %d bytes, expected 4", n)
	}
	bs := string(buf[:4])
	if bs != "test" {
		t.Error("read bytes are " + bs)
	}

	var count = w.cpuCount
	if count < 4 {
		count = 4
	} else if count > 10 {
		count = 10
	}

	wg := sync.WaitGroup{}
	wg.Add(count)
	const writeCount = 10000
	var dataSize int
	for i := 0; i < count; i++ {
		data := []byte("test" + strconv.Itoa(i) + "\n")
		dataSize = len(data)
		go func() {
			for j := 0; j < writeCount; j++ {
				w.Write(data)
			}
			wg.Done()
		}()
	}
	wg.Wait()

	if err := w.Close(); err != nil {
		t.Error(err)
	}

	for i := 0; i < maxRetryCount; i++ {
		time.Sleep(flushDuration)
		n, err = f.Read(buf)
		if err != nil {
			if i == maxRetryCount-1 {
				t.Error(err)
			} else {
				continue
			}
		} else {
			break
		}
	}
	if n != count*dataSize*writeCount {
		t.Fatalf("read %d bytes, expected %d bytes", n, count*dataSize*writeCount)
	}

	lines := bytes.Split(buf[:n], []byte{'\n'})
	if len(lines) != count*writeCount+1 {
		t.Fatalf("read %d lines, expected %d lines", len(lines), count*writeCount+1)
	}
	if len(lines[count*writeCount]) != 0 {
		t.Error("last part is not empty")
	}
	lines = lines[:count*writeCount]
	for i, line := range lines {
		if len(line) != dataSize-1 {
			t.Errorf("length of line %d is %d, expected %d", i, len(line), dataSize-1)
		}
	}

	f.Close()
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if _, err := w.Write([]byte("closed")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("Write() after Close() error is %v, expected %v", err, os.ErrClosed)
	}
}

func TestConcurrentFileWriterLazyBuffersAndCloseRelease(t *testing.T) {
	w, err := NewConcurrentFileWriter(filepath.Join(t.TempDir(), "test.log"), BufferSize(1024))
	requireFileWriter(t, err)
	if w.cpuCount != runtime.GOMAXPROCS(0) {
		t.Fatalf("shard count is %d, expected GOMAXPROCS %d", w.cpuCount, runtime.GOMAXPROCS(0))
	}
	// A 1 KiB buffer split across shards floors at minShardBufferSize.
	if w.shardBufferSize != minShardBufferSize {
		t.Fatalf("shard buffer size is %d, expected floor %d", w.shardBufferSize, minShardBufferSize)
	}
	for i, buffer := range w.buffers {
		if buffer != nil {
			t.Fatalf("buffer %d was allocated before first write", i)
		}
	}

	if _, err := w.Write([]byte("test")); err != nil {
		t.Fatal(err)
	}
	allocated := 0
	for _, buffer := range w.buffers {
		if buffer != nil {
			allocated++
		}
	}
	if allocated == 0 {
		t.Fatal("no shard buffer was allocated after Write")
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if w.buffers != nil {
		t.Fatal("Close should release shard buffers")
	}
	if w.buffer != nil {
		t.Fatal("Close should release the aggregate buffer")
	}
}

func TestConcurrentFileWriterGOMAXPROCSIncrease(t *testing.T) {
	old := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(old)

	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewConcurrentFileWriter(path, BufferSize(1024))
	requireFileWriter(t, err)
	if w.cpuCount != 1 {
		t.Fatalf("writer should be created with one shard, got %d", w.cpuCount)
	}

	newMax := old
	if newMax < 4 {
		newMax = 4
	}
	runtime.GOMAXPROCS(newMax)

	const goroutines = 32
	const writes = 100
	data := []byte("test\n")
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < writes; j++ {
				if _, err := w.Write(data); err != nil {
					t.Errorf("Write failed: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	expectedSize := int64(goroutines * writes * len(data))
	if stat.Size() != expectedSize {
		t.Fatalf("file size is %d, expected %d", stat.Size(), expectedSize)
	}
}

func TestConcurrentFileWriterShardBufferScaling(t *testing.T) {
	old := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(old)

	const bufferSize = 1024 * 1024
	w, err := NewConcurrentFileWriter(filepath.Join(t.TempDir(), "test.log"), BufferSize(bufferSize))
	requireFileWriter(t, err)
	defer w.Close()

	if w.cpuCount != 4 {
		t.Fatalf("shard count is %d, expected 4", w.cpuCount)
	}
	// The buffer budget is split across shards, so the total preallocated memory
	// stays ~bufferSize regardless of core count instead of bufferSize per shard.
	if want := uint32(bufferSize) / 4; w.shardBufferSize != want {
		t.Fatalf("shard buffer size is %d, expected %d", w.shardBufferSize, want)
	}
}

// fileWriterOpener describes a constructor that creates or reopens a log file.
type fileWriterOpener struct {
	name string
	open func(path string) (io.Closer, error)
}

// fileWriterOpeners lists every constructor that goes through openLogFile, so the
// permission and symbolic link tests cover all creation paths.
func fileWriterOpeners() []fileWriterOpener {
	return []fileWriterOpener{
		{"NewFileWriter", func(path string) (io.Closer, error) { return NewFileWriter(path) }},
		{"NewBufferedFileWriter", func(path string) (io.Closer, error) { return NewBufferedFileWriter(path) }},
		{"NewConcurrentFileWriter", func(path string) (io.Closer, error) { return NewConcurrentFileWriter(path) }},
		{"NewRotatingFileWriter", func(path string) (io.Closer, error) { return NewRotatingFileWriter(path, 1024, 2) }},
	}
}

func skipUnlessFileWriterSupported(t *testing.T) {
	t.Helper()
	if !fileWriterSupported {
		t.Skip("file writers are not supported on this platform")
	}
}

func skipUnlessUnixMode(t *testing.T) {
	t.Helper()
	skipUnlessFileWriterSupported(t)
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not report Unix permission bits")
	}
}

func TestFileWriterCreatesPrivateFiles(t *testing.T) {
	skipUnlessUnixMode(t)

	for _, opener := range fileWriterOpeners() {
		t.Run(opener.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "test.log")
			w, err := opener.open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()

			stat, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := stat.Mode().Perm(); got&0077 != 0 {
				t.Errorf("%s created a file with mode %o, expected no group or other permission bits", opener.name, got)
			}
		})
	}
}

func TestTimedRotatingFileWriterCreatesPrivateFile(t *testing.T) {
	skipUnlessUnixMode(t)

	pathPrefix := filepath.Join(t.TempDir(), "test")
	setNowFunc(func() time.Time { return time.Date(2018, 11, 19, 16, 12, 34, 56, time.Local) })
	defer setNowFunc(time.Now)

	w, err := NewTimedRotatingFileWriter(pathPrefix, RotateByDate, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	stat, err := os.Stat(pathPrefix + "-20181119.log")
	if err != nil {
		t.Fatal(err)
	}
	if got := stat.Mode().Perm(); got&0077 != 0 {
		t.Errorf("timed rotating file mode is %o, expected no group or other permission bits", got)
	}
}

func TestRotatingFileWriterRotationCreatesPrivateFile(t *testing.T) {
	skipUnlessUnixMode(t)

	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewRotatingFileWriter(path, 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	// Reaching maxSize rotates synchronously, so the reopen already happened.
	if _, err := w.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{path, path + ".1"} {
		stat, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := stat.Mode().Perm(); got&0077 != 0 {
			t.Errorf("%s has mode %o, expected no group or other permission bits", p, got)
		}
	}
}

func TestFileWriterKeepsExistingFileModeAndContent(t *testing.T) {
	skipUnlessUnixMode(t)

	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(path, []byte("pre"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}

	w, err := NewFileWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("post")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := stat.Mode().Perm(); got != 0644 {
		t.Errorf("existing file mode changed to %o, expected 644", got)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "prepost" {
		t.Errorf("file content is %q, expected %q", content, "prepost")
	}
}

func TestFileWriterRejectsSymlinkTarget(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	dir := t.TempDir()
	target := filepath.Join(dir, "target.log")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}

	for i, opener := range fileWriterOpeners() {
		t.Run(opener.name, func(t *testing.T) {
			link := filepath.Join(dir, "link"+strconv.Itoa(i)+".log")
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symbolic links are not available: %v", err)
			}

			w, err := opener.open(link)
			if err == nil {
				w.Close()
				t.Fatalf("%s opened a symbolic link", opener.name)
			}

			content, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if string(content) != "keep" {
				t.Errorf("link target content is %q, expected %q", content, "keep")
			}
			stat, err := os.Lstat(link)
			if err != nil {
				t.Fatal(err)
			}
			if stat.Mode()&os.ModeSymlink == 0 {
				t.Error("the symbolic link was replaced by a regular file")
			}
		})
	}
}

func TestFileWriterRejectsDanglingSymlink(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	dir := t.TempDir()

	for i, opener := range fileWriterOpeners() {
		t.Run(opener.name, func(t *testing.T) {
			missing := filepath.Join(dir, "missing"+strconv.Itoa(i)+".log")
			link := filepath.Join(dir, "dangling"+strconv.Itoa(i)+".log")
			if err := os.Symlink(missing, link); err != nil {
				t.Skipf("symbolic links are not available: %v", err)
			}

			w, err := opener.open(link)
			if err == nil {
				w.Close()
				t.Fatalf("%s created a file through a dangling symbolic link", opener.name)
			}
			if _, err := os.Stat(missing); !os.IsNotExist(err) {
				t.Errorf("link target was created, stat error is %v", err)
			}
		})
	}
}

func TestTimedRotatingFileWriterRejectsSymlinkTarget(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	dir := t.TempDir()
	pathPrefix := filepath.Join(dir, "test")
	setNowFunc(func() time.Time { return time.Date(2018, 11, 19, 16, 12, 34, 56, time.Local) })
	defer setNowFunc(time.Now)

	victim := filepath.Join(dir, "victim.log")
	if err := os.WriteFile(victim, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, pathPrefix+"-20181119.log"); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}

	if w, err := NewTimedRotatingFileWriter(pathPrefix, RotateByDate, 2); err == nil {
		w.Close()
		t.Fatal("NewTimedRotatingFileWriter opened a symbolic link")
	}

	content, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "keep" {
		t.Errorf("link target content is %q, expected %q", content, "keep")
	}
}

func TestConcurrentFileWriterQueueLimit(t *testing.T) {
	const limit = 4096

	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewConcurrentFileWriter(path, BufferSize(limit))
	requireFileWriter(t, err)
	if w.queueLimit != limit {
		t.Fatalf("queue limit is %d, expected the configured buffer size %d", w.queueLimit, limit)
	}

	// Hold the drain so the queue state below is deterministic. Writes in this
	// block must fit in the budget: a full queue would wait for this same lock.
	w.acquireDrain()

	payload := bytes.Repeat([]byte("a"), limit/4)
	for i := 0; i < 4; i++ {
		if _, err := w.Write(payload); err != nil {
			w.releaseDrain()
			t.Fatalf("Write %d failed: %v", i, err)
		}
	}

	w.queueMu.Lock()
	queued := w.queuedBytes
	w.queueMu.Unlock()
	if queued != limit {
		w.releaseDrain()
		t.Fatalf("queued bytes are %d, expected the full budget %d", queued, limit)
	}

	blocked := make(chan error, 1)
	go func() {
		_, err := w.Write([]byte("!"))
		blocked <- err
	}()

	select {
	case err := <-blocked:
		w.releaseDrain()
		t.Fatalf("Write returned %v while the queue budget was exhausted", err)
	case <-time.After(flushDuration / 2):
	}

	w.releaseDrain()

	select {
	case err := <-blocked:
		if err != nil {
			t.Fatalf("blocked Write failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked Write did not complete after the queue was drained")
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Size() != limit+1 {
		t.Errorf("file holds %d bytes, expected %d", stat.Size(), limit+1)
	}
}

func TestConcurrentFileWriterLargeWrite(t *testing.T) {
	const limit = 1024

	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewConcurrentFileWriter(path, BufferSize(limit))
	requireFileWriter(t, err)
	defer w.Close()

	queued := bytes.Repeat([]byte("q"), limit/2)
	if _, err := w.Write(queued); err != nil {
		t.Fatalf("queued Write failed: %v", err)
	}

	large := bytes.Repeat([]byte("L"), limit*4)
	n, err := w.Write(large)
	if err != nil {
		t.Fatalf("large Write failed: %v", err)
	}
	if n != len(large) {
		t.Fatalf("large Write wrote %d bytes, expected %d", n, len(large))
	}

	// A record larger than the budget bypasses the queue: the pending records
	// are drained before it, and it is written synchronously, so a successful
	// return means the file already holds everything written before it.
	expected := append(append([]byte{}, queued...), large...)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content, expected) {
		t.Fatalf("file holds %d bytes, expected %d queued bytes followed by the %d-byte record", len(content), len(queued), len(large))
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if content, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content, expected) {
		t.Errorf("file holds %d bytes after Close, expected %d", len(content), len(expected))
	}
}

// TestConcurrentFileWriterQueueLimitUnderLoad checks the queue budget while
// writers contend for it. With the drain right and every shard lock held, the
// shard buffers never hold more bytes than were admitted, and the admitted bytes
// never exceed the configured buffer size.
func TestConcurrentFileWriterQueueLimitUnderLoad(t *testing.T) {
	const (
		limit      = 1024
		goroutines = 8
		writes     = 400
	)

	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewConcurrentFileWriter(path, BufferSize(limit))
	requireFileWriter(t, err)
	if w.queueLimit != limit {
		t.Fatalf("queue limit is %d, expected %d", w.queueLimit, limit)
	}

	// Set before any Write starts, so the hook is never read concurrently with
	// this assignment.
	var waits atomic.Int64
	w.drainWaitHook = func() { waits.Add(1) }

	stop := make(chan struct{})
	checked := make(chan int, 1)
	go func() {
		checks := 0
		defer func() { checked <- checks }()
		for {
			select {
			case <-stop:
				return
			default:
			}

			// Holding the drain right keeps a drain from sitting between moving
			// shard bytes out and returning their budget; holding every shard
			// lock freezes the shard contents.
			w.acquireDrain()
			for i := range w.locks {
				w.locks[i].Lock()
			}
			shardBytes := 0
			for _, buffer := range w.buffers {
				if buffer != nil {
					shardBytes += buffer.Len()
				}
			}
			w.queueMu.Lock()
			queued := w.queuedBytes
			w.queueMu.Unlock()
			for i := range w.locks {
				w.locks[i].Unlock()
			}
			w.releaseDrain()

			checks++
			if shardBytes > queued || queued > limit {
				t.Errorf("check %d: shard buffers hold %d bytes and %d bytes are admitted; expected shard bytes <= admitted <= %d", checks, shardBytes, queued, limit)
				return
			}
			runtime.Gosched()
		}
	}()

	lines := make([][]string, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < writes; j++ {
				// Vary the record size so admissions do not line up with the
				// budget.
				line := fmt.Sprintf("g%02d-w%04d-%s", id, j, strings.Repeat("x", j%97))
				record := line + "\n"
				n, err := w.Write([]byte(record))
				if err != nil {
					t.Errorf("Write failed: %v", err)
					return
				}
				if n != len(record) {
					t.Errorf("Write returned %d bytes, expected %d", n, len(record))
					return
				}
				lines[id] = append(lines[id], line)
			}
		}(i)
	}
	wg.Wait()
	close(stop)
	checks := <-checked

	if err := w.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if checks == 0 {
		t.Fatal("the queue budget was never checked while writers were running")
	}
	if waits.Load() == 0 {
		t.Fatal("no Write waited for queue room, so the budget was never contended")
	}

	var expected []string
	for _, sequence := range lines {
		expected = append(expected, sequence...)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	requireLinesExactlyOnce(t, string(content), expected)
}

// TestConcurrentFileWriterDirectWriteOrderUnderLoad checks the order that a
// record larger than the queue budget guarantees to its own goroutine while
// other goroutines keep the queue busy: everything the goroutine wrote before
// that record is in the file before it, and everything it wrote afterwards
// follows it. Queued records of one goroutine can still be reordered among
// themselves when the goroutine moves to another P, so only the direct records
// are used as fences.
func TestConcurrentFileWriterDirectWriteOrderUnderLoad(t *testing.T) {
	const (
		limit       = 1024 // the smallest buffer size BufferSize accepts
		goroutines  = 6
		writes      = 300
		directEvery = 25
	)

	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewConcurrentFileWriter(path, BufferSize(limit))
	requireFileWriter(t, err)
	if w.queueLimit != limit {
		t.Fatalf("queue limit is %d, expected %d", w.queueLimit, limit)
	}

	lineFor := func(id, j int) string {
		line := fmt.Sprintf("g%02d-w%04d", id, j)
		if j%directEvery == directEvery-1 {
			// Longer than the whole budget, so Write takes the direct path.
			line += "-" + strings.Repeat("L", limit)
		}
		return line
	}

	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < writes; j++ {
				record := lineFor(id, j) + "\n"
				n, err := w.Write([]byte(record))
				if err != nil {
					t.Errorf("Write failed: %v", err)
					return
				}
				if n != len(record) {
					t.Errorf("Write returned %d bytes, expected %d", n, len(record))
					return
				}
			}
		}(i)
	}
	wg.Wait()
	if err := w.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if t.Failed() {
		return
	}

	var expected []string
	for id := 0; id < goroutines; id++ {
		for j := 0; j < writes; j++ {
			expected = append(expected, lineFor(id, j))
		}
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	requireLinesExactlyOnce(t, string(content), expected)

	// positions[id][j] is the line index of record j of goroutine id.
	positions := make([][]int, goroutines)
	for id := range positions {
		positions[id] = make([]int, writes)
	}
	for index, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
		id, err := strconv.Atoi(line[1:3])
		if err != nil {
			t.Fatalf("line %d has no goroutine id: %q", index, line[:9])
		}
		j, err := strconv.Atoi(line[5:9])
		if err != nil {
			t.Fatalf("line %d has no write index: %q", index, line[:9])
		}
		positions[id][j] = index
	}

	for id, sequence := range positions {
		// suffixMin[j] is the earliest line holding any record from j on.
		suffixMin := make([]int, writes+1)
		suffixMin[writes] = goroutines * writes // past every line index
		for j := writes - 1; j >= 0; j-- {
			suffixMin[j] = sequence[j]
			if suffixMin[j+1] < suffixMin[j] {
				suffixMin[j] = suffixMin[j+1]
			}
		}
		prefixMax := -1
		for j, position := range sequence {
			if j%directEvery == directEvery-1 {
				if prefixMax > position {
					t.Errorf("goroutine %d: a record written before direct record %d is at line %d, after it at line %d", id, j, prefixMax, position)
				}
				if suffixMin[j+1] < position {
					t.Errorf("goroutine %d: a record written after direct record %d is at line %d, before it at line %d", id, j, suffixMin[j+1], position)
				}
			}
			if position > prefixMax {
				prefixMax = position
			}
		}
	}
}

func TestConcurrentFileWriterCloseCoversSuccessfulWrites(t *testing.T) {
	const (
		bufferSize = 2048
		goroutines = 8
		writes     = 200
	)

	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewConcurrentFileWriter(path, BufferSize(bufferSize))
	requireFileWriter(t, err)

	successes := make([][]int, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < writes; j++ {
				line := fmt.Sprintf("g%02d-w%04d\n", id, j)
				n, err := w.Write([]byte(line))
				if err != nil {
					if !errors.Is(err, os.ErrClosed) {
						t.Errorf("Write failed: %v", err)
					}
					return
				}
				if n != len(line) {
					t.Errorf("Write returned %d bytes, expected %d", n, len(line))
					return
				}
				successes[id] = append(successes[id], j)
			}
		}(i)
	}

	time.Sleep(time.Millisecond) // let Close race with the writers
	if err := w.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	wg.Wait()

	var expected []string
	var expectedBytes int
	for id, sequence := range successes {
		for _, j := range sequence {
			line := fmt.Sprintf("g%02d-w%04d\n", id, j)
			expected = append(expected, strings.TrimSuffix(line, "\n"))
			expectedBytes += len(line)
		}
	}
	if expectedBytes == 0 {
		t.Fatal("no write was acknowledged")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(content) != expectedBytes {
		t.Errorf("file holds %d bytes, but %d bytes were acknowledged", len(content), expectedBytes)
	}
	requireLinesExactlyOnce(t, string(content), expected)

	w.queueMu.Lock()
	queued := w.queuedBytes
	w.queueMu.Unlock()
	if queued != 0 {
		t.Errorf("%d bytes are still queued after Close", queued)
	}
}

func TestConcurrentFileWriterCloseWakesBlockedWriters(t *testing.T) {
	const limit = 1024

	path := filepath.Join(t.TempDir(), "test.log")
	w := newControlledConcurrentFileWriter(t, path, limit)

	// Fill the budget while holding the only drain right, so the next Write has
	// to wait for it. Every exit path returns the right.
	accepted := bytes.Repeat([]byte("a"), limit)
	w.acquireDrain()
	released := false
	release := func() {
		if !released {
			released = true
			w.releaseDrain()
		}
	}
	defer release()

	if _, err := w.Write(accepted); err != nil {
		t.Fatal(err)
	}

	reachedWait := make(chan struct{})
	w.drainWaitHook = func() { close(reachedWait) }
	blocked := make(chan writeResult, 1)
	go func() {
		n, err := w.Write([]byte("blocked"))
		blocked <- writeResult{n: n, err: err}
	}()

	select {
	case <-reachedWait:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked Write did not reach the drain wait")
	}

	// The queue is full and the drain right is held, so the write cannot be
	// admitted.
	w.queueMu.Lock()
	queued, admitted := w.queuedBytes, w.admitted.Load()
	w.queueMu.Unlock()
	if queued != limit || admitted != 0 {
		t.Fatalf("queue holds %d bytes with %d admitted writes, expected %d bytes and no admission", queued, admitted, limit)
	}
	select {
	case result := <-blocked:
		t.Fatalf("blocked Write returned (%d, %v) while the drain right was held", result.n, result.err)
	default:
	}

	closed := make(chan error, 1)
	go func() { closed <- w.Close() }()

	// Close must wake the write without taking the drain right: the write is
	// not admitted, so it must not wait for the slow I/O of the current holder.
	select {
	case result := <-blocked:
		if result.n != 0 || !errors.Is(result.err, os.ErrClosed) {
			t.Fatalf("blocked Write returned (%d, %v), expected (0, %v)", result.n, result.err, os.ErrClosed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked Write was not woken by Close while the drain right was held")
	}

	release()

	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not complete")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content, accepted) {
		t.Errorf("file holds %d bytes, expected exactly the %d acknowledged bytes", len(content), len(accepted))
	}
}

// TestConcurrentFileWriterWaitersSkipRedundantDrain covers two 1-byte writes
// that both wait for the drain right after the queue is full. The first waiter
// drains the queued bytes and is admitted; the second one finds room left by
// that admission and must not drain the queue again, which would flush a
// record that its own Write only just accepted.
func TestConcurrentFileWriterWaitersSkipRedundantDrain(t *testing.T) {
	const limit = 1024

	path := filepath.Join(t.TempDir(), "test.log")
	w := newControlledConcurrentFileWriter(t, path, limit)
	defer w.Close()

	first := bytes.Repeat([]byte("a"), limit)
	if _, err := w.Write(first); err != nil {
		t.Fatal(err)
	}

	// The hook holds each waiter before it selects on the drain right, so the
	// test can release them one at a time.
	waiting := make(chan struct{}, 2)
	release := make(chan struct{})
	w.drainWaitHook = func() {
		waiting <- struct{}{}
		select {
		case <-release:
		case <-w.closeChan: // lets Close unblock a waiter on a failing path
		}
	}

	results := make(chan writeResult, 2)
	write := func(p string) {
		n, err := w.Write([]byte(p))
		results <- writeResult{n: n, err: err}
	}
	wait := func(name string) {
		select {
		case <-waiting:
		case <-time.After(5 * time.Second):
			t.Fatalf("the %s waiter did not reach the drain wait", name)
		}
	}
	requireWrite := func(name string) {
		select {
		case result := <-results:
			if result.n != 1 || result.err != nil {
				t.Fatalf("%s waiter returned (%d, %v), expected (1, nil)", name, result.n, result.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("the %s waiter did not complete", name)
		}
	}

	go write("b")
	wait("first")
	go write("c")
	wait("second")

	// Only the first waiter may run: it takes the free drain right, drains the
	// full queue and is admitted, while the second one is still held.
	release <- struct{}{}
	requireWrite("first")

	// The drain flushed exactly the initial record; the first waiter's byte is
	// still queued.
	w.queueMu.Lock()
	queued := w.queuedBytes
	w.queueMu.Unlock()
	if queued != 1 {
		t.Fatalf("queue holds %d bytes after the first waiter, expected 1", queued)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content, first) {
		t.Fatalf("file holds %d bytes before Close, expected the initial %d", len(content), len(first))
	}

	release <- struct{}{}
	requireWrite("second")

	w.queueMu.Lock()
	queued = w.queuedBytes
	w.queueMu.Unlock()
	if queued != 2 {
		t.Fatalf("queue holds %d bytes after both admissions, expected 2", queued)
	}
	content, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content, first) {
		t.Fatalf("the second waiter drained the queue: file holds %d bytes before Close, expected %d", len(content), len(first))
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	content, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(content) != limit+2 {
		t.Fatalf("file holds %d bytes after Close, expected %d", len(content), limit+2)
	}
	if !bytes.Equal(content[:limit], first) {
		t.Fatalf("the first %d bytes changed: %q", limit, content[:limit])
	}
	tail := content[limit:]
	if !(tail[0] == 'b' && tail[1] == 'c') && !(tail[0] == 'c' && tail[1] == 'b') {
		t.Fatalf("the last two bytes are %q, expected one %q and one %q", tail, "b", "c")
	}
}

// alwaysFailWriter rejects every write so a test can fail the aggregate
// bufio.Writer deterministically, without depending on file-system limits.
type alwaysFailWriter struct {
	err error
}

func (w *alwaysFailWriter) Write(p []byte) (int, error) {
	return 0, w.err
}

// newControlledConcurrentFileWriter stops the flush goroutine so a test can
// decide exactly when a drain runs. Close still works because it only closes
// stopChan and waits for stoppedChan, which is already closed here.
func newControlledConcurrentFileWriter(t *testing.T, path string, bufferSize uint32) *ConcurrentFileWriter {
	t.Helper()

	w, err := NewConcurrentFileWriter(path, BufferSize(bufferSize))
	requireFileWriter(t, err)
	close(w.stopChan)
	<-w.stoppedChan
	w.stopChan = make(chan struct{})
	w.stoppedChan = make(chan struct{})
	close(w.stoppedChan)
	return w
}

func TestConcurrentFileWriterDrainFailurePoisonsWrites(t *testing.T) {
	const limit = 4096

	w := newControlledConcurrentFileWriter(t, filepath.Join(t.TempDir(), "test.log"), limit)
	defer w.Close()

	flushErr := errors.New("controlled aggregate flush failure")
	w.acquireDrain()
	payload := bytes.Repeat([]byte("a"), limit/4)
	for i := 0; i < 4; i++ {
		if _, err := w.Write(payload); err != nil {
			w.releaseDrain()
			t.Fatal(err)
		}
	}
	w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: flushErr}, 16)

	overflow := make(chan error, 1)
	go func() {
		_, err := w.Write([]byte("!"))
		overflow <- err
	}()
	w.releaseDrain()

	select {
	case err := <-overflow:
		if !errors.Is(err, flushErr) {
			t.Fatalf("overflow admission returned %v, expected %v", err, flushErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("overflow admission did not complete")
	}

	for _, tc := range []struct {
		name string
		p    []byte
	}{
		{"small", []byte("small")},
		{"large", bytes.Repeat([]byte("L"), limit+1)},
	} {
		n, err := w.Write(tc.p)
		if n != 0 {
			t.Errorf("%s Write returned %d, expected 0", tc.name, n)
		}
		if !errors.Is(err, flushErr) {
			t.Errorf("%s Write returned %v, expected %v", tc.name, err, flushErr)
		}
	}

	if err := w.Close(); !errors.Is(err, flushErr) {
		t.Fatalf("Close returned %v, expected %v", err, flushErr)
	}
}

// TestConcurrentFileWriterScheduledDrainFailure covers a permanent aggregate
// flush error observed by the flush timer. Whichever path triggers it, the
// error is reported once and the timer loop stops, and later Write and Close
// calls still return the original error.
func TestConcurrentFileWriterScheduledDrainFailure(t *testing.T) {
	const limit = 1024

	flushErr := errors.New("controlled aggregate flush failure")

	// newWriter stops the flush loop and installs an internal logger that
	// captures reports. The writer is closed before that logger is restored.
	newWriter := func(t *testing.T) (*ConcurrentFileWriter, *captureWriter) {
		t.Helper()

		w := newControlledConcurrentFileWriter(t, filepath.Join(t.TempDir(), "test.log"), limit)
		capture := &captureWriter{}
		internal := NewLoggerWithWriter(capture)
		oldLogger := internalLogger
		SetInternalLogger(internal)
		t.Cleanup(func() { SetInternalLogger(oldLogger) })
		t.Cleanup(func() { w.Close() })
		return w, capture
	}

	// queue records p and replaces the aggregate buffer with one that fails
	// every write and flush.
	queue := func(t *testing.T, w *ConcurrentFileWriter, p []byte) {
		t.Helper()

		w.acquireDrain()
		if _, err := w.Write(p); err != nil {
			w.releaseDrain()
			t.Fatal(err)
		}
		w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: flushErr}, 16)
		w.releaseDrain()
	}

	// run starts one real timer loop and returns once it exits.
	run := func(t *testing.T, w *ConcurrentFileWriter) {
		t.Helper()

		w.stoppedChan = make(chan struct{})
		go w.schedule()
		select {
		case <-w.stoppedChan:
		case <-time.After(5 * time.Second):
			t.Fatal("the schedule goroutine did not stop after the aggregate flush error")
		}
	}

	// requireOriginalError checks that the error stays the result of later
	// calls, that a repeated Close returns it, and that the reported count does
	// not grow.
	requireOriginalError := func(t *testing.T, w *ConcurrentFileWriter, capture *captureWriter, wantReports int) {
		t.Helper()

		if n, err := w.Write([]byte("after")); n != 0 || !errors.Is(err, flushErr) {
			t.Fatalf("Write after the failure returned (%d, %v), expected (0, %v)", n, err, flushErr)
		}
		if err := w.Close(); !errors.Is(err, flushErr) {
			t.Fatalf("Close returned %v, expected %v", err, flushErr)
		}
		if err := w.Close(); !errors.Is(err, flushErr) {
			t.Fatalf("second Close returned %v, expected %v", err, flushErr)
		}
		if got := strings.Count(capture.String(), flushErr.Error()); got != wantReports {
			t.Fatalf("internal logger recorded the aggregate flush error %d times, expected %d: %q", got, wantReports, capture.String())
		}
	}

	// aggregate buffer: the queued record is larger than the small aggregate
	// buffer, so handing it over fails before any flush does.
	t.Run("aggregate buffer", func(t *testing.T) {
		w, capture := newWriter(t)
		queue(t, w, bytes.Repeat([]byte("a"), limit/2))

		run(t, w)
		if got := strings.Count(capture.String(), flushErr.Error()); got != 1 {
			t.Fatalf("internal logger recorded the aggregate flush error %d times, expected once: %q", got, capture.String())
		}

		// The failed handover keeps the accepted bytes in their shard buffer
		// instead of dropping them.
		w.queueMu.Lock()
		queued := w.queuedBytes
		w.queueMu.Unlock()
		if queued != limit/2 {
			t.Fatalf("queue holds %d bytes after the failed drain, expected the %d accepted bytes", queued, limit/2)
		}
		requireOriginalError(t, w, capture, 1)
	})

	// flush: a small record fits in the aggregate buffer, and the flush on the
	// tick fails.
	t.Run("flush", func(t *testing.T) {
		w, capture := newWriter(t)
		queue(t, w, []byte("x"))

		run(t, w)
		if got := strings.Count(capture.String(), flushErr.Error()); got != 1 {
			t.Fatalf("internal logger recorded the aggregate flush error %d times, expected once: %q", got, capture.String())
		}
		requireOriginalError(t, w, capture, 1)
	})

	// synchronous: an overflowing Write drains and returns the error to its
	// caller, which reports it, so the timer must stay silent.
	t.Run("synchronous", func(t *testing.T) {
		w, capture := newWriter(t)
		queue(t, w, bytes.Repeat([]byte("a"), limit))

		if n, err := w.Write([]byte("!")); n != 0 || !errors.Is(err, flushErr) {
			t.Fatalf("overflow Write returned (%d, %v), expected (0, %v)", n, err, flushErr)
		}

		run(t, w)
		if got := strings.Count(capture.String(), flushErr.Error()); got != 0 {
			t.Fatalf("the schedule goroutine reported the synchronous error %d times, expected none: %q", got, capture.String())
		}
		requireOriginalError(t, w, capture, 0)
	})
}

func TestConcurrentFileWriterDirectWriteFailureDoesNotPoisonQueue(t *testing.T) {
	const limit = 1024

	w := newControlledConcurrentFileWriter(t, filepath.Join(t.TempDir(), "test.log"), limit)
	defer w.Close()

	if err := w.file.Close(); err != nil {
		t.Fatal(err)
	}

	large := bytes.Repeat([]byte("L"), limit+1)
	if n, err := w.Write(large); err == nil || n != 0 {
		t.Fatalf("direct Write to a closed file returned (%d, %v), expected an error and 0 bytes", n, err)
	}

	w.queueMu.Lock()
	drainErr := w.drainErr
	w.queueMu.Unlock()
	if drainErr != nil {
		t.Fatalf("direct file.Write failure poisoned the queue: %v", drainErr)
	}

	small := []byte("small")
	n, err := w.Write(small)
	if err != nil || n != len(small) {
		t.Fatalf("queued Write after a direct file.Write failure returned (%d, %v), expected (%d, nil)", n, err, len(small))
	}

	if err := w.Close(); err == nil {
		t.Fatal("Close reported success although the queued record could not be flushed")
	}
}

func TestConcurrentFileWriterClosePrecedesDrainFailure(t *testing.T) {
	const limit = 1024

	w := newControlledConcurrentFileWriter(t, filepath.Join(t.TempDir(), "test.log"), limit)

	flushErr := errors.New("controlled drain failure")
	w.acquireDrain()
	released := false
	release := func() {
		if !released {
			released = true
			w.releaseDrain()
		}
	}
	defer release()

	if _, err := w.Write(bytes.Repeat([]byte("a"), limit)); err != nil {
		t.Fatal(err)
	}
	w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: flushErr}, 16)

	reachedWait := make(chan struct{})
	w.drainWaitHook = func() { close(reachedWait) }
	blocked := make(chan writeResult, 1)
	go func() {
		n, err := w.Write([]byte("blocked"))
		blocked <- writeResult{n: n, err: err}
	}()

	select {
	case <-reachedWait:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked Write did not reach the drain wait")
	}

	w.queueMu.Lock()
	queued, admitted := w.queuedBytes, w.admitted.Load()
	w.queueMu.Unlock()
	if queued != limit || admitted != 0 {
		t.Fatalf("queue holds %d bytes with %d admitted writes, expected %d bytes and no admission", queued, admitted, limit)
	}
	select {
	case result := <-blocked:
		t.Fatalf("blocked Write returned (%d, %v) while the drain right was held", result.n, result.err)
	default:
	}

	closed := make(chan error, 1)
	go func() { closed <- w.Close() }()

	// The waiting write is not admitted, so Close must report it closed before
	// the held drain right is returned.
	select {
	case result := <-blocked:
		if result.n != 0 || !errors.Is(result.err, os.ErrClosed) {
			t.Fatalf("blocked Write returned (%d, %v), expected (0, %v)", result.n, result.err, os.ErrClosed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked Write was not woken by Close while the drain right was held")
	}

	release()

	select {
	case err := <-closed:
		if !errors.Is(err, flushErr) {
			t.Fatalf("Close returned %v, expected the drain error %v", err, flushErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not complete")
	}
}

func TestConcurrentFileWriterQueueArithmeticBoundary(t *testing.T) {
	w := &ConcurrentFileWriter{}
	maxInt := int(^uint(0) >> 1)
	w.queueLimit = maxInt
	w.queuedBytes = maxInt - 1
	if w.hasQueueRoom(2) {
		t.Fatal("admission past the queue limit was accepted due to int overflow")
	}

	w.queueLimit = 1024
	w.queuedBytes = 1024
	if !w.hasQueueRoom(0) {
		t.Error("a zero-byte record did not fit in a full queue")
	}
	if w.hasQueueRoom(1) {
		t.Error("a byte fit in a full queue")
	}

	w.queuedBytes = 1023
	if !w.hasQueueRoom(1) {
		t.Error("the last byte did not fit in the queue")
	}
	if w.hasQueueRoom(2) {
		t.Error("two bytes fit in a one-byte remainder")
	}
}

func TestNewConcurrentFileWriterRejectsBufferSizeOverflow(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	maxInt := uint64(^uint(0) >> 1)
	if maxInt >= uint64(^uint32(0)) {
		t.Skip("every uint32 buffer size fits in int on this platform")
	}

	path := filepath.Join(t.TempDir(), "test.log")
	size := uint32(maxInt + 1)
	w, err := NewConcurrentFileWriter(path, BufferSize(size))
	if err == nil {
		w.Close()
		t.Fatalf("NewConcurrentFileWriter accepted a buffer size of %d on a %d-bit platform", size, strconv.IntSize)
	}
	if w != nil {
		t.Fatalf("constructor returned a writer alongside error %v", err)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("constructor did not create the log file before validating: %v", statErr)
	}
	if err := os.Remove(path); err != nil {
		t.Errorf("constructor left the log file open: %v", err)
	}
}

func TestConcurrentFileWriterCloseErrorLoggedOnce(t *testing.T) {
	const limit = 1024

	w := newControlledConcurrentFileWriter(t, filepath.Join(t.TempDir(), "test.log"), limit)
	defer w.Close()

	flushErr := errors.New("controlled close failure")
	w.acquireDrain()
	released := false
	release := func() {
		if !released {
			released = true
			w.releaseDrain()
		}
	}
	defer release()

	if _, err := w.Write(bytes.Repeat([]byte("a"), limit)); err != nil {
		t.Fatal(err)
	}
	w.buffer = bufio.NewWriterSize(&alwaysFailWriter{err: flushErr}, 16)

	reachedWait := make(chan struct{})
	w.drainWaitHook = func() { close(reachedWait) }
	overflow := make(chan writeResult, 1)
	go func() {
		n, err := w.Write([]byte("!"))
		overflow <- writeResult{n: n, err: err}
	}()

	select {
	case <-reachedWait:
	case <-time.After(5 * time.Second):
		t.Fatal("overflow Write did not reach the drain wait")
	}

	h := NewHandler(InfoLevel, DefaultFormatter)
	h.AddWriter(w)

	capture := &captureWriter{}
	internal := NewLoggerWithWriter(capture)
	oldLogger := internalLogger
	SetInternalLogger(internal)
	defer func() {
		SetInternalLogger(oldLogger)
		internal.Close()
	}()

	closed := make(chan struct{})
	go func() {
		h.Close()
		close(closed)
	}()

	// The overflow Write is not admitted, so Handler.Close must wake it before
	// the held drain right is returned, and must not log that closure as an
	// error.
	select {
	case result := <-overflow:
		if result.n != 0 || !errors.Is(result.err, os.ErrClosed) {
			t.Fatalf("overflow Write returned (%d, %v), expected (0, %v)", result.n, result.err, os.ErrClosed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("overflow Write was not woken by Handler.Close while the drain right was held")
	}

	release()

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Handler.Close did not complete")
	}

	if got := strings.Count(capture.String(), flushErr.Error()); got != 1 {
		t.Fatalf("internal logger recorded the close error %d times, expected exactly once: %q", got, capture.String())
	}
}

func TestConcurrentFileWriterReleasesGrownShardBuffers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewConcurrentFileWriter(path, BufferSize(1024*1024))
	requireFileWriter(t, err)
	defer w.Close()

	payload := bytes.Repeat([]byte("x"), 512*1024) // grows one shard past its nominal capacity
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}

	w.acquireDrain()
	_, err = w.drainLocked()
	w.releaseDrain()
	if err != nil {
		t.Fatal(err)
	}

	for shard := range w.buffers {
		w.locks[shard].Lock()
		capacity := -1
		if buffer := w.buffers[shard]; buffer != nil {
			capacity = buffer.Cap()
		}
		w.locks[shard].Unlock()

		if capacity > int(w.shardBufferSize) {
			t.Errorf("shard %d still holds %d bytes of capacity after a drain, nominal capacity is %d", shard, capacity, w.shardBufferSize)
		}
	}
}

func TestConcurrentFileWriterCloseReportsWriteFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.log")
	w, err := NewConcurrentFileWriter(path, BufferSize(1024))
	requireFileWriter(t, err)

	if _, err := w.Write([]byte("pending\n")); err != nil {
		t.Fatal(err)
	}

	// Break the file underneath the writer: the queued record can no longer be
	// written, and Close must report that instead of claiming it was flushed.
	if err := w.file.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(flushDuration * 2) // let the scheduled flush fail

	firstErr := w.Close()
	if firstErr == nil {
		t.Fatal("Close reported success although the queued record could not be written")
	}
	if err := w.Close(); err == nil || err.Error() != firstErr.Error() {
		t.Errorf("second Close returned %v, expected the recorded %v", err, firstErr)
	}
}

// TestConcurrentFileWriterLargeWriteFailureDoesNotRecurse checks that a failing
// large write is returned to its caller instead of being logged by the writer
// itself: the internal logger may write through a ConcurrentFileWriter, so
// logging from inside the failing write would recurse into it.
func TestConcurrentFileWriterLargeWriteFailureDoesNotRecurse(t *testing.T) {
	w, err := NewConcurrentFileWriter(filepath.Join(t.TempDir(), "test.log"), BufferSize(1024))
	requireFileWriter(t, err)

	l := NewLoggerWithWriter(w)
	oldLogger := internalLogger
	SetInternalLogger(l)
	t.Cleanup(func() {
		// Restore first: closing the broken writer fails and that error must not be
		// routed back into the logger being closed.
		SetInternalLogger(oldLogger)
		l.Close()
	})

	// Break the file underneath the writer, so the large write has to fail.
	if err := w.file.Close(); err != nil {
		t.Fatal(err)
	}

	large := strings.Repeat("x", 8*1024) // larger than the queue budget
	l.Infof("%s", large)                 // reaches writeDirect and fails

	if _, err := w.Write([]byte(large)); err == nil {
		t.Error("a large write to a closed file succeeded, expected an error")
	}
}

// condUnlockObserver is a sync.Cond Locker that delegates to the writer's
// queueMu and reports the Cond.Wait phases of the writers waiting on it.
// Unlock is only called by Cond.Wait after it added the waiter to the cond's
// notify list, so a value on registered means a later broadcast reaches that
// waiter. Lock is only called by Cond.Wait reacquiring queueMu to return, so a
// value on returned means the waiter actually resumed from the wait. awaitDrain
// locks queueMu directly, so no other lock or unlock is observed. Both sends
// are non-blocking: Lock runs while queueMu is held, so a test that stopped
// reading must not stall the waiter, and callers size each channel for the
// events they expect.
type condUnlockObserver struct {
	mu         *sync.Mutex
	registered chan<- struct{}
	returned   chan<- struct{}
}

func (o *condUnlockObserver) Lock() {
	o.mu.Lock()
	if o.returned != nil {
		select {
		case o.returned <- struct{}{}:
		default:
		}
	}
}

func (o *condUnlockObserver) Unlock() {
	o.mu.Unlock()
	if o.registered != nil {
		select {
		case o.registered <- struct{}{}:
		default:
		}
	}
}

// requireObserved receives n values from ch, failing the test if they do not
// all arrive in time. Each value is one observed event, so a missing event is
// reported as a timeout instead of blocking the test forever.
func requireObserved(t *testing.T, ch <-chan struct{}, n int, what string) {
	t.Helper()

	for i := 0; i < n; i++ {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d %s", i, n, what)
		}
	}
}

// stageShardBytes appends p to the current shard exactly like Write's shard
// write, but stops before the progress notification. Tests use it to hold an
// admitted writer between its shard write and the notification.
func stageShardBytes(w *ConcurrentFileWriter, p []byte) {
	proc := runtime_procPin()
	runtime_procUnpin()
	shard := proc % w.cpuCount

	w.locks[shard].Lock()
	buffer := w.buffers[shard]
	if buffer == nil {
		buffer = bytes.NewBuffer(make([]byte, 0, w.shardBufferSize))
		w.buffers[shard] = buffer
	}
	buffer.Write(p)
	w.locks[shard].Unlock()
}

// publishForTest mirrors Write's shard write followed by its progress
// notification, for tests that publish bytes reserved by a paused admitted
// write.
func publishForTest(w *ConcurrentFileWriter, p []byte) {
	stageShardBytes(w, p)
	if len(p) > 0 {
		w.signalQueueProgress()
	}
}

// TestConcurrentFileWriterWaitsForQueuePublication covers a write that has
// reserved all but one byte of the queue budget without publishing its bytes
// yet. The waiting write needs both free bytes, so it must sleep until a real
// Write publishes to a shard and wakes it. Close persists the staged bytes and
// the resumed write.
func TestConcurrentFileWriterWaitsForQueuePublication(t *testing.T) {
	const limit = 1024

	path := filepath.Join(t.TempDir(), "test.log")
	w := newControlledConcurrentFileWriter(t, path, limit)
	if err := w.admit(limit - 1); err != nil {
		t.Fatal(err)
	}
	staged := bytes.Repeat([]byte("a"), limit-1)

	parked := make(chan struct{}, 1)
	w.queueCond = sync.NewCond(&condUnlockObserver{mu: &w.queueMu, registered: parked})

	var finishOnce sync.Once
	finishReserved := func() { finishOnce.Do(w.finishAdmitted) }
	t.Cleanup(func() {
		finishReserved()
		w.Close()
	})

	var waitCalls atomic.Int32
	w.drainWaitHook = func() { waitCalls.Add(1) }

	result := make(chan writeResult, 1)
	go func() {
		n, err := w.Write([]byte("bb"))
		result <- writeResult{n: n, err: err}
	}()

	select {
	case <-parked:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter did not sleep for queue progress")
	}
	if got := waitCalls.Load(); got != 1 {
		t.Fatalf("the waiter reached the drain wait %d times before sleeping, expected once", got)
	}

	// A zero-length record is admitted even when the budget is full, but it
	// publishes no bytes. It must not notify the waiter, so compare the
	// notification version before and after the call. The waiter is already in
	// Cond.Wait, making the final wait count discriminating.
	w.queueMu.Lock()
	version := w.queueVersion
	w.queueMu.Unlock()
	if n, err := w.Write(nil); n != 0 || err != nil {
		t.Fatalf("zero-length Write returned (%d, %v), expected (0, nil)", n, err)
	}
	w.queueMu.Lock()
	notified := w.queueVersion != version
	w.queueMu.Unlock()
	if notified {
		t.Fatal("zero-length Write published a queue progress notification")
	}
	select {
	case got := <-result:
		t.Fatalf("Write returned (%d, %v) before any shard bytes were published", got.n, got.err)
	default:
	}

	// Stage the reserved bytes without a notification, then use the public
	// Write path for the last free byte. Its shard publication is what wakes
	// the sleeping waiter.
	stageShardBytes(w, staged)
	if n, err := w.Write([]byte("a")); n != 1 || err != nil {
		t.Fatalf("Write of the last free byte returned (%d, %v), expected (1, nil)", n, err)
	}

	select {
	case got := <-result:
		if got.n != 2 || got.err != nil {
			t.Fatalf("Write returned (%d, %v), expected (2, nil)", got.n, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Write did not resume after the staged bytes and the real Write were published")
	}
	if got := waitCalls.Load(); got != 2 {
		t.Errorf("the waiter reached the drain wait %d times, expected one empty scan and one scan of the published bytes", got)
	}

	finishReserved()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	expected := append(bytes.Repeat([]byte("a"), limit), 'b', 'b')
	if !bytes.Equal(content, expected) {
		t.Errorf("file holds %d bytes, expected %d staged bytes followed by %q", len(content), limit, "bb")
	}
}

// TestConcurrentFileWriterDrainWakesSleepingWriter covers a drain that frees
// enough room for the draining write itself. That early return must still wake
// a writer sleeping for queue progress before the drainer publishes its own
// record.
func TestConcurrentFileWriterDrainWakesSleepingWriter(t *testing.T) {
	const limit = 1024

	path := filepath.Join(t.TempDir(), "test.log")
	w := newControlledConcurrentFileWriter(t, path, limit)
	if err := w.admit(limit); err != nil {
		t.Fatal(err)
	}
	reserved := bytes.Repeat([]byte("r"), limit)

	var finishOnce sync.Once
	finishReserved := func() { finishOnce.Do(w.finishAdmitted) }
	t.Cleanup(func() {
		finishReserved()
		w.Close()
	})

	parked := make(chan struct{}, 1)
	w.queueCond = sync.NewCond(&condUnlockObserver{mu: &w.queueMu, registered: parked})

	result := make(chan writeResult, 1)
	go func() {
		n, err := w.Write([]byte("a"))
		result <- writeResult{n: n, err: err}
	}()

	select {
	case <-parked:
	case <-time.After(5 * time.Second):
		t.Fatal("A did not sleep for queue progress")
	}

	// P holds the admitted reservation. P's shard write happens, then P pauses
	// before the progress notification that publish would send.
	stageShardBytes(w, reserved)

	// B drains P's bytes and stops before publishing its own record. A must be
	// woken by the drain's own progress notification, not by a later publish.
	if !w.awaitDrain(1) {
		t.Fatal("B's awaitDrain reported that the writer was closing")
	}

	select {
	case got := <-result:
		if got.n != 1 || got.err != nil {
			t.Fatalf("A returned (%d, %v), expected (1, nil)", got.n, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("A stayed asleep: draining queue progress did not notify waiting writers before publish")
	}

	finishReserved()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if expected := append(append([]byte{}, reserved...), 'a'); !bytes.Equal(content, expected) {
		t.Errorf("file holds %d bytes, expected the %d reserved bytes followed by the woken write", len(content), len(expected))
	}
}

// TestConcurrentFileWriterPublishWakesAllQueueWaiters checks that one shard
// publication resumes every write sleeping for queue progress, not just the
// next one to take the drain right.
func TestConcurrentFileWriterPublishWakesAllQueueWaiters(t *testing.T) {
	const limit = 1024

	path := filepath.Join(t.TempDir(), "test.log")
	w := newControlledConcurrentFileWriter(t, path, limit)
	if err := w.admit(limit); err != nil {
		t.Fatal(err)
	}
	reserved := bytes.Repeat([]byte("a"), limit)

	var publishOnce sync.Once
	publish := func() {
		publishOnce.Do(func() {
			publishForTest(w, reserved)
			w.finishAdmitted()
		})
	}
	t.Cleanup(func() {
		publish()
		w.Close()
	})

	// registered and returned report the real Cond.Wait phases of each writer:
	// the registration that makes a later broadcast reach it, and the return
	// that proves it resumed from the wait. Both waiters must be registered
	// before the single publication, and that publication must resume both, so
	// one notification has to produce two wait returns.
	registered := make(chan struct{}, 2)
	returned := make(chan struct{}, 2)
	w.queueCond = sync.NewCond(&condUnlockObserver{mu: &w.queueMu, registered: registered, returned: returned})

	results := make(chan writeResult, 2)
	write := func(p string) {
		n, err := w.Write([]byte(p))
		results <- writeResult{n: n, err: err}
	}
	go write("b")
	go write("c")

	requireObserved(t, registered, 2, "writers registered for queue progress")

	// Hold the drain right across the publication, so neither woken waiter can
	// drain the published bytes and notify the other one: only the publication
	// may resume both.
	func() {
		w.acquireDrain()
		defer w.releaseDrain()

		publish()
		requireObserved(t, returned, 2, "waiters resumed from queue progress")
	}()

	for i := 0; i < 2; i++ {
		select {
		case got := <-results:
			if got.n != 1 || got.err != nil {
				t.Fatalf("waiter %d returned (%d, %v), expected (1, nil)", i, got.n, got.err)
			}
			// The result does not carry the byte, so collect the file order
			// after Close instead.
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of 2 waiters resumed after publication", i)
		}
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(content) != limit+2 {
		t.Fatalf("file holds %d bytes after Close, expected %d", len(content), limit+2)
	}
	if !bytes.Equal(content[:limit], reserved) {
		t.Fatalf("the first %d bytes changed", limit)
	}
	tail := content[limit:]
	if !(tail[0] == 'b' && tail[1] == 'c') && !(tail[0] == 'c' && tail[1] == 'b') {
		t.Fatalf("the last two bytes are %q, expected one %q and one %q", tail, "b", "c")
	}
}

// TestConcurrentFileWriterCloseWakesQueueProgressWaiter checks that Close wakes
// a write sleeping for shard progress even while another admitted write is
// paused, and that Close still waits for that admitted write to publish.
func TestConcurrentFileWriterCloseWakesQueueProgressWaiter(t *testing.T) {
	const limit = 1024

	path := filepath.Join(t.TempDir(), "test.log")
	w := newControlledConcurrentFileWriter(t, path, limit)
	if err := w.admit(limit); err != nil {
		t.Fatal(err)
	}
	reserved := bytes.Repeat([]byte("a"), limit)

	var finishOnce sync.Once
	finishReserved := func() { finishOnce.Do(w.finishAdmitted) }
	t.Cleanup(func() {
		finishReserved()
		w.Close()
	})

	// parked reports the Cond.Wait registration, so the writer is already on
	// the notify list when Close broadcasts queue progress.
	parked := make(chan struct{}, 1)
	w.queueCond = sync.NewCond(&condUnlockObserver{mu: &w.queueMu, registered: parked})

	result := make(chan writeResult, 1)
	go func() {
		n, err := w.Write([]byte("blocked"))
		result <- writeResult{n: n, err: err}
	}()

	requireObserved(t, parked, 1, "writer registered for queue progress")

	closed := make(chan error, 1)
	go func() { closed <- w.Close() }()

	select {
	case got := <-result:
		if got.n != 0 || !errors.Is(got.err, os.ErrClosed) {
			t.Fatalf("parked Write returned (%d, %v), expected (0, %v)", got.n, got.err, os.ErrClosed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not wake the waiter parked for queue progress")
	}

	// Close must still wait for the admitted write that reserved the budget.
	publishForTest(w, reserved)
	finishReserved()

	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not wait for the admitted write to publish")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content, reserved) {
		t.Errorf("file holds %d bytes, expected exactly the %d reserved bytes", len(content), len(reserved))
	}
}

// TestFileWriterLongPath opens a log file through a path longer than the default
// 260 character Windows limit, which only works when the open converts the path
// to the extended-length (\\?\-prefixed) form.
func TestFileWriterLongPath(t *testing.T) {
	skipUnlessFileWriterSupported(t)

	dir := t.TempDir()
	component := strings.Repeat("d", 40)
	for i := 0; i < 6; i++ {
		dir = filepath.Join(dir, component)
	}
	if len(dir) < 248 {
		t.Fatalf("test directory is only %d bytes long, expected more than 248", len(dir))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "long.log")
	w, err := NewBufferedFileWriter(path)
	if err != nil {
		t.Fatalf("opening a %d-byte path failed: %v", len(path), err)
	}
	if _, err := w.Write([]byte("long path\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "long path\n" {
		t.Errorf("file content is %q, expected %q", content, "long path\n")
	}
}
