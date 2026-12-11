package httputil

import (
	"io"
	"net/http"
	"time"
)

// IdleReader extends the connection's read deadline before every read of
// body, so an upload is cut off only after idle without progress rather
// than by the server's whole-request ReadTimeout. (net/http resets read
// deadlines for the next request on the connection itself.)
func IdleReader(w http.ResponseWriter, body io.Reader, idle time.Duration) io.Reader {
	rc := http.NewResponseController(w)
	return readerFunc(func(p []byte) (int, error) {
		_ = rc.SetReadDeadline(time.Now().Add(idle)) // unsupported writers (tests) just don't time out
		return body.Read(p)
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// IdleWriter extends the connection's write deadline before every write,
// so a download is cut off after idle without progress. Call done when
// the response is finished: it clears the deadline, which would otherwise
// carry over to the next request on a kept-alive connection.
func IdleWriter(w http.ResponseWriter, idle time.Duration) (_ http.ResponseWriter, done func()) {
	rc := http.NewResponseController(w)
	return &idleWriter{ResponseWriter: w, rc: rc, idle: idle}, func() { _ = rc.SetWriteDeadline(time.Time{}) }
}

type idleWriter struct {
	http.ResponseWriter
	rc   *http.ResponseController
	idle time.Duration
}

func (w *idleWriter) Write(p []byte) (int, error) {
	_ = w.rc.SetWriteDeadline(time.Now().Add(w.idle))
	return w.ResponseWriter.Write(p)
}

func (w *idleWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
