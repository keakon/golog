package log

import (
	"github.com/keakon/golog"
)

var defaultLogger *golog.Logger

func nop(args ...interface{})              {}
func nopf(msg string, args ...interface{}) {}

var (
	// Debug logs a debug level message. It uses fmt.Fprint() to format args.
	Debug = nop
	// Info logs an info level message. It uses fmt.Fprint() to format args.
	Info = nop
	// Warn logs a warning level message. It uses fmt.Fprint() to format args.
	Warn = nop
	// Error logs an error level message. It uses fmt.Fprint() to format args.
	Error = nop
	// Crit logs a critical level message. It uses fmt.Fprint() to format args.
	Crit = nop

	// Debugf logs a debug level message. It uses fmt.Fprintf() to format msg and args.
	Debugf = nopf
	// Infof logs an info level message. It uses fmt.Fprintf() to format msg and args.
	Infof = nopf
	// Warnf logs a warning level message. It uses fmt.Fprintf() to format msg and args.
	Warnf = nopf
	// Errorf logs an error level message. It uses fmt.Fprintf() to format msg and args.
	Errorf = nopf
	// Critf logs a critical level message. It uses fmt.Fprintf() to format msg and args.
	Critf = nopf

	// logVars / logfVars index by log level so SetDefaultLogger and SetLogFunc /
	// SetLogfFunc can rewrite the matching package-level dispatch variable directly,
	// without a switch.
	logVars = [5]*func(args ...interface{}){
		&Debug, &Info, &Warn, &Error, &Crit,
	}
	logfVars = [5]*func(msg string, args ...interface{}){
		&Debugf, &Infof, &Warnf, &Errorf, &Critf,
	}
)

func makeLogFunc(l *golog.Logger, level golog.Level) func(args ...interface{}) {
	if !l.IsEnabledFor(level) {
		return nop
	}
	if !l.NeedsCallerFor(level) {
		return func(args ...interface{}) {
			l.Log(level, "", 0, "", args...)
		}
	}
	return func(args ...interface{}) {
		file, line := golog.Caller(1)
		l.Log(level, file, line, "", args...)
	}
}

func makeLogfFunc(l *golog.Logger, level golog.Level) func(msg string, args ...interface{}) {
	if !l.IsEnabledFor(level) {
		return nopf
	}
	if !l.NeedsCallerFor(level) {
		return func(msg string, args ...interface{}) {
			l.Log(level, "", 0, msg, args...)
		}
	}
	return func(msg string, args ...interface{}) {
		file, line := golog.Caller(1)
		l.Log(level, file, line, msg, args...)
	}
}

// SetLogFunc sets the log function with the specified level for the defaultLogger.
// SetDefaultLogger should be called before this function. Changing the default
// logger overwrites functions set here.
func SetLogFunc(f func(args ...interface{}), level golog.Level) {
	if int(level) < len(logVars) {
		*logVars[level] = f
	}
}

// SetLogfFunc sets the logf function with the specified level for the defaultLogger.
// SetDefaultLogger should be called before this function. Changing the default
// logger overwrites functions set here.
func SetLogfFunc(f func(msg string, args ...interface{}), level golog.Level) {
	if int(level) < len(logfVars) {
		*logfVars[level] = f
	}
}

// SetDefaultLogger sets the logger as the defaultLogger.
// The logging functions in this package use it as their logger.
// This function should be called before using the logging functions below.
//
// The package-level functions capture the logger and its enabled levels and
// caller requirements when this function is called. Configure the logger and
// its handlers before calling SetDefaultLogger, and complete configuration
// before starting concurrent logging.
func SetDefaultLogger(l *golog.Logger) {
	defaultLogger = l
	if l == nil {
		for level := golog.DebugLevel; level <= golog.CritLevel; level++ {
			*logVars[level] = nop
			*logfVars[level] = nopf
		}
		return
	}
	for level := golog.DebugLevel; level <= golog.CritLevel; level++ {
		*logVars[level] = makeLogFunc(l, level)
		*logfVars[level] = makeLogfFunc(l, level)
	}
}

// IsEnabledFor returns whether the default logger is enabled for the level.
func IsEnabledFor(level golog.Level) bool {
	return defaultLogger != nil && defaultLogger.IsEnabledFor(level)
}
