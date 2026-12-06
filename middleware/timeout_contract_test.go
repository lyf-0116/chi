package middleware_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

type timeoutCountingRecorder struct {
	*httptest.ResponseRecorder
	writeHeaderCalls int
}

func (r *timeoutCountingRecorder) WriteHeader(code int) {
	r.writeHeaderCalls++
	r.ResponseRecorder.WriteHeader(code)
}

type timeoutFancyRecorder struct {
	*httptest.ResponseRecorder
}

func (r *timeoutFancyRecorder) ReadFrom(reader io.Reader) (int64, error) {
	return io.Copy(r.ResponseRecorder.Body, reader)
}

func (r *timeoutFancyRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("timeout contract test recorder does not hijack")
}

type timeoutHiddenReader struct {
	io.Reader
}

func timeoutTestRequest() *http.Request {
	return httptest.NewRequest(http.MethodGet, "/", http.NoBody)
}

func readTimeoutTestBody(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatalf("close response body: %v", err)
	}
	return string(body)
}

func TestTimeoutCommitsCompleteResponseBeforeDeadline(t *testing.T) {
	const wantBody = "<html><body>complete page</body></html>"
	recorder := httptest.NewRecorder()
	handler := middleware.Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Timeout-Test", "committed")
		w.WriteHeader(http.StatusCreated)
		if _, err := io.WriteString(w, wantBody[:len(wantBody)/2]); err != nil {
			t.Fatalf("write first half: %v", err)
		}
		if _, err := io.WriteString(w, wantBody[len(wantBody)/2:]); err != nil {
			t.Fatalf("write second half: %v", err)
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}))

	handler.ServeHTTP(recorder, timeoutTestRequest())

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusCreated)
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want %q", got, "text/html; charset=utf-8")
	}
	if got := recorder.Header().Get("X-Timeout-Test"); got != "committed" {
		t.Fatalf("X-Timeout-Test = %q, want %q", got, "committed")
	}
	if got := recorder.Body.String(); got != wantBody {
		t.Fatalf("body = %q, want %q", got, wantBody)
	}
}

func TestTimeoutCommitsEmptyResponse(t *testing.T) {
	for _, tc := range []struct {
		name        string
		writeHeader bool
		wantStatus  int
	}{
		{name: "implicit success", wantStatus: http.StatusOK},
		{name: "explicit no content", writeHeader: true, wantStatus: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler := middleware.Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.writeHeader {
					w.WriteHeader(http.StatusNoContent)
				}
			}))

			handler.ServeHTTP(recorder, timeoutTestRequest())

			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, tc.wantStatus)
			}
			if recorder.Body.Len() != 0 {
				t.Fatalf("body = %q, want empty", recorder.Body.String())
			}
		})
	}
}

func TestTimeoutDeadlineDiscardsPartialResponse(t *testing.T) {
	recorder := &timeoutCountingRecorder{ResponseRecorder: httptest.NewRecorder()}
	wantBody := http.StatusText(http.StatusGatewayTimeout) + "\n"
	handler := middleware.Timeout(10 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		if err := r.Context().Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("context error = %v, want %v", err, context.DeadlineExceeded)
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<html>partial page</html>")
	}))

	handler.ServeHTTP(recorder, timeoutTestRequest())

	if recorder.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusGatewayTimeout)
	}
	if recorder.writeHeaderCalls != 1 {
		t.Fatalf("WriteHeader calls on original writer = %d, want 1", recorder.writeHeaderCalls)
	}
	if got := recorder.Body.String(); got != wantBody {
		t.Fatalf("body = %q, want %q", got, wantBody)
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/plain; charset=utf-8", got)
	}
	if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := recorder.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want empty", got)
	}
	if got := recorder.Header().Get("Content-Length"); got != "" {
		t.Fatalf("Content-Length = %q, want stale handler length removed", got)
	}
	if strings.Contains(recorder.Body.String(), "partial") {
		t.Fatalf("timeout body contains discarded partial content: %q", recorder.Body.String())
	}
}

func TestTimeoutDiscardsResponseFromContextIgnoringHandler(t *testing.T) {
	recorder := &timeoutCountingRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler := middleware.Timeout(10 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<html>ignored cancellation</html>")
	}))

	handler.ServeHTTP(recorder, timeoutTestRequest())

	if recorder.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusGatewayTimeout)
	}
	if recorder.writeHeaderCalls != 1 {
		t.Fatalf("WriteHeader calls on original writer = %d, want 1", recorder.writeHeaderCalls)
	}
	if !strings.Contains(recorder.Body.String(), http.StatusText(http.StatusGatewayTimeout)) {
		t.Fatalf("timeout body = %q, want the 504 status text", recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "ignored cancellation") {
		t.Fatalf("discarded handler body reached the client: %q", recorder.Body.String())
	}
}

func TestTimeoutCommitDoesNotDoubleCountWrapperBytes(t *testing.T) {
	original := &timeoutFancyRecorder{ResponseRecorder: httptest.NewRecorder()}
	outer := middleware.NewWrapResponseWriter(original, 1)
	const payload = "0123456789abcdefghijklmnopqrstuvwxyz"
	handler := middleware.Timeout(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(w, timeoutHiddenReader{Reader: strings.NewReader(payload)})
		if err != nil {
			t.Fatalf("copy buffered payload: %v", err)
		}
	}))

	handler.ServeHTTP(outer, timeoutTestRequest())

	if outer.Status() != http.StatusOK {
		t.Fatalf("wrapper status = %d, want %d", outer.Status(), http.StatusOK)
	}
	if got := outer.BytesWritten(); got != len(payload) {
		t.Fatalf("BytesWritten = %d, want %d", got, len(payload))
	}
	if got := original.Body.String(); got != payload {
		t.Fatalf("original body = %q, want %q", got, payload)
	}
}

func TestTimeoutTimeoutDoesNotCountDiscardedBytesOnOuterWrapper(t *testing.T) {
	recorder := httptest.NewRecorder()
	outer := middleware.NewWrapResponseWriter(recorder, 1)
	wantBody := http.StatusText(http.StatusGatewayTimeout) + "\n"
	handler := middleware.Timeout(10 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		_, _ = io.WriteString(w, "discarded partial payload")
	}))

	handler.ServeHTTP(outer, timeoutTestRequest())

	if outer.Status() != http.StatusGatewayTimeout {
		t.Fatalf("wrapper status = %d, want %d", outer.Status(), http.StatusGatewayTimeout)
	}
	if got := outer.BytesWritten(); got != len(wantBody) {
		t.Fatalf("BytesWritten = %d, want timeout body length %d", got, len(wantBody))
	}
	if got := recorder.Body.String(); got != wantBody {
		t.Fatalf("recorder body = %q, want %q", got, wantBody)
	}
}

func TestTimeoutClientReceivesConsistentContract(t *testing.T) {
	router := chi.NewRouter()
	router.Use(middleware.Timeout(20 * time.Millisecond))
	const fastBody = "<html><body>fast and complete</body></html>"
	router.Get("/fast", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, fastBody)
	})
	router.Get("/slow", func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html>slow partial</html>")
	})

	server := httptest.NewServer(router)
	defer server.Close()
	client := &http.Client{Timeout: 3 * time.Second}

	fastResponse, err := client.Get(server.URL + "/fast")
	if err != nil {
		t.Fatalf("fast request: %v", err)
	}
	if got := readTimeoutTestBody(t, fastResponse); got != fastBody {
		t.Fatalf("fast body = %q, want %q", got, fastBody)
	}
	if fastResponse.StatusCode != http.StatusOK {
		t.Fatalf("fast status = %d, want %d", fastResponse.StatusCode, http.StatusOK)
	}
	if got := fastResponse.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("fast Content-Type = %q", got)
	}

	slowResponse, err := client.Get(server.URL + "/slow")
	if err != nil {
		t.Fatalf("slow request: %v", err)
	}
	slowBody := readTimeoutTestBody(t, slowResponse)
	if slowResponse.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("slow status = %d, want %d", slowResponse.StatusCode, http.StatusGatewayTimeout)
	}
	if wantBody := http.StatusText(http.StatusGatewayTimeout) + "\n"; slowBody != wantBody {
		t.Fatalf("slow body = %q, want %q", slowBody, wantBody)
	}
	if got := slowResponse.Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("slow Content-Type = %q, want text/plain; charset=utf-8", got)
	}
	if strings.Contains(slowBody, "slow partial") {
		t.Fatalf("client received discarded partial content: %q", slowBody)
	}
}
