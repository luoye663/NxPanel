package sse

import (
	"bytes"
)

type LogWriter struct {
	stream *Stream
	prefix string
	buf    bytes.Buffer
}

func NewLogWriter(stream *Stream, prefix string) *LogWriter {
	return &LogWriter{
		stream: stream,
		prefix: prefix,
	}
}

const maxSSELogLineBytes = 64 * 1024

func (w *LogWriter) Write(p []byte) (n int, err error) {
	n = len(p)
	w.buf.Write(p)

	for {
		data := w.buf.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			if len(data) >= maxSSELogLineBytes {
				w.publishLine(data[:maxSSELogLineBytes])
				w.buf.Next(maxSSELogLineBytes)
				continue
			}
			break
		}
		line := data[:idx]
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		w.publishLine(line)
		w.buf.Next(idx + 1)
	}

	return n, nil
}

func (w *LogWriter) publishLine(line []byte) {
	if len(line) == 0 {
		return
	}
	w.stream.PublishData(w.prefix + string(line))
}

func (w *LogWriter) Flush() {
	if w.buf.Len() > 0 {
		line := bytes.TrimRight(w.buf.Bytes(), "\r\n")
		if len(line) > 0 {
			w.stream.PublishData(w.prefix + string(line))
		}
		w.buf.Reset()
	}
}
