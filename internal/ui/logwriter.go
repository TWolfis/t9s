package ui

import "unicode/utf8"

// logWriter removes terminal control sequences from guest output, which arrives in arbitrary chunks.
//
// A guest controls its serial output, so none of it may reach the terminal as a control sequence.
type logWriter struct {
	emit  func(string)
	state logState
	rest  []byte // an incomplete UTF-8 character
}

type logState int

const (
	logText    logState = iota
	logEscape           // after ESC
	logCSI              // ESC [ ... final byte
	logString           // OSC, DCS and similar, until BEL or ESC \
	logCharset          // ESC ( and similar take one more byte
)

func (w *logWriter) Write(b []byte) (int, error) {
	data := append(w.rest, b...)
	w.rest = nil

	out := make([]rune, 0, len(data))

	for len(data) > 0 {
		if !utf8.FullRune(data) {
			w.rest = append([]byte(nil), data...)

			break
		}

		r, size := utf8.DecodeRune(data)
		data = data[size:]

		if w.keep(r) {
			out = append(out, r)
		}
	}

	if len(out) > 0 {
		w.emit(string(out))
	}

	return len(b), nil
}

func (w *logWriter) keep(r rune) bool {
	// ESC starts a new sequence in any state, and also begins the ESC \ that ends a string.
	if r == 0x1b {
		w.state = logEscape

		return false
	}

	switch w.state {
	case logEscape:
		switch r {
		case '[':
			w.state = logCSI
		case ']', 'P', 'X', '^', '_':
			w.state = logString
		case '(', ')', '*', '+', '#', '%', ' ':
			w.state = logCharset
		default:
			w.state = logText
		}

		return false
	case logCSI:
		if r >= 0x40 && r <= 0x7e {
			w.state = logText
		}

		return false
	case logString:
		// A newline ends a string that was cut off, so that it cannot swallow the rest of the log.
		if r == 0x07 || r == '\n' {
			w.state = logText
		}

		return r == '\n'
	case logCharset:
		w.state = logText

		return false
	case logText:
	}

	return r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f))
}
