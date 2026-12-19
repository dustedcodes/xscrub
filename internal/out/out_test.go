package out

import (
	"bytes"
	"errors"
	"testing"
)

func TestWriter(t *testing.T) {
	var buf bytes.Buffer
	w := New(&buf)
	if n, err := w.Write([]byte("0:")); err != nil || n != 2 {
		t.Fatalf("Write = %d, %v", n, err)
	}
	w.Printf("%d-%s", 1, "a")
	w.Print(" b")
	w.Println(" c")
	if got := buf.String(); got != "0:1-a b c\n" || w.Err() != nil {
		t.Errorf("got %q, err %v", got, w.Err())
	}
}

type failAfter struct {
	n     int
	calls int
}

var errBroken = errors.New("broken pipe")

func (f *failAfter) Write(p []byte) (int, error) {
	f.calls++
	if f.calls > f.n {
		return 0, errBroken
	}
	return len(p), nil
}

func TestWriterKeepsFirstError(t *testing.T) {
	f := &failAfter{n: 1}
	w := New(f)
	w.Println("ok")
	w.Println("fails")
	w.Println("skipped")
	if _, err := w.Write([]byte("skipped")); !errors.Is(err, errBroken) {
		t.Errorf("Write after failure: err = %v", err)
	}
	if !errors.Is(w.Err(), errBroken) || f.calls != 2 {
		t.Errorf("err = %v after %d calls, want broken pipe after 2", w.Err(), f.calls)
	}
}
