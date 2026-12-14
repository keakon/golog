package golog

import (
	"bytes"
	"fmt"
	"os"
)

var unknownFile = []byte("???")

var (
	defaultFormat       = "[%l %D %T %s] %m"
	timedRotatingFormat = "[%l %T %s] %m"
	noSourceFormat      = "[%l %D %T] %m"

	// DefaultFormatter is the default formatter
	DefaultFormatter = ParseFormat(defaultFormat)
	// TimedRotatingFormatter is a formatter for TimedRotatingFileWriter
	TimedRotatingFormatter = ParseFormat(timedRotatingFormat)
)

// A Formatter containing a sequence of FormatParts.
type Formatter struct {
	formatParts []FormatPart
	fastPath    formatFastPath
	// needsCaller reports whether the format contains a source directive (%s or %S),
	// i.e. whether the caller's file and line are actually rendered. Loggers use it
	// to skip the relatively expensive Caller() stack walk when no handler needs it.
	needsCaller bool
}

type formatFastPath uint8

const (
	formatFastPathNone formatFastPath = iota
	formatFastPathDefault
	formatFastPathTimedRotating
	formatFastPathNoSource
)

// NeedsCaller reports whether the formatter renders the source file/line,
// i.e. whether its format string contains a %s or %S directive.
func (f *Formatter) NeedsCaller() bool {
	return f.needsCaller
}

// ParseFormat parses a format string into a formatter.
func ParseFormat(format string) (formatter *Formatter) {
	if format == "" {
		return
	}
	formatter = &Formatter{}
	formatter.findParts([]byte(format))
	formatter.appendByte('\n')
	formatter.fastPath = detectFormatFastPath(format)
	return
}

/*
Format formats a record to a bytes.Buffer.
Supported format directives:

	%%: %
	%l: short name of the level
	%T: time string (HH:MM:SS)
	%D: date string (YYYY-mm-DD)
	%s: source code string (filename:line)
	%S: full source code string (/path/filename.go:line)
	%m: formatted message

Format directives in the format string are interpreted; only literal template
bytes are written verbatim. Message and source output bytes are not escaped or
validated and may contain newlines, control characters, or invalid UTF-8.
*/
func (f *Formatter) Format(r *Record, buf *bytes.Buffer) {
	switch f.fastPath {
	case formatFastPathDefault:
		writeDefaultFormat(r, buf)
		return
	case formatFastPathTimedRotating:
		writeTimedRotatingFormat(r, buf)
		return
	case formatFastPathNoSource:
		writeNoSourceFormat(r, buf)
		return
	}
	for _, part := range f.formatParts {
		part.Format(r, buf)
	}
}

func detectFormatFastPath(format string) formatFastPath {
	switch format {
	case defaultFormat:
		return formatFastPathDefault
	case timedRotatingFormat:
		return formatFastPathTimedRotating
	case noSourceFormat:
		return formatFastPathNoSource
	default:
		return formatFastPathNone
	}
}

// findParts iteratively scans the format string and emits FormatParts.
// Trailing '%' (no directive following) and unknown directives are emitted as
// literal bytes, matching the historical behaviour.
func (f *Formatter) findParts(format []byte) {
	for len(format) > 0 {
		index := bytes.IndexByte(format, '%')
		if index < 0 || index == len(format)-1 {
			// no '%' or trailing '%': everything is a literal
			if len(format) == 1 {
				f.appendByte(format[0])
			} else {
				f.appendBytes(format)
			}
			return
		}
		if index > 0 {
			if index == 1 {
				f.appendByte(format[0])
			} else {
				f.appendBytes(format[:index])
			}
		}
		switch c := format[index+1]; c {
		case '%':
			f.appendByte('%')
		case 'l':
			f.formatParts = append(f.formatParts, &LevelFormatPart{})
		case 'T':
			f.formatParts = append(f.formatParts, &TimeFormatPart{})
		case 'D':
			f.formatParts = append(f.formatParts, &DateFormatPart{})
		case 's':
			f.formatParts = append(f.formatParts, &SourceFormatPart{})
			f.needsCaller = true
		case 'S':
			f.formatParts = append(f.formatParts, &FullSourceFormatPart{})
			f.needsCaller = true
		case 'm':
			f.formatParts = append(f.formatParts, &MessageFormatPart{})
		default:
			f.appendBytes([]byte{'%', c})
		}
		format = format[index+2:]
	}
}

// FormatPart is an interface containing the Format() method.
type FormatPart interface {
	Format(r *Record, buf *bytes.Buffer)
}

// ByteFormatPart is a FormatPart containing a byte.
type ByteFormatPart struct {
	byte byte
}

// Format writes its byte to the buf.
func (p *ByteFormatPart) Format(r *Record, buf *bytes.Buffer) {
	buf.WriteByte(p.byte)
}

// appendByte appends a byte to the formatter.
// If the previous FormatPart is a ByteFormatPart or BytesFormatPart, they will be merged into a BytesFormatPart;
// otherwise a new ByteFormatPart will be created.
func (f *Formatter) appendByte(b byte) {
	parts := f.formatParts
	count := len(parts)
	if count == 0 {
		f.formatParts = append(parts, &ByteFormatPart{byte: b})
	} else {
		var p FormatPart
		lastPart := parts[count-1]
		switch lp := lastPart.(type) {
		case *ByteFormatPart:
			p = &BytesFormatPart{
				bytes: []byte{lp.byte, b},
			}
		case *BytesFormatPart:
			p = &BytesFormatPart{
				bytes: append(lp.bytes, b),
			}
		default:
			p = &ByteFormatPart{byte: b}
			f.formatParts = append(parts, p)
			return
		}
		f.formatParts[count-1] = p
	}
}

// BytesFormatPart is a FormatPart containing a byte slice.
type BytesFormatPart struct {
	bytes []byte
}

// Format writes its bytes to the buf.
func (p *BytesFormatPart) Format(r *Record, buf *bytes.Buffer) {
	buf.Write(p.bytes)
}

// appendBytes appends a byte slice to the formatter.
// If the previous FormatPart is a ByteFormatPart or BytesFormatPart, the bytes
// are merged into a single BytesFormatPart so consecutive literals are emitted
// in one Write call; otherwise a new BytesFormatPart is created.
//
// The *ByteFormatPart branch is reachable in practice: a directive followed by a
// single-character literal followed by an unknown directive (e.g. "%lx%da")
// causes findParts to call appendByte (leaving a *ByteFormatPart at the tail)
// then immediately appendBytes for the unknown directive's "%c" literal.
func (f *Formatter) appendBytes(bs []byte) {
	parts := f.formatParts
	count := len(parts)
	if count == 0 {
		f.formatParts = append(parts, &BytesFormatPart{bytes: bs})
		return
	}
	switch lp := parts[count-1].(type) {
	case *ByteFormatPart:
		merged := make([]byte, 0, 1+len(bs))
		merged = append(merged, lp.byte)
		merged = append(merged, bs...)
		f.formatParts[count-1] = &BytesFormatPart{bytes: merged}
	case *BytesFormatPart:
		f.formatParts[count-1] = &BytesFormatPart{bytes: append(lp.bytes, bs...)}
	default:
		f.formatParts = append(parts, &BytesFormatPart{bytes: bs})
	}
}

// LevelFormatPart is a FormatPart of the level placeholder.
type LevelFormatPart struct{}

// Format writes the short level name of the record to the buf.
func (p *LevelFormatPart) Format(r *Record, buf *bytes.Buffer) {
	writeLevel(r, buf)
}

func writeLevel(r *Record, buf *bytes.Buffer) {
	if int(r.level) < len(levelNames) {
		buf.WriteByte(levelNames[int(r.level)])
	} else {
		buf.WriteByte('?')
	}
}

// TimeFormatPart is a FormatPart of the time placeholder.
type TimeFormatPart struct{}

// Format writes the time string of the record to the buf.
func (p *TimeFormatPart) Format(r *Record, buf *bytes.Buffer) {
	writeTime(r, buf)
}

func writeTime(r *Record, buf *bytes.Buffer) {
	if r.time == "" {
		hour, min, sec := r.tm.Clock()
		buf.Write(uint2Bytes2(hour))
		buf.WriteByte(':')
		buf.Write(uint2Bytes2(min))
		buf.WriteByte(':')
		buf.Write(uint2Bytes2(sec))
	} else {
		buf.WriteString(r.time)
	}
}

// DateFormatPart is a FormatPart of the date placeholder.
type DateFormatPart struct{}

// Format writes the date string of the record to the buf.
func (p *DateFormatPart) Format(r *Record, buf *bytes.Buffer) {
	writeDate(r, buf)
}

func writeDate(r *Record, buf *bytes.Buffer) {
	if r.date == "" {
		year, mon, day := r.tm.Date()
		buf.Write(uint2Bytes4(year))
		buf.WriteByte('-')
		buf.Write(uint2Bytes2(int(mon)))
		buf.WriteByte('-')
		buf.Write(uint2Bytes2(day))
	} else {
		buf.WriteString(r.date)
	}
}

func writeDefaultFormat(r *Record, buf *bytes.Buffer) {
	buf.WriteByte('[')
	writeLevel(r, buf)
	buf.WriteByte(' ')
	writeDate(r, buf)
	buf.WriteByte(' ')
	writeTime(r, buf)
	buf.WriteByte(' ')
	writeSource(r, buf)
	buf.WriteString("] ")
	writeMessage(r, buf)
	buf.WriteByte('\n')
}

func writeTimedRotatingFormat(r *Record, buf *bytes.Buffer) {
	buf.WriteByte('[')
	writeLevel(r, buf)
	buf.WriteByte(' ')
	writeTime(r, buf)
	buf.WriteByte(' ')
	writeSource(r, buf)
	buf.WriteString("] ")
	writeMessage(r, buf)
	buf.WriteByte('\n')
}

func writeNoSourceFormat(r *Record, buf *bytes.Buffer) {
	buf.WriteByte('[')
	writeLevel(r, buf)
	buf.WriteByte(' ')
	writeDate(r, buf)
	buf.WriteByte(' ')
	writeTime(r, buf)
	buf.WriteString("] ")
	writeMessage(r, buf)
	buf.WriteByte('\n')
}

// SourceFormatPart is a FormatPart of the source code placeholder.
type SourceFormatPart struct{}

// Format writes the source file name and line number of the record to the buf.
func (p *SourceFormatPart) Format(r *Record, buf *bytes.Buffer) {
	writeSource(r, buf)
}

func writeSource(r *Record, buf *bytes.Buffer) {
	if r.line > 0 {
		length := len(r.file)
		if length > 0 {
			start := 0
			end := length
			for i := length - 1; i >= 0; i-- {
				c := r.file[i]
				if os.IsPathSeparator(c) {
					start = i + 1
					break
				} else if c == '.' && end == length {
					// Strip only the final extension: keep dots earlier in the
					// base name (e.g. "my.module.go" -> "my.module").
					end = i
				}
			}
			buf.WriteString(r.file[start:end])
			buf.WriteByte(':')
			writeUintToBuf(buf, r.line)
			return
		}
	}
	buf.Write(unknownFile)
}

// FullSourceFormatPart is a FormatPart of the full source code placeholder.
type FullSourceFormatPart struct{}

// Format writes the source file path and line number of the record to the buf.
func (p *FullSourceFormatPart) Format(r *Record, buf *bytes.Buffer) {
	writeFullSource(r, buf)
}

func writeFullSource(r *Record, buf *bytes.Buffer) {
	if r.line > 0 {
		buf.WriteString(r.file)
		buf.WriteByte(':')
		writeUintToBuf(buf, r.line)
	} else {
		buf.Write(unknownFile)
	}
}

// MessageFormatPart is a FormatPart of the message placeholder.
type MessageFormatPart struct{}

// Format writes the formatted message with args to the buf.
func (p *MessageFormatPart) Format(r *Record, buf *bytes.Buffer) {
	writeMessage(r, buf)
}

func writeMessage(r *Record, buf *bytes.Buffer) {
	if len(r.args) > 0 {
		if r.message == "" {
			fmt.Fprint(buf, r.args...)
		} else {
			fmt.Fprintf(buf, r.message, r.args...)
		}
	} else if r.message != "" {
		buf.WriteString(r.message)
	}
}
