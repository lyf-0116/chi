package chi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func dynamicProductHandler(generation int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tenant := URLParam(r, "tenant")
		sku := URLParam(r, "sku")
		w.Header().Set("X-Route-Generation", strconv.FormatInt(generation, 10))
		fmt.Fprintf(w, "%s/%s/%d", tenant, sku, generation)
	}
}

func dynamicGenerationMiddleware(generation int64) func(http.Handler) http.Handler {
	value := strconv.FormatInt(generation, 10)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Middleware-Generation", value)
			next.ServeHTTP(w, r)
		})
	}
}

func dynamicGenerationHandler(generation int64) http.HandlerFunc {
	value := strconv.FormatInt(generation, 10)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Handler-Generation", value)
		_, _ = w.Write([]byte(value))
	}
}

func TestDynamicRouteReplacementConcurrentSnapshotConsistency(t *testing.T) {
	t.Parallel()

	router := NewRouter()
	router.Get("/tenants/{tenant}/products/{sku}", dynamicProductHandler(0))

	tenants := []string{"acme", "globex", "initech"}
	skus := []string{"SKU-100", "SKU-200", "SKU-300"}

	var generation atomic.Int64
	var writerWG sync.WaitGroup
	var readerWG sync.WaitGroup
	done := make(chan struct{})

	const writers = 8
	const updatesPerWriter = 25

	writerWG.Add(writers)
	for range writers {
		go func() {
			defer writerWG.Done()
			for range updatesPerWriter {
				next := generation.Add(1)
				router.Get("/tenants/{tenant}/products/{sku}", dynamicProductHandler(next))
			}
		}()
	}

	go func() {
		writerWG.Wait()
		close(done)
	}()

	const readers = 16
	readerWG.Add(readers)
	for reader := range readers {
		go func(reader int) {
			defer readerWG.Done()
			for {
				select {
				case <-done:
					return
				default:
				}

				index := reader % len(tenants)
				tenant := tenants[index]
				sku := skus[index]

				req := httptest.NewRequest(http.MethodGet,
					"/tenants/"+tenant+"/products/"+sku, nil)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Errorf("request %s/%s returned status %d body %q", tenant, sku, rec.Code, rec.Body.String())
					return
				}

				body := rec.Body.String()
				parts := strings.Split(body, "/")
				if len(parts) != 3 || parts[0] != tenant || parts[1] != sku {
					t.Errorf("route params crossed or missing: body=%q want prefix %s/%s/", body, tenant, sku)
					return
				}

				headerGeneration := rec.Header().Get("X-Route-Generation")
				if headerGeneration != parts[2] {
					t.Errorf("handler generation/header mismatch: body=%q header=%q", body, headerGeneration)
					return
				}

				if _, err := strconv.ParseInt(headerGeneration, 10, 64); err != nil {
					t.Errorf("invalid generation %q in body %q", headerGeneration, body)
					return
				}
			}
		}(reader)
	}

	readerWG.Wait()

	for i, tenant := range tenants {
		req := httptest.NewRequest(http.MethodGet,
			"/tenants/"+tenant+"/products/"+skus[i], nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("final request for %s/%s: status=%d body=%q", tenant, skus[i], rec.Code, rec.Body.String())
		}
		if !strings.HasPrefix(rec.Body.String(), tenant+"/"+skus[i]+"/") {
			t.Fatalf("final response has wrong params: %q", rec.Body.String())
		}
	}
}

func TestDynamicRouteMiddlewareGenerationsStayTogether(t *testing.T) {
	t.Parallel()

	const pattern = "/middleware-items/{id}"
	router := NewRouter()
	router.With(dynamicGenerationMiddleware(0)).Get(pattern, dynamicGenerationHandler(0))

	var generation atomic.Int64
	var writerWG sync.WaitGroup
	var readerWG sync.WaitGroup
	done := make(chan struct{})

	const writers = 8
	const updatesPerWriter = 25

	writerWG.Add(writers)
	for range writers {
		go func() {
			defer writerWG.Done()
			for range updatesPerWriter {
				next := generation.Add(1)
				router.With(dynamicGenerationMiddleware(next)).
					Get(pattern, dynamicGenerationHandler(next))
			}
		}()
	}

	go func() {
		writerWG.Wait()
		close(done)
	}()

	const readers = 16
	readerWG.Add(readers)
	for range readers {
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-done:
					return
				default:
				}

				req := httptest.NewRequest(http.MethodGet, "/middleware-items/42", nil)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Errorf("middleware route returned status %d body %q", rec.Code, rec.Body.String())
					return
				}

				bodyGeneration := rec.Body.String()
				middlewareGeneration := rec.Header().Get("X-Middleware-Generation")
				handlerGeneration := rec.Header().Get("X-Handler-Generation")
				if bodyGeneration != middlewareGeneration || bodyGeneration != handlerGeneration {
					t.Errorf("middleware/handler generation split: body=%q middleware=%q handler=%q",
						bodyGeneration, middlewareGeneration, handlerGeneration)
					return
				}

				if value, err := strconv.ParseInt(bodyGeneration, 10, 64); err != nil || value < 0 || value > writers*updatesPerWriter {
					t.Errorf("unexpected generation %q", bodyGeneration)
					return
				}
			}
		}()
	}

	readerWG.Wait()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/middleware-items/42", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != rec.Header().Get("X-Middleware-Generation") ||
		rec.Body.String() != rec.Header().Get("X-Handler-Generation") {
		t.Fatalf("final middleware generation inconsistent: status=%d body=%q headers=%v",
			rec.Code, rec.Body.String(), rec.Header())
	}
}
