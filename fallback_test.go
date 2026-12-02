package chi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMethodFallbackHeadToGet(t *testing.T) {
	r := NewRouter()
	r.Get("/hello", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Handler", "GET")
		w.Write([]byte("hello"))
	})
	r.MethodFallback("HEAD", "/hello", "GET")

	ts := httptest.NewServer(r)
	defer ts.Close()

	resp, body := testRequest(t, ts, "HEAD", "/hello", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if body != "" {
		t.Fatalf("expected empty HEAD body, got %q", body)
	}
	if got := resp.Header.Get("X-Handler"); got != "GET" {
		t.Fatalf("expected GET handler, got %q", got)
	}
}

func TestMethodFallbackOrderAndAllow(t *testing.T) {
	r := NewRouter()
	r.Fallback("HEAD", "POST", "GET")
	r.Post("/hello", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Handler", "POST")
		w.Write([]byte("post"))
	})
	r.Get("/hello", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Handler", "GET")
		w.Write([]byte("get"))
	})

	ts := httptest.NewServer(r)
	defer ts.Close()

	resp, _ := testRequest(t, ts, "HEAD", "/hello", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Handler"); got != "POST" {
		t.Fatalf("expected first registered fallback POST, got %q", got)
	}

	resp, _ = testRequest(t, ts, "DELETE", "/hello", nil)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", resp.StatusCode)
	}
	allowed := resp.Header.Values("Allow")
	if len(allowed) != 2 {
		t.Fatalf("expected only real methods in Allow, got %v", allowed)
	}
	for _, method := range allowed {
		if method != "GET" && method != "POST" {
			t.Fatalf("fallback leaked into Allow: %v", allowed)
		}
	}
}

func TestMethodFallbackGroupMiddleware(t *testing.T) {
	r := NewRouter()
	middlewareRuns := 0

	r.Route("/api", func(r Router) {
		r.Group(func(r Router) {
			r.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					middlewareRuns++
					w.Header().Set("X-Middleware", "yes")
					next.ServeHTTP(w, r)
				})
			})
			r.Get("/hello", func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte("hello"))
			})
			r.MethodFallback("HEAD", "/hello", "GET")
		})
	})

	ts := httptest.NewServer(r)
	defer ts.Close()

	resp, _ := testRequest(t, ts, "HEAD", "/api/hello", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Middleware") != "yes" || middlewareRuns != 1 {
		t.Fatalf("fallback did not run the registered middleware once: status=%d header=%q runs=%d",
			resp.StatusCode, resp.Header.Get("X-Middleware"), middlewareRuns)
	}
}

func TestMethodFallbackMountChildDecides405(t *testing.T) {
	root := NewRouter()
	root.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
		w.Write([]byte("root 405"))
	})

	sub := NewRouter()
	sub.Get("/hello", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("sub get"))
	})
	sub.MethodFallback("HEAD", "/hello", "GET")
	sub.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
		w.Write([]byte("sub 405"))
	})

	root.Mount("/sub", sub)

	ts := httptest.NewServer(root)
	defer ts.Close()

	if _, body := testRequest(t, ts, "HEAD", "/sub/hello", nil); body != "" {
		t.Fatalf("expected empty HEAD body, got %q", body)
	}
	resp, _ := testRequest(t, ts, "HEAD", "/sub/hello", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected child fallback to serve HEAD, got %d", resp.StatusCode)
	}

	resp, body := testRequest(t, ts, "POST", "/sub/hello", nil)
	if resp.StatusCode != http.StatusMethodNotAllowed || body != "sub 405" {
		t.Fatalf("expected mounted child to decide 405, got %d %q", resp.StatusCode, body)
	}
}

func TestMethodFallbackInheritedByMountedRouter(t *testing.T) {
	root := NewRouter()

	sub := NewRouter()
	sub.Get("/hello", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("sub get"))
	})
	root.Mount("/sub", sub)
	root.Fallback("HEAD", "GET")

	ts := httptest.NewServer(root)
	defer ts.Close()

	resp, _ := testRequest(t, ts, "HEAD", "/sub/hello", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected inherited fallback to serve HEAD, got %d", resp.StatusCode)
	}
}

func TestMountedRouterDecides404NotParent405(t *testing.T) {
	root := NewRouter()
	root.Get("/sub/hello", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("root get"))
	})

	sub := NewRouter()
	sub.Get("/other", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("sub get"))
	})
	root.Mount("/sub", sub)

	ts := httptest.NewServer(root)
	defer ts.Close()

	resp, body := testRequest(t, ts, "POST", "/sub/hello", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected mounted router to decide 404, got %d %q", resp.StatusCode, body)
	}
}

func TestMethodFallbackMatchAndFind(t *testing.T) {
	r := NewRouter()
	r.Get("/hello", func(w http.ResponseWriter, r *http.Request) {})
	r.MethodFallback("HEAD", "/hello", "GET")

	rctx := NewRouteContext()
	if !r.Match(rctx, "HEAD", "/hello") {
		t.Fatal("expected Match to honor method fallback")
	}

	rctx.Reset()
	if got := r.Find(rctx, "HEAD", "/hello"); got != "/hello" {
		t.Fatalf("expected Find to honor method fallback, got %q", got)
	}
}

func TestMethodFallbackRouteParams(t *testing.T) {
	r := NewRouter()
	r.Get("/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-ID", URLParam(r, "id"))
	})
	r.MethodFallback("HEAD", "/users/{id}", "GET")

	ts := httptest.NewServer(r)
	defer ts.Close()

	resp, _ := testRequest(t, ts, "HEAD", "/users/42", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-ID"); got != "42" {
		t.Fatalf("expected route param 42, got %q", got)
	}
}

func TestMethodFallbackAcceptsMethodValues(t *testing.T) {
	r := NewRouter()
	r.Get("/hello", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	})
	r.MethodFallback(mHEAD, "/hello", mGET)

	ts := httptest.NewServer(r)
	defer ts.Close()

	resp, _ := testRequest(t, ts, "HEAD", "/hello", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
}
