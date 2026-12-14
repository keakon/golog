package golog

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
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
