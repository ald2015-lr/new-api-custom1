package service

import (
	"bufio"
	"bytes"
	"cmp"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

const (
	// requestDetailLimit is how much of the text of each side is kept.
	requestDetailLimit = 8 << 20
	// omittedBase64Length is how many characters of base64 text in a row are an
	// image, audio or a file, and not text.
	omittedBase64Length = 1024
	// wrappedBase64Line is how many characters of base64 text a line needs to go on
	// in the next one. Encoders break lines after 64 or 76; a list of words must
	// not look like one text.
	wrappedBase64Line = 60
)

const (
	base64Lower = 1 << iota
	base64Upper
	base64Digit
	base64Sign
	base64Mixed = base64Lower | base64Upper | base64Digit
)

// base64Classes has a class for each character of the two base64 alphabets.
var base64Classes = func() (classes [256]uint8) {
	for char := 'a'; char <= 'z'; char++ {
		classes[char], classes[char-'a'+'A'] = base64Lower, base64Upper
	}
	for char := '0'; char <= '9'; char++ {
		classes[char] = base64Digit
	}
	for _, char := range "+/-_" {
		classes[char] = base64Sign
	}
	return classes
}()

// requestDetailMemory is how much text the recorders of all requests hold until it
// is saved. At requestDetailMemoryLimit they keep no more, as if their own limits
// were reached: many long requests at once must not use up the memory of the
// server. Only tests change the limit.
var (
	requestDetailMemory      atomic.Int64
	requestDetailMemoryLimit int64 = 128 << 20
)

// mediaFreeText keeps the first limit bytes of the text written to it, however it
// is divided, with a note in place of each long run of base64 text. The runs may
// have the escapes of JSON in them, such as \/, and line breaks after full lines
// (wrappedBase64Line), as those of MIME have. Without lower and upper case
// letters and digits a run stays: it is a line of dashes or a number in
// hexadecimal, but no image.
type mediaFreeText struct {
	limit     int
	held      *atomic.Int64 // counts what is kept, as requestDetailMemory does
	text      []byte
	truncated bool

	run      []byte // the base64 text at the end that may still become long, as it came
	escape   []byte // the escape at the end that is not complete
	length   int64  // how many characters run or the omitted text has, without line breaks
	line     int64  // those since the last line break
	broken   bool   // it ends with the \r that a \n may follow
	classes  uint8  // those in run
	omitting bool
}

func (t *mediaFreeText) Write(data []byte) (int, error) {
	for rest := data; len(rest) > 0 && !t.truncated; {
		if len(t.escape) > 0 {
			t.escape = append(t.escape, rest[0])
			rest = rest[1:]
			t.endEscape()
			continue
		}
		most := len(rest)
		if !t.omitting {
			most = min(most, omittedBase64Length-int(t.length))
		}
		n, classes := 0, uint8(0)
		for n < most && base64Classes[rest[n]] != 0 {
			classes |= base64Classes[rest[n]]
			n++
		}
		switch {
		case n > 0:
			t.addBase64(rest[:n], n, classes)
		case rest[0] == '\\':
			t.escape = append(t.escape, rest[0])
			n = 1
		case rest[0] == '=' && t.omitting:
			t.line, n = 0, 1
		case t.breakLine(rest[0], rest[:1]):
			n = 1
		default:
			t.endRun()
			for n = 1; n < len(rest) && base64Classes[rest[n]] == 0 && rest[n] != '\\'; n++ {
			}
			t.keep(rest[:n])
		}
		rest = rest[n:]
	}
	return len(data), nil
}

// breakLine adds a character, which came as raw, to the run and reports whether
// it could: it is a line break after a full line of base64 text.
func (t *mediaFreeText) breakLine(char byte, raw []byte) bool {
	full := t.line >= wrappedBase64Line
	if !(char == '\r' && full || char == '\n' && (full || t.broken)) {
		return false
	}
	t.line, t.broken = 0, char == '\r'
	if !t.omitting {
		t.run = append(t.run, raw...)
	}
	return true
}

// addBase64 adds length characters of base64 text, which came as raw.
func (t *mediaFreeText) addBase64(raw []byte, length int, classes uint8) {
	t.length += int64(length)
	t.line, t.broken = t.line+int64(length), false
	if t.omitting {
		return
	}
	t.run = append(t.run, raw...)
	t.classes |= classes
	if t.length < omittedBase64Length {
		return
	}
	if t.classes&base64Mixed == base64Mixed {
		t.run, t.omitting = t.run[:0], true
		return
	}
	t.endRun()
}

// endEscape goes on once the escape is complete. One that stands for a character
// of base64 text, or for a line break in it, belongs to the run.
func (t *mediaFreeText) endEscape() {
	unicode := t.escape[1] == 'u'
	if unicode && len(t.escape) < len(`\u002F`) {
		return
	}
	var char byte
	if unicode {
		if code, err := strconv.ParseUint(string(t.escape[2:]), 16, 8); err == nil {
			char = byte(code)
		}
	} else {
		switch t.escape[1] {
		case '/':
			char = '/'
		case 'n':
			char = '\n'
		case 'r':
			char = '\r'
		}
	}
	if class := base64Classes[char]; class != 0 {
		t.addBase64(t.escape, 1, class)
	} else if char == '=' && t.omitting {
		t.line = 0
	} else if !t.breakLine(char, t.escape) {
		t.endRun()
		t.keep(t.escape)
	}
	t.escape = t.escape[:0]
}

func (t *mediaFreeText) endRun() {
	if t.omitting {
		t.keep([]byte("[" + sizeText(t.length*3/4) + " omitted]"))
	} else {
		t.keep(t.run)
	}
	t.run, t.length, t.line, t.broken, t.classes, t.omitting = t.run[:0], 0, 0, false, 0, false
}

func (t *mediaFreeText) keep(data []byte) {
	if t.truncated {
		return
	}
	if room := t.limit - len(t.text); len(data) > room {
		for room > 0 && !utf8.RuneStart(data[room]) {
			room--
		}
		data, t.truncated = data[:room], true
	}
	size := int64(len(data))
	if requestDetailMemory.Add(size) > requestDetailMemoryLimit {
		requestDetailMemory.Add(-size)
		t.truncated = true
		return
	}
	t.held.Add(size)
	t.text = append(t.text, data...)
}

// finish returns the text when nothing more comes.
func (t *mediaFreeText) finish() requestDetailText {
	t.endRun()
	t.keep(t.escape)
	return requestDetailText{text: t.text, truncated: t.truncated}
}

func sizeText(bytes int64) string {
	switch {
	case bytes < 1<<10:
		return fmt.Sprintf("%d B", bytes)
	case bytes < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(bytes)/(1<<10))
	default:
		return fmt.Sprintf("%.1f MB", float64(bytes)/(1<<20))
	}
}

// binaryNote stands for a body that is no text.
func binaryNote(mediaType string, size int64) []byte {
	return fmt.Appendf(nil, "[%s, %s]", cmp.Or(mediaType, "application/octet-stream"), sizeText(size))
}

// mediaTypeOf returns a Content-Type without its parameters.
func mediaTypeOf(contentType string) string {
	mediaType, _, _ := strings.Cut(contentType, ";")
	return strings.ToLower(strings.TrimSpace(mediaType))
}

// isText reports whether a body is text, from its type or else from how it
// begins: clients send JSON with any type.
func isText(mediaType string, start []byte) bool {
	switch {
	case strings.HasPrefix(mediaType, "text/"), strings.HasSuffix(mediaType, "json"), strings.HasSuffix(mediaType, "xml"):
		return true
	case strings.HasPrefix(mediaType, "image/"), strings.HasPrefix(mediaType, "audio/"), strings.HasPrefix(mediaType, "video/"):
		return false
	}
	return strings.HasPrefix(http.DetectContentType(start), "text/")
}

// readRequestDetailBody returns the text to save of a request body.
func readRequestDetailBody(contentType string, body io.Reader, size int64, held *atomic.Int64) requestDetailText {
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if mediaType == "multipart/form-data" && params["boundary"] != "" {
		return readRequestDetailForm(multipart.NewReader(body, params["boundary"]), held)
	}
	reader := bufio.NewReader(body)
	start, _ := reader.Peek(512)
	if len(start) > 0 && !isText(mediaTypeOf(contentType), start) {
		return requestDetailText{text: binaryNote(mediaTypeOf(contentType), size)}
	}
	text := mediaFreeText{limit: requestDetailLimit, held: held}
	_, _ = io.Copy(&text, reader)
	return text.finish()
}

// readRequestDetailForm returns the fields of a multipart form as a JSON object,
// in their order. A note stands for a file. A field that comes more than once has
// a list of its values. A form that breaks off ends with its last whole field.
func readRequestDetailForm(form *multipart.Reader, held *atomic.Int64) requestDetailText {
	var names []string
	values := map[string][]string{}
	truncated := false
	for room := requestDetailLimit; ; {
		part, err := form.NextPart()
		if err != nil {
			break
		}
		name := part.FormName()
		if room -= len(name); room <= 0 {
			truncated = true
			break
		}
		var value string
		if part.FileName() != "" {
			size, _ := io.Copy(io.Discard, part)
			value = fmt.Sprintf("[file %s, %s, %s]", part.FileName(), cmp.Or(mediaTypeOf(part.Header.Get("Content-Type")), "application/octet-stream"), sizeText(size))
		} else {
			field := mediaFreeText{limit: room, held: held}
			_, _ = io.Copy(&field, part)
			read := field.finish()
			value, truncated = string(read.text), truncated || read.truncated
		}
		if _, known := values[name]; !known {
			names = append(names, name)
		}
		values[name] = append(values[name], value)
		room -= len(value)
	}
	var object bytes.Buffer
	object.WriteByte('{')
	for i, name := range names {
		if i > 0 {
			object.WriteByte(',')
		}
		var value any = values[name]
		if len(values[name]) == 1 {
			value = values[name][0]
		}
		key, _ := common.Marshal(name)
		encoded, _ := common.Marshal(value)
		object.Write(key)
		object.WriteByte(':')
		object.Write(encoded)
	}
	object.WriteByte('}')
	return requestDetailText{text: object.Bytes(), truncated: truncated}
}
