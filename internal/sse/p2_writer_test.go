package sse

import (
	"bytes"
	"strings"
	"testing"
)

func TestLogWriterChunkedAndBoundedLine(t *testing.T) {
	hub := NewHub()
	stream := hub.CreateStream("test_log_writer")
	defer hub.CloseStream("test_log_writer")

	ch, unsub := stream.Subscribe()
	defer unsub()

	w := NewLogWriter(stream, "[build] ")
	// Chunked writes without newline should buffer until '\n' arrives.
	for _, chunk := range []string{"hel", "lo ", "world\r\n", "tail-no-nl"} {
		if _, err := w.Write([]byte(chunk)); err != nil {
			t.Fatalf("Write failed: %v", err)
		}
	}
	w.Flush()

	var got []string
	for len(got) < 2 {
		ev := <-ch
		got = append(got, ev.Data)
	}
	if got[0] != "[build] hello world" || got[1] != "[build] tail-no-nl" {
		t.Fatalf("unexpected events: %#v", got)
	}

	// Oversized line without newline must flush at maxSSELogLineBytes instead of growing unbounded.
	big := bytes.Repeat([]byte("a"), maxSSELogLineBytes+10)
	if _, err := w.Write(big); err != nil {
		t.Fatalf("Write oversized failed: %v", err)
	}
	ev := <-ch
	if !strings.HasPrefix(ev.Data, "[build] ") || len(ev.Data) != len("[build] ")+maxSSELogLineBytes {
		t.Fatalf("unexpected oversized flushed event length: %d", len(ev.Data))
	}
	w.Flush()
	ev2 := <-ch
	if ev2.Data != "[build] aaaaaaaaaa" {
		t.Fatalf("unexpected remainder event: %q", ev2.Data)
	}
}
