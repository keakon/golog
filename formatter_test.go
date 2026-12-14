package golog

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseFormat(t *testing.T) {
	if ParseFormat("") != nil {
		t.Error("ParseFormat empty string is not nil")
	}

	formatter := ParseFormat("%")
	if len(formatter.formatParts) != 1 {
		t.Error("ParseFormat % failed")
	}
	p, ok := formatter.formatParts[0].(*BytesFormatPart)
	if !ok {
		t.Error("ParseFormat % failed")
	}
	if string(p.bytes) != "%\n" {
		t.Error("ParseFormat % failed")
	}

	formatter = ParseFormat("%%")
	if len(formatter.formatParts) != 1 {
		t.Error("ParseFormat % failed")
	}
	p, ok = formatter.formatParts[0].(*BytesFormatPart)
	if !ok {
		t.Error("ParseFormat % failed")
	}
	if string(p.bytes) != "%\n" {
		t.Error("ParseFormat % failed")
	}

	formatter = ParseFormat("%a")
	if len(formatter.formatParts) != 1 {
		t.Error("ParseFormat %a failed")
	}
	p, ok = formatter.formatParts[0].(*BytesFormatPart)
	if !ok {
		t.Error("ParseFormat %a failed")
	}
	if string(p.bytes) != "%a\n" {
		t.Error("ParseFormat %a failed")
	}

	formatter = ParseFormat("% %")
	if len(formatter.formatParts) != 1 {
		t.Error("ParseFormat % % failed")
	}
	p, ok = formatter.formatParts[0].(*BytesFormatPart)
	if !ok {
		t.Error("ParseFormat % % failed")
	}
	if string(p.bytes) != "% %\n" {
		t.Error("ParseFormat % % failed")
	}

	formatter = ParseFormat("% %a")
	if len(formatter.formatParts) != 1 {
		t.Error("ParseFormat % %a failed")
	}
	p, ok = formatter.formatParts[0].(*BytesFormatPart)
	if !ok {
		t.Error("ParseFormat % %a failed")
	}
	if string(p.bytes) != "% %a\n" {
		t.Error("ParseFormat % %a failed")
	}

	formatter = ParseFormat("abc")
	if len(formatter.formatParts) != 1 {
		t.Error("ParseFormat abc failed")
	}
	p, ok = formatter.formatParts[0].(*BytesFormatPart)
	if !ok {
		t.Error("ParseFormat abc failed")
	}
	if string(p.bytes) != "abc\n" {
		t.Error("ParseFormat abc failed")
	}

	formatter = ParseFormat("%S")
	if len(formatter.formatParts) != 2 {
		t.Error("ParseFormat abc failed")
	}
	if _, ok = formatter.formatParts[0].(*FullSourceFormatPart); !ok {
		t.Error("ParseFormat %S failed")
	}
	if _, ok = formatter.formatParts[1].(*ByteFormatPart); !ok {
		t.Error("ParseFormat %S failed")
	}

	if len(DefaultFormatter.formatParts) != 11 {
		t.Errorf("formatParts are %d", len(DefaultFormatter.formatParts))
	}

	part0, ok := DefaultFormatter.formatParts[0].(*ByteFormatPart)
	if !ok {
		t.Errorf("part0 is " + reflect.TypeOf(DefaultFormatter.formatParts[0]).String())
	}
	if part0.byte != '[' {
		t.Errorf("byte of part0 is %d", part0.byte)
	}

	_, ok = DefaultFormatter.formatParts[1].(*LevelFormatPart)
	if !ok {
		t.Errorf("part1 is " + reflect.TypeOf(DefaultFormatter.formatParts[1]).String())
	}

	part2, ok := DefaultFormatter.formatParts[2].(*ByteFormatPart)
	if !ok {
		t.Errorf("part2 is " + reflect.TypeOf(DefaultFormatter.formatParts[2]).String())
	}
	if part2.byte != ' ' {
		t.Errorf("byte of part2 is %d", part2.byte)
	}

	_, ok = DefaultFormatter.formatParts[3].(*DateFormatPart)
	if !ok {
		t.Errorf("part3 is " + reflect.TypeOf(DefaultFormatter.formatParts[3]).String())
	}

	part4, ok := DefaultFormatter.formatParts[4].(*ByteFormatPart)
	if !ok {
		t.Errorf("part4 is " + reflect.TypeOf(DefaultFormatter.formatParts[4]).String())
	}
	if part4.byte != ' ' {
		t.Errorf("byte of part4 is %d", part4.byte)
	}

	_, ok = DefaultFormatter.formatParts[5].(*TimeFormatPart)
	if !ok {
		t.Errorf("part5 is " + reflect.TypeOf(DefaultFormatter.formatParts[5]).String())
	}

	part6, ok := DefaultFormatter.formatParts[6].(*ByteFormatPart)
	if !ok {
		t.Errorf("part6 is " + reflect.TypeOf(DefaultFormatter.formatParts[6]).String())
	}
	if part6.byte != ' ' {
		t.Errorf("byte of part6 is %d", part6.byte)
	}

	_, ok = DefaultFormatter.formatParts[7].(*SourceFormatPart)
	if !ok {
		t.Errorf("part7 is " + reflect.TypeOf(DefaultFormatter.formatParts[7]).String())
	}

	part8, ok := DefaultFormatter.formatParts[8].(*BytesFormatPart)
	if !ok {
		t.Errorf("part8 is " + reflect.TypeOf(DefaultFormatter.formatParts[8]).String())
	}
	bs := part8.bytes
	if len(bs) != 2 || bs[0] != ']' || bs[1] != ' ' {
		t.Errorf("bytes of part8 is " + string(part8.bytes))
	}

	_, ok = DefaultFormatter.formatParts[9].(*MessageFormatPart)
	if !ok {
		t.Errorf("part9 is " + reflect.TypeOf(DefaultFormatter.formatParts[9]).String())
	}

	part10, ok := DefaultFormatter.formatParts[10].(*ByteFormatPart)
	if !ok {
		t.Errorf("part10 is " + reflect.TypeOf(DefaultFormatter.formatParts[10]).String())
	}
	if part10.byte != '\n' {
		t.Errorf("byte of part6 is %d", part6.byte)
	}
}

// TestAppendBytesMergesPrecedingByteFormatPart guards against regressing the
// merge of a *ByteFormatPart with a following appendBytes call. The format
// "%lx%da" exercises this path: findParts emits LevelFormatPart, then
// appendByte('x') (single-char literal prefix), then appendBytes("%d") for the
// unknown directive 'd'. The expected result is a single BytesFormatPart
// containing "x%da\n", not a ByteFormatPart followed by a separate
// BytesFormatPart.
func TestAppendBytesMergesPrecedingByteFormatPart(t *testing.T) {
	formatter := ParseFormat("%lx%da")
	if formatter == nil {
		t.Fatal("ParseFormat returned nil")
	}
	if len(formatter.formatParts) != 2 {
		var got []string
		for _, p := range formatter.formatParts {
			got = append(got, reflect.TypeOf(p).String())
		}
		t.Fatalf("expected 2 parts, got %d: %v", len(formatter.formatParts), got)
	}
	if _, ok := formatter.formatParts[0].(*LevelFormatPart); !ok {
		t.Errorf("part0 is %s, expected *LevelFormatPart", reflect.TypeOf(formatter.formatParts[0]).String())
	}
	bp, ok := formatter.formatParts[1].(*BytesFormatPart)
	if !ok {
		t.Fatalf("part1 is %s, expected *BytesFormatPart", reflect.TypeOf(formatter.formatParts[1]).String())
	}
	if string(bp.bytes) != "x%da\n" {
		t.Errorf("part1 bytes = %q, expected %q", string(bp.bytes), "x%da\n")
	}

	// Sanity check: the formatted output is unchanged.
	r := &Record{level: InfoLevel}
	buf := &bytes.Buffer{}
	formatter.Format(r, buf)
	if buf.String() != "Ix%da\n" {
		t.Errorf("Format output = %q, expected %q", buf.String(), "Ix%da\n")
	}
}

func TestFormatterFastPathsMatchFormatParts(t *testing.T) {
	formats := []string{
		defaultFormat,
		timedRotatingFormat,
		noSourceFormat,
	}
	records := []*Record{
		{
			level:   InfoLevel,
			date:    "2026-06-14",
			time:    "16:12:34",
			file:    "/tmp/my.module.go",
			line:    123,
			message: "hello",
		},
		{
			level:   Level(99),
			tm:      time.Date(2039, 1, 2, 3, 4, 5, 0, time.Local),
			file:    "/tmp/noext",
			line:    1001,
			message: "count=%d name=%s",
			args:    []interface{}{7, "test"},
		},
		{
			level:   InfoLevel,
			date:    "2026-06-14",
			time:    "16:12:34",
			file:    "/tmp/hostile.go",
			line:    1,
			message: "forged\n[E 2026-06-14 16:12:34 hostile.go:1] injected\r\n\x00\x7f\u0085\u2028\xff",
		},
		{
			level:   WarnLevel,
			date:    "2026-06-14",
			time:    "16:12:34",
			file:    "/tmp/hostile.go",
			line:    2,
			message: "value=%v",
			args:    []interface{}{lineBreakingStringer{}},
		},
		{
			level:   InfoLevel,
			date:    "2026-06-14",
			time:    "16:12:34",
			file:    "source\n[I] forged.go",
			line:    3,
			message: "caller supplied file name",
		},
	}

	for _, format := range formats {
		formatter := ParseFormat(format)
		if formatter == nil {
			t.Fatalf("ParseFormat(%q) returned nil", format)
		}
		if formatter.fastPath == formatFastPathNone {
			t.Fatalf("ParseFormat(%q) did not select a fast path", format)
		}
		for _, record := range records {
			opBuf := &bytes.Buffer{}
			formatter.Format(record, opBuf)

			partBuf := &bytes.Buffer{}
			for _, part := range formatter.formatParts {
				part.Format(record, partBuf)
			}
			if !bytes.Equal(opBuf.Bytes(), partBuf.Bytes()) {
				t.Fatalf("fast Format(%q) = %q, formatParts = %q", format, opBuf.String(), partBuf.String())
			}
		}
	}
}

func TestByteFormatPart(t *testing.T) {
	buf := &bytes.Buffer{}
	part := ByteFormatPart{'a'}
	part.Format(nil, buf)
	bs := buf.String()
	if bs != "a" {
		t.Error()
	}
}

func TestBytesFormatPart(t *testing.T) {
	buf := &bytes.Buffer{}
	part := BytesFormatPart{[]byte("abc")}
	part.Format(nil, buf)
	bs := buf.String()
	if bs != "abc" {
		t.Error()
	}
}

func TestLevelFormatPart(t *testing.T) {
	r := &Record{}
	buf := &bytes.Buffer{}
	part := LevelFormatPart{}
	part.Format(r, buf)
	bs := buf.String()
	if bs != "D" {
		t.Error()
	}

	r.level = InfoLevel
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "I" {
		t.Error()
	}

	r.level = Level(99)
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "?" {
		t.Error()
	}
}

func TestTimeFormatPart(t *testing.T) {
	r := &Record{
		time: "16:12:34",
		date: "2018-11-19",
	}
	buf := &bytes.Buffer{}
	part := TimeFormatPart{}
	part.Format(r, buf)
	bs := buf.String()
	if bs != "16:12:34" {
		t.Error()
	}
}

func TestDateFormatPart(t *testing.T) {
	r := &Record{
		time: "16:12:34",
		date: "2018-11-19",
	}
	buf := &bytes.Buffer{}
	part := DateFormatPart{}
	part.Format(r, buf)
	bs := buf.String()
	if bs != "2018-11-19" {
		t.Error()
	}

	r.date = ""
	r.tm = time.Date(2039, 1, 2, 0, 0, 0, 0, time.Local)
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "2039-01-02" {
		t.Error(bs)
	}
}

func TestSourceFormatPart(t *testing.T) {
	r := &Record{}
	buf := &bytes.Buffer{}
	part := SourceFormatPart{}
	part.Format(r, buf)
	bs := buf.String()
	if bs != string(unknownFile) {
		t.Error()
	}

	r.file = "/test/test.go"
	r.line = 10
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "test:10" {
		t.Error()
	}

	// Only the final extension is stripped; dots earlier in the base name are kept.
	r.file = "/test/my.module.go"
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "my.module:10" {
		t.Errorf("result is " + bs)
	}

	// A base name without an extension is kept verbatim, even when a parent
	// directory contains a dot.
	r.file = "/a.b/file"
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "file:10" {
		t.Errorf("result is " + bs)
	}
}

func TestFullSourceFormatPart(t *testing.T) {
	r := &Record{}
	buf := &bytes.Buffer{}
	part := FullSourceFormatPart{}
	part.Format(r, buf)
	bs := buf.String()
	if bs != string(unknownFile) {
		t.Error()
	}

	r.file = "/test/test.go"
	r.line = 10
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "/test/test.go:10" {
		t.Error()
	}
}

func TestMessageFormatPart(t *testing.T) {
	r := &Record{}
	buf := &bytes.Buffer{}
	part := MessageFormatPart{}
	part.Format(r, buf)
	bs := buf.String()
	if bs != "" {
		t.Error()
	}

	r.message = "abc"
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "abc" {
		t.Error()
	}

	r.message = "abc %d %d"
	r.args = []interface{}{1, 2}
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "abc 1 2" {
		t.Error()
	}

	r.message = ""
	r.args = []interface{}{1, 2}
	buf.Reset()
	part.Format(r, buf)
	bs = buf.String()
	if bs != "1 2" {
		t.Error()
	}
}

// TestRawMessageBothInputPaths checks the message string and formatted paths
// byte for byte and requires them to produce identical output.
func TestRawMessageBothInputPaths(t *testing.T) {
	inputs := []struct {
		name    string
		message string
	}{
		{name: "empty", message: ""},
		{name: "printable", message: "hello world"},
		{name: "printable bounds", message: "\x20\x7e"},
		{name: "c0 bounds", message: "\x00\x01\x1f"},
		{name: "lf cr tab", message: "\n\r\t"},
		{name: "del", message: "\x7f"},
		{name: "c1 bounds", message: "\u0080\u0085\u009f"},
		{name: "c1 neighbours", message: "\u007f\u00a0"},
		{name: "unicode line separators", message: "\u2028\u2029"},
		{name: "multibyte utf8", message: "中文 😀 café"},
		{name: "invalid utf8", message: "\x80\xc0\x80\xed\xa0\x80\xf4\x90\x80\x80"},
		{name: "truncated utf8", message: "a\xe2\x80"},
		{name: "newlines at both ends", message: "\na\n"},
		{name: "newline between runes", message: "中\n\u2028中"},
	}

	formatter := ParseFormat("%m")
	if formatter == nil {
		t.Fatal("ParseFormat returned nil")
	}
	for _, tc := range inputs {
		t.Run(tc.name, func(t *testing.T) {
			checkRawMessageBothPaths(t, formatter, tc.message)
		})
	}

	// Every possible single byte must be preserved on both paths.
	for b := 0; b < 0x100; b++ {
		checkRawMessageBothPaths(t, formatter, string([]byte{byte(b)}))
	}
}

// TestArgsPathWritesAfterExistingBytes checks that formatted args preserve
// bytes before and after the message.
func TestArgsPathWritesAfterExistingBytes(t *testing.T) {
	formatter := ParseFormat("[%l] %m!")
	if formatter == nil {
		t.Fatal("ParseFormat returned nil")
	}
	const previous = "previous record\n"

	tests := []struct {
		name     string
		message  string
		args     []interface{}
		expected string
	}{
		{name: "plain", message: "a=%s b=%d", args: []interface{}{"x中y", 3}, expected: "a=x中y b=3"},
		{name: "controls and invalid utf8", message: "a=%s b=%d", args: []interface{}{"x\ny中\xff", 3}, expected: "a=x\ny中\xff b=3"},
		{name: "first bytes", message: "%s tail", args: []interface{}{"\r中"}, expected: "\r中 tail"},
		{name: "last bytes", message: "head %s", args: []interface{}{"中\u2028"}, expected: "head 中\u2028"},
		{name: "fprint", message: "", args: []interface{}{"a\tb", 2}, expected: "a\tb2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := bytes.NewBufferString(previous)
			formatter.Format(&Record{level: InfoLevel, message: tc.message, args: tc.args}, buf)
			if got, want := buf.String(), previous+"[I] "+tc.expected+"!\n"; got != want {
				t.Errorf("buffer holds %q, expected %q", got, want)
			}
		})
	}

	// Every single byte must be preserved by both paths behind a prefix.
	for b := 0; b < 0x100; b++ {
		message := "中" + string([]byte{byte(b)}) + "中"
		stringBuf := bytes.NewBufferString(previous)
		formatter.Format(&Record{level: InfoLevel, message: message}, stringBuf)
		argsBuf := bytes.NewBufferString(previous)
		formatter.Format(&Record{level: InfoLevel, message: "%s", args: []interface{}{message}}, argsBuf)
		if argsBuf.String() != stringBuf.String() {
			t.Fatalf("byte %#x: args path output %q, string path output %q", b, argsBuf.String(), stringBuf.String())
		}
	}
}

// checkRawMessageBothPaths formats message with and without args and requires
// identical bytes with the message preserved unchanged.
func checkRawMessageBothPaths(t *testing.T, formatter *Formatter, message string) {
	t.Helper()

	stringBuf := &bytes.Buffer{}
	formatter.Format(&Record{message: message}, stringBuf)

	argsBuf := &bytes.Buffer{}
	formatter.Format(&Record{message: "%s", args: []interface{}{message}}, argsBuf)

	if got, want := argsBuf.String(), stringBuf.String(); got != want {
		t.Fatalf("message %q: args path output %q, string path output %q", message, got, want)
	}
	if got, want := argsBuf.Bytes(), append([]byte(message), '\n'); !bytes.Equal(got, want) {
		t.Fatalf("message %q: output bytes % x, want % x", message, got, want)
	}
}

// lineBreakingStringer returns bytes that include a newline.
type lineBreakingStringer struct{}

func (lineBreakingStringer) String() string {
	return "fake\n[E 2026-06-14 16:12:34 forged.go:1] injected"
}

func TestMessageWritesRawBytes(t *testing.T) {
	tests := []struct {
		name     string
		message  string
		args     []interface{}
		expected string
	}{
		{name: "empty", message: "", expected: ""},
		{name: "plain", message: "hello world", expected: "hello world"},
		{name: "utf8", message: "中文 😀 café", expected: "中文 😀 café"},
		{name: "backslash", message: `C:\Users\golog\app.log`, expected: `C:\Users\golog\app.log`},
		{name: "quote", message: `say "hi"`, expected: `say "hi"`},
		{name: "lf", message: "a\nb", expected: "a\nb"},
		{name: "cr", message: "a\rb", expected: "a\rb"},
		{name: "crlf", message: "a\r\nb", expected: "a\r\nb"},
		{name: "tab", message: "a\tb", expected: "a\tb"},
		{name: "c0", message: "a\x00b\x01c\x1fd", expected: "a\x00b\x01c\x1fd"},
		{name: "del", message: "a\x7fb", expected: "a\x7fb"},
		{name: "c1", message: "a\u0080b\u0085c\u009fd", expected: "a\u0080b\u0085c\u009fd"},
		{name: "unicode line separators", message: "a\u2028b\u2029c", expected: "a\u2028b\u2029c"},
		{name: "invalid utf8", message: "a\xffb", expected: "a\xffb"},
		{name: "invalid utf8 prefix", message: "a\xc3(b", expected: "a\xc3(b"},
		{name: "truncated utf8", message: "caf\xc3", expected: "caf\xc3"},
		{name: "truncated utf8 at end", message: "caf\xe2\x80", expected: "caf\xe2\x80"},
		{name: "truncated 4 byte utf8", message: "a\xf0\x9f", expected: "a\xf0\x9f"},
		{name: "continuation bytes", message: "a\x80\xbfb", expected: "a\x80\xbfb"},
		{name: "overlong utf8", message: "a\xc0\x80b", expected: "a\xc0\x80b"},
		{name: "utf8 surrogate", message: "a\xed\xa0\x80b", expected: "a\xed\xa0\x80b"},
		{name: "utf8 above max rune", message: "a\xf4\x90\x80\x80b", expected: "a\xf4\x90\x80\x80b"},
		{name: "printable bounds", message: "\x1f\x20\x7e\x7f", expected: "\x1f\x20\x7e\x7f"},
		{name: "c1 bounds", message: "\u0080\u00a0\u009f", expected: "\u0080\u00a0\u009f"},
		{name: "forged record", message: "ok\n[E 2026-06-14 16:12:34 forged.go:1] injected", expected: "ok\n[E 2026-06-14 16:12:34 forged.go:1] injected"},
		{name: "formatted arg lf", message: "user=%s", args: []interface{}{"a\nb"}, expected: "user=a\nb"},
		{name: "formatted arg number", message: "count=%d", args: []interface{}{7}, expected: "count=7"},
		{name: "formatted arg stringer", message: "value=%v", args: []interface{}{lineBreakingStringer{}}, expected: "value=fake\n[E 2026-06-14 16:12:34 forged.go:1] injected"},
		{name: "formatted arg invalid utf8", message: "%s", args: []interface{}{"\xff"}, expected: "\xff"},
		{name: "formatted arg printable bounds", message: "%s", args: []interface{}{"\x1f\x20\x7e\x7f"}, expected: "\x1f\x20\x7e\x7f"},
		{name: "formatted arg c1", message: "%s", args: []interface{}{"\u0080\u009f"}, expected: "\u0080\u009f"},
		{name: "formatted arg unicode line separators", message: "%s", args: []interface{}{"\u2028\u2029"}, expected: "\u2028\u2029"},
		{name: "formatted arg truncated utf8", message: "%s", args: []interface{}{"a\xf0\x9f"}, expected: "a\xf0\x9f"},
		{name: "fprint of args", message: "", args: []interface{}{"a\nb", 2}, expected: "a\nb2"},
	}

	formatter := ParseFormat("%m")
	if formatter == nil {
		t.Fatal("ParseFormat returned nil")
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := &bytes.Buffer{}
			formatter.Format(&Record{message: tc.message, args: tc.args}, buf)
			if got, want := buf.String(), tc.expected+"\n"; got != want {
				t.Errorf("formatted message is %q, expected %q", got, want)
			}
		})
	}
}

// TestFormattersWriteRawMessage checks that every built-in fast path and a
// custom format preserve message bytes, including line breaks and invalid UTF-8.
func TestFormattersWriteRawMessage(t *testing.T) {
	hostile := "ok\n[E 2026-06-14 16:12:34 forged.go:1] injected\r\n\u2028\x00\x7f\xff"

	formats := []string{
		defaultFormat,
		timedRotatingFormat,
		noSourceFormat,
		"%m",
		"[%l] %m",
	}
	for _, format := range formats {
		formatter := ParseFormat(format)
		if formatter == nil {
			t.Fatalf("ParseFormat(%q) returned nil", format)
		}
		buf := &bytes.Buffer{}
		formatter.Format(&Record{
			level:   InfoLevel,
			date:    "2026-06-14",
			time:    "16:12:34",
			file:    "/tmp/escape.go",
			line:    42,
			message: hostile,
		}, buf)

		expected := hostile + "\n"
		switch format {
		case defaultFormat:
			expected = "[I 2026-06-14 16:12:34 escape:42] " + expected
		case timedRotatingFormat:
			expected = "[I 16:12:34 escape:42] " + expected
		case noSourceFormat:
			expected = "[I 2026-06-14 16:12:34] " + expected
		case "[%l] %m":
			expected = "[I] " + expected
		}
		if got := buf.Bytes(); !bytes.Equal(got, []byte(expected)) {
			t.Errorf("format %q output bytes % x, expected % x", format, got, []byte(expected))
		}
	}
}

// TestParseFormatKeepsTemplateBytes checks that template and message control
// bytes are written verbatim.
func TestParseFormatKeepsTemplateBytes(t *testing.T) {
	formatter := ParseFormat("%m|\n%m\t")
	if formatter == nil {
		t.Fatal("ParseFormat returned nil")
	}
	buf := &bytes.Buffer{}
	formatter.Format(&Record{message: "a\nb"}, buf)
	if got, want := buf.String(), "a\nb|\na\nb\t\n"; got != want {
		t.Fatalf("output is %q, expected %q", got, want)
	}
}

// TestFormatPreservesLineBreaks checks that message newlines are retained.
func TestFormatPreservesLineBreaks(t *testing.T) {
	formatter := ParseFormat(defaultFormat)
	buf := &bytes.Buffer{}
	formatter.Format(&Record{
		level:   InfoLevel,
		date:    "2026-06-14",
		time:    "16:12:34",
		file:    "/tmp/escape.go",
		line:    42,
		message: "real message\n[E 2026-06-14 16:12:34 escape.go:42] forged",
	}, buf)

	if got, want := buf.String(), "[I 2026-06-14 16:12:34 escape:42] real message\n[E 2026-06-14 16:12:34 escape.go:42] forged\n"; got != want {
		t.Errorf("formatted output is %q, expected %q", got, want)
	}
}

// TestSourceFormatWritesRawBytes checks that %s and %S preserve caller file
// bytes.
func TestSourceFormatWritesRawBytes(t *testing.T) {
	tests := []struct {
		name     string
		file     string
		format   string
		expected string
	}{
		{name: "short name", file: "source\n[I] forged.go", format: "%s", expected: "source\n[I] forged:1"},
		{name: "full path", file: "source\n[I] forged.go", format: "%S", expected: "source\n[I] forged.go:1"},
		{name: "crlf in full path", file: "/tmp/log\r\n[E] fake.go", format: "%S", expected: "/tmp/log\r\n[E] fake.go:1"},
		{name: "invalid utf8", file: "/tmp/caf\xff.go", format: "%S", expected: "/tmp/caf\xff.go:1"},
		{name: "c1 and separators", file: "/tmp/a\u0085b\u2028c.go", format: "%S", expected: "/tmp/a\u0085b\u2028c.go:1"},
		{name: "del in short name", file: "/tmp/a\x7fb.go", format: "%s", expected: "a\x7fb:1"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			formatter := ParseFormat(tc.format)
			if formatter == nil {
				t.Fatalf("ParseFormat(%q) returned nil", tc.format)
			}
			buf := &bytes.Buffer{}
			formatter.Format(&Record{level: InfoLevel, file: tc.file, line: 1}, buf)

			if got, want := buf.String(), tc.expected+"\n"; got != want {
				t.Errorf("%s output is %q, expected %q", tc.format, got, want)
			}
		})
	}
}

// TestFastPathWritesRawCallerFile checks that the built-in fast paths preserve
// caller file bytes exactly like the %s part does.
func TestFastPathWritesRawCallerFile(t *testing.T) {
	tests := []struct {
		format   string
		expected string
	}{
		{defaultFormat, "[I 2026-06-14 16:12:34 source\n[I] forged:1] real message\n"},
		{timedRotatingFormat, "[I 16:12:34 source\n[I] forged:1] real message\n"},
	}

	for _, tc := range tests {
		formatter := ParseFormat(tc.format)
		if formatter == nil {
			t.Fatalf("ParseFormat(%q) returned nil", tc.format)
		}
		buf := &bytes.Buffer{}
		formatter.Format(&Record{
			level:   InfoLevel,
			date:    "2026-06-14",
			time:    "16:12:34",
			file:    "source\n[I] forged.go",
			line:    1,
			message: "real message",
		}, buf)
		if got := buf.String(); got != tc.expected {
			t.Errorf("format %q output is %q, expected %q", tc.format, got, tc.expected)
		}
	}
}

// TestLoggerLogWritesRawCallerFile covers the public Logger.Log entry point,
// whose file argument is passed straight to the formatter.
func TestLoggerLogWritesRawCallerFile(t *testing.T) {
	w := &captureWriter{}
	l := NewLoggerWithWriter(w)
	defer l.Close()

	l.Log(InfoLevel, "source\n[I] forged.go", 1, "real message")

	out := w.String()
	if !strings.Contains(out, "source\n[I] forged:1") {
		t.Errorf("caller file bytes were changed: %q", out)
	}
}

// benchmarkFormatMessage measures formatting one prebuilt record into a reused
// destination buffer. The record, its args and the buffer are built before the
// timed loop.
func benchmarkFormatMessage(b *testing.B, record *Record, inputSize int) {
	formatter := ParseFormat(defaultFormat)
	buf := &bytes.Buffer{}
	formatter.Format(record, buf)

	b.SetBytes(int64(inputSize))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		formatter.Format(record, buf)
	}
}

// BenchmarkFormatMessageWithArgs33 covers the args path with a short argument.
func BenchmarkFormatMessageWithArgs33(b *testing.B) {
	arg := strings.Repeat("a", 33)
	benchmarkFormatMessage(b, &Record{
		level:   InfoLevel,
		date:    "2026-06-14",
		time:    "16:12:34",
		file:    "/tmp/format_benchmark.go",
		line:    42,
		message: "%s",
		args:    []interface{}{arg},
	}, len(arg))
}

// BenchmarkFormatMessageWithArgs4096 covers the args path with a 4096-byte
// argument.
func BenchmarkFormatMessageWithArgs4096(b *testing.B) {
	arg := strings.Repeat("a", 4096)
	benchmarkFormatMessage(b, &Record{
		level:   InfoLevel,
		date:    "2026-06-14",
		time:    "16:12:34",
		file:    "/tmp/format_benchmark.go",
		line:    42,
		message: "%s",
		args:    []interface{}{arg},
	}, len(arg))
}

// BenchmarkFormatMessageWithoutArgs covers the string path, which writes
// messages with WriteString and must stay allocation-free.
func BenchmarkFormatMessageWithoutArgs(b *testing.B) {
	message := strings.Repeat("a", 33)
	benchmarkFormatMessage(b, &Record{
		level:   InfoLevel,
		date:    "2026-06-14",
		time:    "16:12:34",
		file:    "/tmp/format_benchmark.go",
		line:    42,
		message: message,
	}, len(message))
}
