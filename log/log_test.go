package log

import (
	"bytes"
	"errors"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/keakon/golog"
)

type memoryWriter struct {
	bytes.Buffer
}

func (w *memoryWriter) Close() error {
	w.Buffer.Reset()
	return nil
}

func nextCallerLocation(t *testing.T) (string, int) {
	t.Helper()
	_, file, line, ok := runtime.Caller(1)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return file, line + 1
}

func requireFileWriterBenchmark(b *testing.B, err error) {
	b.Helper()
	if err == nil {
		return
	}
	if errors.Is(err, golog.ErrUnsupportedPlatform) {
		if fileWriterSupported {
			b.Fatalf("file writer constructor returned ErrUnsupportedPlatform on a supported platform: %v", err)
		}
		b.Skipf("file writers are not supported on this platform: %v", err)
	}
	b.Fatal(err)
}

func errorFunc(args ...interface{}) {
	if len(args) == 1 {
		arg := args[0]
		if _, ok := arg.(error); ok {
			// skip
			return
		}
	}
	file, line := golog.Caller(1)
	defaultLogger.Log(golog.ErrorLevel, file, line, "", args...)
}

func errorfFunc(msg string, args ...interface{}) {
	if len(args) == 1 {
		arg := args[0]
		if _, ok := arg.(error); ok {
			// skip
			return
		}
	}
	file, line := golog.Caller(1)
	defaultLogger.Log(golog.ErrorLevel, file, line, msg, args...)
}

func TestSetLogFunc(t *testing.T) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	e := errors.New("test")
	w := &memoryWriter{}
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)

	SetDefaultLogger(l)
	SetLogFunc(errorFunc, golog.ErrorLevel)
	SetLogfFunc(errorfFunc, golog.ErrorLevel)

	Debug("test")
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
		w.Buffer.Reset()
	}

	Error(e)
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
		w.Buffer.Reset()
	}

	Error("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Errorf("error: %v", e)
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
		w.Buffer.Reset()
	}

	Errorf("error: %s", "test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	SetLogFunc(errorFunc, golog.DebugLevel)
	SetLogfFunc(errorfFunc, golog.DebugLevel)

	for level := golog.DebugLevel; level <= golog.CritLevel; level++ {
		SetLogFunc(errorFunc, level)
		SetLogfFunc(errorfFunc, level)
	}

	Debug(e)
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
		w.Buffer.Reset()
	}

	Debug("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Debugf("error: %v", e)
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
		w.Buffer.Reset()
	}

	Debugf("error: %s", "test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Info(e)
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
		w.Buffer.Reset()
	}

	Info("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Infof("error: %v", e)
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
		w.Buffer.Reset()
	}

	Infof("error: %s", "test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Crit(e)
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
		w.Buffer.Reset()
	}

	Crit("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Critf("error: %v", e)
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
		w.Buffer.Reset()
	}

	Critf("error: %s", "test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	l.Close()
}

func TestLogFuncs(t *testing.T) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := &memoryWriter{}
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	Debug("test")
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
	}
	Debugf("test")
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
	}

	Info("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Infof("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Warn("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Warnf("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Error("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Errorf("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}

	Crit("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	w.Buffer.Reset()

	Critf("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	l.Close()

	h = golog.NewHandler(golog.ErrorLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l = golog.NewLogger(golog.ErrorLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	Info("test")
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty")
	}
	w.Buffer.Reset()

	Error("test")
	if w.Buffer.Len() == 0 {
		t.Error("memoryWriter is empty")
	}
	l.Close()
}

func TestPackageLevelCallerLine(t *testing.T) {
	w := &memoryWriter{}
	h := golog.NewHandler(golog.InfoLevel, golog.ParseFormat("%S"))
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)
	defer SetDefaultLogger(nil)
	defer l.Close()

	check := func(wantFile string, wantLine int) {
		t.Helper()
		want := wantFile + ":" + strconv.Itoa(wantLine) + "\n"
		if got := w.String(); got != want {
			t.Errorf("caller = %q, want %q", got, want)
		}
		w.Reset()
	}

	wantFile, wantLine := nextCallerLocation(t)
	Info("initial info")
	check(wantFile, wantLine)

	wantFile, wantLine = nextCallerLocation(t)
	Infof("initial infof")
	check(wantFile, wantLine)

	SetDefaultLogger(l)
	wantFile, wantLine = nextCallerLocation(t)
	Info("refreshed info")
	check(wantFile, wantLine)

	wantFile, wantLine = nextCallerLocation(t)
	Infof("refreshed infof")
	check(wantFile, wantLine)
}

// TestLogFuncsNoSource exercises the no-source path: when the default logger's
// formatters never render the source, the package functions check that at call
// time, skip the Caller() lookup, and still log without a source token.
func TestLogFuncsNoSource(t *testing.T) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := &memoryWriter{}
	h := golog.NewHandler(golog.InfoLevel, golog.ParseFormat("[%l %D %T] %m"))
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	if l.NeedsCaller() {
		t.Fatal("no-source logger should not need the caller")
	}

	// Below the min level: nothing is written.
	Debug("test")
	Debugf("test")
	if w.Buffer.Len() != 0 {
		t.Error("memoryWriter is not empty for sub-level logs")
		w.Buffer.Reset()
	}

	check := func(name string, fn func()) {
		w.Buffer.Reset()
		fn()
		out := w.Buffer.String()
		if len(out) == 0 {
			t.Errorf("%s wrote nothing", name)
			return
		}
		if strings.Contains(out, "log_test:") {
			t.Errorf("%s output should have no source token: %q", name, out)
		}
	}

	check("Info", func() { Info("test") })
	check("Infof", func() { Infof("test") })
	check("Warn", func() { Warn("test") })
	check("Warnf", func() { Warnf("test") })
	check("Error", func() { Error("test") })
	check("Errorf", func() { Errorf("test") })
	check("Crit", func() { Crit("test") })
	check("Critf", func() { Critf("test") })

	l.Close()
}

// TestSetDefaultLoggerPerLevelCaller proves SetDefaultLogger snapshots caller
// requirements by level: a mixed logger emits
// below-level records nowhere, no-source records without a source token, and
// source-level records with the caller token.
func TestSetDefaultLoggerPerLevelCaller(t *testing.T) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	infoWriter := &memoryWriter{}
	errorWriter := &memoryWriter{}

	infoHandler := golog.NewHandler(golog.InfoLevel, golog.ParseFormat("[%l %D %T] %m"))
	infoHandler.AddWriter(infoWriter)
	errorHandler := golog.NewHandler(golog.ErrorLevel, golog.DefaultFormatter)
	errorHandler.AddWriter(errorWriter)

	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(infoHandler)
	l.AddHandler(errorHandler)
	SetDefaultLogger(l)
	defer l.Close()

	if !l.NeedsCaller() {
		t.Fatal("logger with a source handler should need the caller")
	}

	check := func(name string, w *memoryWriter, wantSource bool, fn func()) {
		t.Helper()
		w.Buffer.Reset()
		fn()
		out := w.String()
		if out == "" {
			t.Errorf("%s wrote nothing", name)
			return
		}
		hasSource := strings.Contains(out, "log_test:")
		if hasSource != wantSource {
			t.Errorf("%s source token = %v, want %v: %q", name, hasSource, wantSource, out)
		}
	}

	Debug("debug message")
	Debugf("debug message %d", 1)
	if infoWriter.Len() != 0 || errorWriter.Len() != 0 {
		t.Errorf("below-level logs wrote output: info=%q error=%q", infoWriter.String(), errorWriter.String())
	}

	check("Info", infoWriter, false, func() { Info("info message") })
	check("Infof", infoWriter, false, func() { Infof("info message %d", 1) })
	check("Warn", infoWriter, false, func() { Warn("warn message") })
	check("Warnf", infoWriter, false, func() { Warnf("warn message %d", 1) })
	check("Error", errorWriter, true, func() { Error("error message") })
	check("Errorf", errorWriter, true, func() { Errorf("error message %d", 1) })
	check("Crit", errorWriter, true, func() { Crit("crit message") })
	check("Critf", errorWriter, true, func() { Critf("crit message %d", 1) })
}

// TestSetDefaultLoggerCallerAfterHandlerAdded checks that the package-level
// functions keep the caller requirement captured by SetDefaultLogger. A source
// handler added afterward receives the unknown source.
func TestSetDefaultLoggerCallerAfterHandlerAdded(t *testing.T) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := &memoryWriter{}
	infoHandler := golog.NewHandler(golog.InfoLevel, golog.ParseFormat("[%l %D %T] %m"))
	infoHandler.AddWriter(w)
	errorHandler := golog.NewHandler(golog.ErrorLevel, golog.DefaultFormatter)
	errorHandler.AddWriter(w)

	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(infoHandler)
	l.AddHandler(errorHandler)
	SetDefaultLogger(l)
	defer l.Close()

	Info("no source handler")
	if out := w.Buffer.String(); strings.Contains(out, "log_test:") {
		t.Fatalf("info without a source handler should have no source token: %q", out)
	}
	w.Buffer.Reset()

	sourceHandler := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	sourceHandler.AddWriter(w)
	l.AddHandler(sourceHandler)

	checkUnknownCaller := func(name, out string) {
		t.Helper()
		if !strings.Contains(out, "???") {
			t.Errorf("%s output %q does not contain unknown source token", name, out)
		}
		if strings.Contains(out, "log_test:") {
			t.Errorf("%s output unexpectedly contains a captured caller: %q", name, out)
		}
	}
	Info("info message")
	checkUnknownCaller("Info", w.Buffer.String())
	w.Buffer.Reset()

	Infof("info message %d", 1)
	checkUnknownCaller("Infof", w.Buffer.String())

	// The package-level variables are rebuilt for the new default logger.
	nextWriter := &memoryWriter{}
	nextHandler := golog.NewHandler(golog.InfoLevel, golog.ParseFormat("[%l %D %T] %m"))
	nextHandler.AddWriter(nextWriter)
	nextLogger := golog.NewLogger(golog.InfoLevel)
	nextLogger.AddHandler(nextHandler)
	SetDefaultLogger(nextLogger)
	defer nextLogger.Close()

	Info("next logger")
	if out := w.Buffer.String(); strings.Contains(out, "next logger") {
		t.Errorf("old default logger received output after switching: %q", out)
	}
	out := nextWriter.Buffer.String()
	if !strings.Contains(out, "next logger") {
		t.Errorf("new default logger did not receive output: %q", out)
	}
	if strings.Contains(out, "log_test:") {
		t.Errorf("new no-source logger should have no source token: %q", out)
	}
}

// TestSetDefaultLoggerKeepsDisabledLevelAfterHandlerAdded pins down the
// enabled-level snapshot installed by SetDefaultLogger: a level disabled at
// that moment stays disabled even if a handler is added later.
//
// The logger starts with only an Error handler, so Info is disabled when
// SetDefaultLogger runs; adding the Info handler lowers the logger's min level
// to InfoLevel. NewLogger(InfoLevel) is required for that: Logger.level is a
// permanent floor, so a logger created with NewLogger(ErrorLevel) keeps
// rejecting Info no matter which handler is added.
func TestSetDefaultLoggerKeepsDisabledLevelAfterHandlerAdded(t *testing.T) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := &memoryWriter{}
	errorHandler := golog.NewHandler(golog.ErrorLevel, golog.DefaultFormatter)
	errorHandler.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(errorHandler)
	SetDefaultLogger(l)
	defer l.Close()
	savedInfo := Info
	savedInfof := Infof

	if IsEnabledFor(golog.InfoLevel) {
		t.Fatal("Info should be disabled while the only handler starts at ErrorLevel")
	}

	Info("disabled info")
	Infof("disabled info %d", 1)
	savedInfo("disabled saved info")
	savedInfof("disabled saved info %d", 1)
	if w.Buffer.Len() != 0 {
		t.Fatalf("disabled Info wrote output: %q", w.Buffer.String())
	}

	infoHandler := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	infoHandler.AddWriter(w)
	l.AddHandler(infoHandler)

	if !IsEnabledFor(golog.InfoLevel) {
		t.Fatal("Info should be enabled after the Info handler was added")
	}

	Info("info message")
	Infof("info message %d", 1)
	savedInfo("saved info message")
	savedInfof("saved info message %d", 1)
	if w.Buffer.Len() != 0 {
		t.Fatalf("Info functions installed while disabled wrote output after adding a handler: %q", w.Buffer.String())
	}

	SetDefaultLogger(l)
	Info("explicitly refreshed info")
	if got := w.String(); !strings.Contains(got, "explicitly refreshed info") || !strings.Contains(got, "log_test:") {
		t.Fatalf("SetDefaultLogger after configuration did not enable Info with its caller: %q", got)
	}
	w.Reset()

	SetDefaultLogger(nil)
	savedInfo("saved info after reset")
	savedInfof("saved info after reset %d", 1)
	if w.Buffer.Len() != 0 {
		t.Fatalf("copied disabled Info functions wrote output after resetting default logger: %q", w.Buffer.String())
	}
}

func TestIsEnabledFor(t *testing.T) {
	SetDefaultLogger(nil)
	if IsEnabledFor(golog.DebugLevel) {
		t.Error("nil logger is enabled for debug level")
	}

	l := golog.NewStdoutLogger()
	SetDefaultLogger(l)
	if IsEnabledFor(golog.DebugLevel) {
		t.Error("info logger is enabled for debug level")
	}
	if !IsEnabledFor(golog.InfoLevel) {
		t.Error("info logger is disabled for info level")
	}
	if !IsEnabledFor(golog.ErrorLevel) {
		t.Error("info logger is disabled for error level")
	}
}

func TestSetDefaultLoggerNilAndCopiedFunctionsKeepCapturedLogger(t *testing.T) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()
	defer SetDefaultLogger(nil)

	w := &memoryWriter{}
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)
	savedInfo := Info
	savedInfof := Infof

	Info("test")
	if w.Buffer.Len() == 0 {
		t.Fatal("memoryWriter is empty before resetting default logger")
	}
	w.Buffer.Reset()

	SetDefaultLogger(nil)
	Info("test")
	savedInfo("saved test")
	savedInfof("saved test %d", 1)
	if got := w.String(); !strings.Contains(got, "saved test") || !strings.Contains(got, "saved test 1") {
		t.Fatalf("copied functions did not keep using the original logger after resetting default logger: %q", got)
	}
	w.Reset()

	nextWriter := &memoryWriter{}
	nextHandler := golog.NewHandler(golog.InfoLevel, golog.ParseFormat("%m"))
	nextHandler.AddWriter(nextWriter)
	nextLogger := golog.NewLogger(golog.InfoLevel)
	nextLogger.AddHandler(nextHandler)
	SetDefaultLogger(nextLogger)

	savedInfo("reconfigured")
	savedInfof("reconfigured %d", 1)
	if got := w.String(); !strings.Contains(got, "reconfigured") || !strings.Contains(got, "reconfigured 1") {
		t.Fatalf("copied functions did not keep using the original logger after changing defaults: %q", got)
	}

	Info("new default")
	Infof("new default %d", 2)
	if got, want := nextWriter.String(), "new default\nnew default 2\n"; got != want {
		t.Fatalf("new package functions output = %q, want %q", got, want)
	}

	SetDefaultLogger(nil)
	l.Close()
	nextLogger.Close()
}

func BenchmarkDiscardLogger(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := golog.NewDiscardWriter()
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		Infof("test")
	}
	l.Close()
}

// BenchmarkDiscardLoggerNoSource uses a format without %s/%S, so the logger
// skips the Caller() stack walk. Compare against BenchmarkDiscardLogger to see
// the cost of resolving the source location.
func BenchmarkDiscardLoggerNoSource(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := golog.NewDiscardWriter()
	h := golog.NewHandler(golog.InfoLevel, golog.ParseFormat("[%l %D %T] %m"))
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		Infof("test")
	}
	l.Close()
}

// BenchmarkMixedLevelCaller measures a no-source Info handler alongside a
// source-rendering Error handler. Info records should skip the Caller() lookup.
func BenchmarkMixedLevelCaller(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	infoHandler := golog.NewHandler(golog.InfoLevel, golog.ParseFormat("[%l %D %T] %m"))
	infoHandler.AddWriter(golog.NewDiscardWriter())
	errorHandler := golog.NewHandler(golog.ErrorLevel, golog.DefaultFormatter)
	errorHandler.AddWriter(golog.NewDiscardWriter())

	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(infoHandler)
	l.AddHandler(errorHandler)
	SetDefaultLogger(l)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		Infof("test")
	}
	l.Close()
}

func BenchmarkDiscardLoggerParallel(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := golog.NewDiscardWriter()
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			Infof("test")
		}
	})
	l.Close()
}

func BenchmarkDiscardLoggerWithArgs(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := golog.NewDiscardWriter()
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		Infof("count=%d name=%s", i, "test")
	}
	l.Close()
}

func BenchmarkDiscardLoggerWithArgsParallel(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := golog.NewDiscardWriter()
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			Infof("count=%d name=%s", i, "test")
			i++
		}
	})
	l.Close()
}

func BenchmarkDiscardLoggerWithoutTimer(b *testing.B) {
	w := golog.NewDiscardWriter()
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		Infof("test")
	}
	l.Close()
}

func BenchmarkDiscardLoggerWithoutTimerParallel(b *testing.B) {
	w := golog.NewDiscardWriter()
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			Infof("test")
		}
	})
	l.Close()
}

func BenchmarkNopLog(b *testing.B) {
	w := golog.NewDiscardWriter()
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		Debugf("test")
	}
	l.Close()
}

func BenchmarkNopLogParallel(b *testing.B) {
	w := golog.NewDiscardWriter()
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			Debugf("test")
		}
	})
	l.Close()
}

func BenchmarkMultiLevels(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := golog.NewDiscardWriter()
	dh := golog.NewHandler(golog.DebugLevel, golog.DefaultFormatter)
	dh.AddWriter(w)
	ih := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	ih.AddWriter(w)
	wh := golog.NewHandler(golog.WarnLevel, golog.DefaultFormatter)
	wh.AddWriter(w)
	eh := golog.NewHandler(golog.ErrorLevel, golog.DefaultFormatter)
	eh.AddWriter(w)
	ch := golog.NewHandler(golog.CritLevel, golog.DefaultFormatter)
	ch.AddWriter(w)

	l := golog.NewLogger(golog.WarnLevel)
	l.AddHandler(dh)
	l.AddHandler(ih)
	l.AddHandler(wh)
	l.AddHandler(eh)
	l.AddHandler(ch)
	SetDefaultLogger(l)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		Debugf("test")
		Infof("test")
		Warnf("test")
		Errorf("test")
		Critf("test")
	}
	l.Close()
}

func BenchmarkMultiLevelsParallel(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	w := golog.NewDiscardWriter()
	dh := golog.NewHandler(golog.DebugLevel, golog.DefaultFormatter)
	dh.AddWriter(w)
	ih := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	ih.AddWriter(w)
	wh := golog.NewHandler(golog.WarnLevel, golog.DefaultFormatter)
	wh.AddWriter(w)
	eh := golog.NewHandler(golog.ErrorLevel, golog.DefaultFormatter)
	eh.AddWriter(w)
	ch := golog.NewHandler(golog.CritLevel, golog.DefaultFormatter)
	ch.AddWriter(w)

	l := golog.NewLogger(golog.WarnLevel)
	l.AddHandler(dh)
	l.AddHandler(ih)
	l.AddHandler(wh)
	l.AddHandler(eh)
	l.AddHandler(ch)
	SetDefaultLogger(l)

	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			Debugf("test")
			Infof("test")
			Warnf("test")
			Errorf("test")
			Critf("test")
		}
	})
	l.Close()
}

func BenchmarkBufferedFileLogger(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	path := filepath.Join(b.TempDir(), "test.log")
	w, err := golog.NewBufferedFileWriter(path)
	requireFileWriterBenchmark(b, err)
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		Infof("test")
	}
	l.Close()
}

func BenchmarkBufferedFileLoggerParallel(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	path := filepath.Join(b.TempDir(), "test.log")
	w, err := golog.NewBufferedFileWriter(path)
	requireFileWriterBenchmark(b, err)
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			Infof("test")
		}
	})
	l.Close()
}

func BenchmarkConcurrentFileLogger(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	path := filepath.Join(b.TempDir(), "test.log")
	w, err := golog.NewConcurrentFileWriter(path, golog.BufferSize(1024*1024*8))
	requireFileWriterBenchmark(b, err)
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		Infof("test")
	}
	l.Close()
}

func BenchmarkConcurrentFileLoggerParallel(b *testing.B) {
	golog.StartFastTimer()
	defer golog.StopFastTimer()

	path := filepath.Join(b.TempDir(), "test.log")
	w, err := golog.NewConcurrentFileWriter(path, golog.BufferSize(1024*1024*8))
	requireFileWriterBenchmark(b, err)
	h := golog.NewHandler(golog.InfoLevel, golog.DefaultFormatter)
	h.AddWriter(w)
	l := golog.NewLogger(golog.InfoLevel)
	l.AddHandler(h)
	SetDefaultLogger(l)

	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			Infof("test")
		}
	})
	l.Close()
}
