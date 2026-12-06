package middleware

import (
	"bytes"
	"context"
	"net/http"
	"time"
)

// Timeout is a middleware that cancels ctx after a given timeout and return
// a 504 Gateway Timeout error to the client. The handler response is buffered
// until the handler returns. If the deadline has expired, the buffered status
// and body are discarded and Timeout sends one 504 response; otherwise the
// complete response is committed unchanged.
//
// It's required that you select the ctx.Done() channel to check for the signal
// if the context has reached its deadline and stop long-running work. Timeout
// cannot interrupt a handler that ignores the context.
//
// ie. a route/handler may look like:
//
//	r.Get("/long", func(w http.ResponseWriter, r *http.Request) {
//		ctx := r.Context()
//		processTime := time.Duration(rand.Intn(4)+1) * time.Second
//
//		select {
//		case <-ctx.Done():
//			return
//
//		case <-time.After(processTime):
//			// The above channel simulates some hard work.
//		}
//
//		w.Write([]byte("done"))
//	})
func Timeout(timeout time.Duration) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer func() {
				cancel()
			}()

			r = r.WithContext(ctx)

			responseWriter := NewWrapResponseWriter(w, r.ProtoMajor)
			var responseBody bytes.Buffer
			responseWriter.Tee(&responseBody)
			responseWriter.Discard()

			next.ServeHTTP(responseWriter, r)

			timedOut := ctx.Err() == context.DeadlineExceeded
			if !timedOut {
				if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
					timedOut = true
				}
			}
			if timedOut {
				writeGatewayTimeoutResponse(w)
				return
			}

			status := responseWriter.Status()
			if status == 0 {
				status = http.StatusOK
			}

			w.WriteHeader(status)
			if responseBody.Len() > 0 {
				_, _ = w.Write(responseBody.Bytes())
			}
		}
		return http.HandlerFunc(fn)
	}
}

func writeGatewayTimeoutResponse(w http.ResponseWriter) {
	headers := w.Header()
	headers.Del("Content-Encoding")
	headers.Del("Content-Length")
	headers.Del("Transfer-Encoding")

	http.Error(w, http.StatusText(http.StatusGatewayTimeout), http.StatusGatewayTimeout)
}
