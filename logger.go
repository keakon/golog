package golog

import (
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Level specifies the log level.
type Level uint8

// All the log levels.
const (
	DebugLevel Level = iota
	InfoLevel
	WarnLevel
	ErrorLevel
	CritLevel

	disabledLevel Level = ^Level(0)
)

// numLevels is the number of levels from DebugLevel to CritLevel.
const numLevels = int(CritLevel) + 1

var (
	levelNames = []byte("DIWEC")

	internalLogger *Logger

	recordPool = sync.Pool{
		New: func() interface{} {
			return &Record{}
		},
	}
)

// maxLogErrorsInFlight bounds the logError calls running at once. Handler.Handle
// skips logError for the internalLogger's own handlers, but an internal writer
// that forwards records to a normal golog logger whose writer fails would
// otherwise recurse until the stack overflows: each nested call stays in
// flight, so the bound stops the recursion after that many levels. The bound
// is shared by all goroutines without tracking their identity, so a burst of
// more concurrent reports than this drops the excess; reporting is best effort.
const maxLogErrorsInFlight = 64

var logErrorsInFlight atomic.Int32

// logError reports an internal error through the configured internalLogger, if any.
// Callers must not hold a writer lock: the internal logger may write through
// that same writer. Write errors of the internalLogger's own handlers never
// reach logError, because Handler.Handle skips it for internal handlers, and
// maxLogErrorsInFlight bounds recursion through other loggers.
func logError(err error) {
	if internalLogger == nil {
		return
	}
	if logErrorsInFlight.Add(1) > maxLogErrorsInFlight {
		logErrorsInFlight.Add(-1)
		return
	}
	defer logErrorsInFlight.Add(-1)
	file, line := Caller(1)
	internalLogger.Log(ErrorLevel, file, line, err.Error())
}

// A Record is an item which contains required context for the logger.
type Record struct {
	date    string
	time    string
	file    string
	message string
	args    []interface{}
	tm      time.Time
	line    int
	level   Level
}

// A Logger is a leveled logger with several handlers.
type Logger struct {
	handlers     []*Handler
	minLevel     Level // the min level of the logger and its handlers
	level        Level // the lowest acceptable level of the logger
	isInternal   bool
	needsCaller  bool  // whether any handler's formatter renders the source (%s/%S)
	callerLevels uint8 // bit i is set when a level-i record's source is rendered by some handler
}

// NewLogger creates a new Logger of the given level.
// Messages with lower level than the logger will be ignored.
func NewLogger(lv Level) *Logger {
	return &Logger{level: lv, minLevel: disabledLevel} // disable all levels for empty logger
}

// AddHandler adds a Handler to the Logger.
func (l *Logger) AddHandler(h *Handler) {
	h.isInternal = l.isInternal
	l.handlers = append(l.handlers, h)

	// Track whether any handler actually renders the source location, so the
	// logging methods can skip Caller() when it would be discarded. A nil
	// formatter is treated conservatively as needing the caller.
	if h.formatter == nil || h.formatter.needsCaller {
		l.needsCaller = true
		// This handler handles every level from its own upwards; records below
		// its level are ignored by it, so they may not need the caller.
		for lv := h.level; int(lv) < numLevels; lv++ {
			l.callerLevels |= 1 << lv
		}
	}

	if len(l.handlers) > 1 {
		sort.Slice(l.handlers, func(i, j int) bool {
			return l.handlers[i].level < l.handlers[j].level
		})
	}

	minLevel := l.handlers[0].level
	if l.level >= minLevel {
		l.minLevel = l.level
	} else {
		l.minLevel = minLevel
	}
}

// IsEnabledFor returns whether it's enabled for the level.
func (l *Logger) IsEnabledFor(level Level) bool {
	return l.minLevel <= level
}

// GetMinLevel returns its minLevel.
// Records lower than its minLevel will be ignored.
func (l *Logger) GetMinLevel() Level {
	return l.minLevel
}

// NeedsCaller reports whether any of the logger's handlers renders the source
// file and line (i.e. uses a %s or %S directive). When it returns false the
// logging methods skip the Caller() stack walk.
func (l *Logger) NeedsCaller() bool {
	return l.needsCaller
}

// NeedsCallerFor reports whether a record of the given level has its source file
// and line rendered by at least one handler, i.e. whether the logging methods
// must call Caller() for that level.
// Levels above CritLevel report false.
func (l *Logger) NeedsCallerFor(level Level) bool {
	if int(level) >= numLevels {
		return false
	}
	return l.callerLevels&(1<<level) != 0
}

// Log logs a message with context.
// A logger should check the message level before call its Log().
// The line param should be uint32.
// It's not thread-safe, concurrent messages may be written in a random order
// through different handlers or writers.
// But two messages won't be mixed in a single line.
func (l *Logger) Log(lv Level, file string, line int, msg string, args ...interface{}) {
	r := recordPool.Get().(*Record)
	r.level = lv
	if snap := fastTimer.load(); snap != nil {
		r.date = snap.date
		r.time = snap.time
	} else {
		r.date = ""
		r.time = ""
		r.tm = now()
	}
	r.file = file
	r.line = line
	r.message = msg
	r.args = args

	for _, h := range l.handlers {
		if !h.Handle(r) {
			break
		}
	}

	// Clear references before returning the record to the pool so a pooled
	// record does not pin the previous message, file name or args in memory.
	r.message = ""
	r.file = ""
	r.args = nil
	recordPool.Put(r)
}

// Close closes its handlers.
// It's safe to call this method more than once.
func (l *Logger) Close() {
	for _, h := range l.handlers {
		h.Close()
	}
	l.handlers = nil
}

// Debug logs a debug level message. It uses fmt.Fprint() to format args.
func (l *Logger) Debug(args ...interface{}) {
	if l.IsEnabledFor(DebugLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(DebugLevel) {
			file, line = Caller(1) // deeper caller will be more expensive
		}
		l.Log(DebugLevel, file, line, "", args...)
	}
}

// Debugf logs a debug level message. It uses fmt.Fprintf() to format msg and args.
func (l *Logger) Debugf(msg string, args ...interface{}) {
	if l.IsEnabledFor(DebugLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(DebugLevel) {
			file, line = Caller(1)
		}
		l.Log(DebugLevel, file, line, msg, args...)
	}
}

// Info logs a info level message. It uses fmt.Fprint() to format args.
func (l *Logger) Info(args ...interface{}) {
	if l.IsEnabledFor(InfoLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(InfoLevel) {
			file, line = Caller(1)
		}
		l.Log(InfoLevel, file, line, "", args...)
	}
}

// Infof logs a info level message. It uses fmt.Fprintf() to format msg and args.
func (l *Logger) Infof(msg string, args ...interface{}) {
	if l.IsEnabledFor(InfoLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(InfoLevel) {
			file, line = Caller(1)
		}
		l.Log(InfoLevel, file, line, msg, args...)
	}
}

// Warn logs a warning level message. It uses fmt.Fprint() to format args.
func (l *Logger) Warn(args ...interface{}) {
	if l.IsEnabledFor(WarnLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(WarnLevel) {
			file, line = Caller(1)
		}
		l.Log(WarnLevel, file, line, "", args...)
	}
}

// Warnf logs a warning level message. It uses fmt.Fprintf() to format msg and args.
func (l *Logger) Warnf(msg string, args ...interface{}) {
	if l.IsEnabledFor(WarnLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(WarnLevel) {
			file, line = Caller(1)
		}
		l.Log(WarnLevel, file, line, msg, args...)
	}
}

// Error logs an error level message. It uses fmt.Fprint() to format args.
func (l *Logger) Error(args ...interface{}) {
	if l.IsEnabledFor(ErrorLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(ErrorLevel) {
			file, line = Caller(1)
		}
		l.Log(ErrorLevel, file, line, "", args...)
	}
}

// Errorf logs a error level message. It uses fmt.Fprintf() to format msg and args.
func (l *Logger) Errorf(msg string, args ...interface{}) {
	if l.IsEnabledFor(ErrorLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(ErrorLevel) {
			file, line = Caller(1)
		}
		l.Log(ErrorLevel, file, line, msg, args...)
	}
}

// Crit logs a critical level message. It uses fmt.Fprint() to format args.
func (l *Logger) Crit(args ...interface{}) {
	if l.IsEnabledFor(CritLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(CritLevel) {
			file, line = Caller(1)
		}
		l.Log(CritLevel, file, line, "", args...)
	}
}

// Critf logs a critical level message. It uses fmt.Fprintf() to format msg and args.
func (l *Logger) Critf(msg string, args ...interface{}) {
	if l.IsEnabledFor(CritLevel) {
		var file string
		var line int
		if l.NeedsCallerFor(CritLevel) {
			file, line = Caller(1)
		}
		l.Log(CritLevel, file, line, msg, args...)
	}
}

// NewLoggerWithWriter creates an info level logger with a writer.
func NewLoggerWithWriter(w io.WriteCloser) *Logger {
	h := NewHandler(InfoLevel, DefaultFormatter)
	h.AddWriter(w)
	l := NewLogger(InfoLevel)
	l.AddHandler(h)
	return l
}

// NewStdoutLogger creates a logger with a stdout writer.
func NewStdoutLogger() *Logger {
	return NewLoggerWithWriter(NewStdoutWriter())
}

// NewStderrLogger creates a logger with a stderr writer.
func NewStderrLogger() *Logger {
	return NewLoggerWithWriter(NewStderrWriter())
}

// SetInternalLogger sets a logger as the internalLogger which is used to log internal errors.
// The logger and its handlers will be marked as internal, so do not reuse them.
// The internalLogger may discard its own errors to prevent recursive log.
func SetInternalLogger(l *Logger) {
	if internalLogger != nil {
		internalLogger.isInternal = false
		for _, h := range internalLogger.handlers {
			h.isInternal = false
		}
	}

	if l != nil {
		l.isInternal = true
		for _, h := range l.handlers {
			h.isInternal = true
		}
	}

	internalLogger = l
}
