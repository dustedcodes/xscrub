// Package out writes user-facing command-line text. A Writer remembers the
// first write error (for example a closed pipe), skips everything after it,
// and reports it from Err, so callers check once instead of after every line.
package out

import (
	"fmt"
	"io"
)

// Writer wraps an io.Writer with a sticky error.
type Writer struct {
	w   io.Writer
	err error
}

// New returns a Writer that writes to w.
func New(w io.Writer) *Writer { return &Writer{w: w} }

// Write implements io.Writer, so a Writer can sit under a text/tabwriter.
func (w *Writer) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.w.Write(p)
	w.err = err
	return n, err
}

// Printf writes formatted text.
func (w *Writer) Printf(format string, a ...any) {
	if w.err == nil {
		_, w.err = fmt.Fprintf(w.w, format, a...)
	}
}

// Println writes its operands followed by a newline.
func (w *Writer) Println(a ...any) {
	if w.err == nil {
		_, w.err = fmt.Fprintln(w.w, a...)
	}
}

// Print writes its operands.
func (w *Writer) Print(a ...any) {
	if w.err == nil {
		_, w.err = fmt.Fprint(w.w, a...)
	}
}

// Err returns the first write error, or nil.
func (w *Writer) Err() error { return w.err }
