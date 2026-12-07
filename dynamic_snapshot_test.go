package chi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
)

func dynamicRecorderRequest(t *testing.T, handler http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestDynamicRoutingRegistrationVisibleImmediately(t *testing.T) {
	router := NewRouter()
	router.Get("/v1/items/{id}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "item:%s", URLParam(r, "id"))
	})

	rec := dynamicRecorderRequest(t, router, http.MethodGet, "/v1/items/42")
	if rec.Code != http.StatusOK || rec.Body.String() != "item:42" {
		t.Fatalf("initial route = %d %q", rec.Code, rec.Body.String())
	}

	router.Get("/v2/tenants/{tenant}/products/{sku}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s:%s", URLParam(r, "tenant"), URLParam(r, "sku"))
	})
	rec = dynamicRecorderRequest(t, router, http.MethodGet, "/v2/tenants/acme/products/SKU-7")
	if rec.Code != http.StatusOK || rec.Body.String() != "acme:SKU-7" {
		t.Fatalf("new route not immediately visible: %d %q", rec.Code, rec.Body.String())
	}

	router.Get("/v1/items/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Route-Version", "2")
		fmt.Fprintf(w, "v2:%s", URLParam(r, "id"))
	})
	rec = dynamicRecorderRequest(t, router, http.MethodGet, "/v1/items/42")
	if rec.Code != http.StatusOK || rec.Body.String() != "v2:42" || rec.Header().Get("X-Route-Version") != "2" {
		t.Fatalf("replaced route not immediately visible: %d %q headers=%v", rec.Code, rec.Body.String(), rec.Header())
	}
}

func TestDynamicRoutingInFlightRequestKeepsRegisteredSnapshot(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})

	router := NewRouter()
	router.Get("/slow", func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.Header().Set("X-Route-Generation", "old")
		_, _ = w.Write([]byte("old"))
	})

	type result struct {
		rec *httptest.ResponseRecorder
	}
	done := make(chan result, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/slow", nil)
		router.ServeHTTP(rec, req)
		done <- result{rec: rec}
	}()

	<-entered
	router.Get("/slow", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Route-Generation", "new")
		_, _ = w.Write([]byte("new"))
	})
	close(release)

	old := <-done
	if old.rec.Code != http.StatusOK || old.rec.Body.String() != "old" ||
		old.rec.Header().Get("X-Route-Generation") != "old" {
		t.Fatalf("in-flight request changed generations: status=%d body=%q header=%q",
			old.rec.Code, old.rec.Body.String(), old.rec.Header().Get("X-Route-Generation"))
	}

	rec := dynamicRecorderRequest(t, router, http.MethodGet, "/slow")
	if rec.Code != http.StatusOK || rec.Body.String() != "new" ||
		rec.Header().Get("X-Route-Generation") != "new" {
		t.Fatalf("new request did not use replacement: status=%d body=%q header=%q",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Route-Generation"))
	}
}

func TestDynamicRoutingMiddlewareChainBoundAtRegistration(t *testing.T) {
	var callsMu sync.Mutex
	calls := make(map[string]int)
	middleware := func(generation string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				callsMu.Lock()
				calls[generation]++
				callsMu.Unlock()
				w.Header().Set("X-Middleware-Generation", generation)
				next.ServeHTTP(w, r)
			})
		}
	}
	handler := func(generation string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Handler-Generation", generation)
			_, _ = w.Write([]byte(generation))
		}
	}

	router := NewRouter()
	router.With(middleware("old")).Get("/old", handler("old"))
	router.With(middleware("new")).Get("/new", handler("new"))

	rec := dynamicRecorderRequest(t, router, http.MethodGet, "/old")
	if rec.Code != http.StatusOK || rec.Body.String() != "old" ||
		rec.Header().Get("X-Middleware-Generation") != "old" ||
		rec.Header().Get("X-Handler-Generation") != "old" {
		t.Fatalf("old route chain mismatch: %d body=%q headers=%v", rec.Code, rec.Body.String(), rec.Header())
	}

	rec = dynamicRecorderRequest(t, router, http.MethodGet, "/new")
	if rec.Code != http.StatusOK || rec.Body.String() != "new" ||
		rec.Header().Get("X-Middleware-Generation") != "new" ||
		rec.Header().Get("X-Handler-Generation") != "new" {
		t.Fatalf("new route chain mismatch: %d body=%q headers=%v", rec.Code, rec.Body.String(), rec.Header())
	}

	router.With(middleware("replaced")).Get("/old", handler("replaced"))
	rec = dynamicRecorderRequest(t, router, http.MethodGet, "/old")
	if rec.Code != http.StatusOK || rec.Body.String() != "replaced" ||
		rec.Header().Get("X-Middleware-Generation") != "replaced" ||
		rec.Header().Get("X-Handler-Generation") != "replaced" {
		t.Fatalf("replaced route chain mismatch: %d body=%q headers=%v", rec.Code, rec.Body.String(), rec.Header())
	}

	callsMu.Lock()
	defer callsMu.Unlock()
	if calls["old"] != 1 || calls["new"] != 1 || calls["replaced"] != 1 {
		t.Fatalf("middleware invocation counts changed unexpectedly: %#v", calls)
	}
}

func TestDynamicRoutingNestedParametersStayInMatchingSegments(t *testing.T) {
	router := NewRouter()
	router.Route("/tenants/{tenant}", func(sub Router) {
		sub.Get("/products/{sku}", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "%s|%s", URLParam(r, "tenant"), URLParam(r, "sku"))
		})
	})

	for i := 0; i < 50; i++ {
		sku := "SKU-" + strconv.Itoa(i)
		rec := dynamicRecorderRequest(t, router, http.MethodGet, "/tenants/acme/products/"+sku)
		if rec.Code != http.StatusOK || rec.Body.String() != "acme|"+sku {
			t.Fatalf("distinct nested params mismatch at %d: %d %q", i, rec.Code, rec.Body.String())
		}
	}

	duplicateRouter := NewRouter()
	duplicateRouter.Route("/tenants/{tenant}", func(sub Router) {
		sub.Get("/products/{tenant}", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "duplicate:%s", URLParam(r, "tenant"))
		})
	})
	rec := dynamicRecorderRequest(t, duplicateRouter, http.MethodGet, "/tenants/parent-tenant/products/child-sku")
	if rec.Code != http.StatusOK || rec.Body.String() != "duplicate:child-sku" {
		t.Fatalf("duplicate nested parameter did not resolve to child segment: %d %q", rec.Code, rec.Body.String())
	}
}

func TestDynamicRoutingConcurrentTenantGroupsRemainIsolated(t *testing.T) {
	const groupCount = 24

	router := NewRouter()
	router.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})

	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup
	readerWG.Add(4)
	for range 4 {
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
				}

				rec := dynamicRecorderRequest(t, router, http.MethodGet, "/health")
				if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
					t.Errorf("health route failed during registration: %d %q", rec.Code, rec.Body.String())
					return
				}

				for i := range groupCount {
					path := fmt.Sprintf("/tenants/tenant-%02d/products/SKU-%02d", i, i)
					rec = dynamicRecorderRequest(t, router, http.MethodGet, path)
					if rec.Code == http.StatusOK {
						want := fmt.Sprintf("tenant-%02d:SKU-%02d", i, i)
						if rec.Body.String() != want {
							t.Errorf("tenant group response crossed: path=%s body=%q want=%q", path, rec.Body.String(), want)
							return
						}
					}
				}
			}
		}()
	}

	var writerWG sync.WaitGroup
	writerWG.Add(groupCount)
	for i := range groupCount {
		go func(i int) {
			defer writerWG.Done()
			tenant := fmt.Sprintf("tenant-%02d", i)
			prefix := "/tenants/" + tenant

			router.Route(prefix, func(sub Router) {
				sub.Get("/products/{sku}", func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprintf(w, "%s:%s", tenant, URLParam(r, "sku"))
				})
				sub.Get("/orders/{orderID}", func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprintf(w, "%s:%s", tenant, URLParam(r, "orderID"))
				})
			})

			productPath := prefix + "/products/SKU-42"
			rec := dynamicRecorderRequest(t, router, http.MethodGet, productPath)
			if rec.Code != http.StatusOK || rec.Body.String() != tenant+":SKU-42" {
				t.Errorf("immediate product request failed for %s: %d %q", productPath, rec.Code, rec.Body.String())
			}

			orderPath := prefix + "/orders/ORD-7"
			rec = dynamicRecorderRequest(t, router, http.MethodGet, orderPath)
			if rec.Code != http.StatusOK || rec.Body.String() != tenant+":ORD-7" {
				t.Errorf("immediate order request failed for %s: %d %q", orderPath, rec.Code, rec.Body.String())
			}
		}(i)
	}

	writerWG.Wait()
	close(stopReaders)
	readerWG.Wait()

	for i := range groupCount {
		tenant := fmt.Sprintf("tenant-%02d", i)
		rec := dynamicRecorderRequest(t, router, http.MethodGet, "/tenants/"+tenant+"/products/SKU-99")
		if rec.Code != http.StatusOK || rec.Body.String() != tenant+":SKU-99" {
			t.Fatalf("final tenant product mismatch for %s: %d %q", tenant, rec.Code, rec.Body.String())
		}
	}
}

func TestDynamicRoutingConcurrentFindUsesStableContexts(t *testing.T) {
	router := NewRouter()
	router.Get("/items/{id}", func(w http.ResponseWriter, r *http.Request) {})

	var wg sync.WaitGroup
	for writer := 0; writer < 4; writer++ {
		wg.Add(1)
		go func(writer int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				id := writer*100 + i
				router.Get(fmt.Sprintf("/dynamic/%d", id), func(w http.ResponseWriter, r *http.Request) {})
			}
		}(writer)
	}

	for reader := 0; reader < 8; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				rctx := NewRouteContext()
				if pattern := router.Find(rctx, http.MethodGet, "/items/42"); pattern != "/items/{id}" {
					t.Errorf("Find returned %q, want /items/{id}", pattern)
					return
				}
			}
		}()
	}

	wg.Wait()
}

func TestDynamicRoutingConcurrentFindMountedGroups(t *testing.T) {
	router := NewRouter()

	var wg sync.WaitGroup
	for writer := 0; writer < 4; writer++ {
		wg.Add(1)
		go func(writer int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				id := writer*25 + i
				subRouter := NewRouter()
				subRouter.Get("/items/{id}", func(w http.ResponseWriter, r *http.Request) {})
				router.Mount(fmt.Sprintf("/mount-%d", id), subRouter)
			}
		}(writer)
	}

	for reader := 0; reader < 8; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				id := i % 100
				rctx := NewRouteContext()
				_ = router.Find(rctx, http.MethodGet, fmt.Sprintf("/mount-%d/items/%d", id, i))
			}
		}()
	}

	wg.Wait()

	for id := 0; id < 100; id++ {
		rctx := NewRouteContext()
		pattern := router.Find(rctx, http.MethodGet, fmt.Sprintf("/mount-%d/items/42", id))
		if want := fmt.Sprintf("/mount-%d/items/{id}", id); pattern != want {
			t.Fatalf("mount %d Find = %q, want %q", id, pattern, want)
		}
	}
}

func TestDynamicRoutingConcurrentFirstRegistration(t *testing.T) {
	router := NewRouter()
	stopReaders := make(chan struct{})

	var readerWG sync.WaitGroup
	readerWG.Add(8)
	for range 8 {
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				_ = dynamicRecorderRequest(t, router, http.MethodGet, "/init/0/0")
			}
		}()
	}

	var writerWG sync.WaitGroup
	for writer := 0; writer < 8; writer++ {
		writerWG.Add(1)
		go func(writer int) {
			defer writerWG.Done()
			for i := 0; i < 25; i++ {
				path := fmt.Sprintf("/init/%d/%d", writer, i)
				router.Get(path, func(w http.ResponseWriter, r *http.Request) {
					_, _ = w.Write([]byte(path))
				})
			}
		}(writer)
	}

	writerWG.Wait()
	close(stopReaders)
	readerWG.Wait()

	rec := dynamicRecorderRequest(t, router, http.MethodGet, "/init/3/17")
	if rec.Code != http.StatusOK || rec.Body.String() != "/init/3/17" {
		t.Fatalf("first-registration route not visible after churn: %d %q", rec.Code, rec.Body.String())
	}
}
