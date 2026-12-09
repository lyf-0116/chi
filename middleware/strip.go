package middleware

import (
	"fmt"
	"net/http"
	"net/url"
	pathpkg "path"
	"strings"

	"github.com/go-chi/chi/v5"
)

// StripSlashes is a middleware that will match request paths with a trailing
// slash, strip it from the path and continue routing through the mux, if a route
// matches, then it will serve the handler. The routing path and request URL are
// normalized together so matching, logging and downstream path lookups agree.
func StripSlashes(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		rctx := chi.RouteContext(r.Context())
		path := routePath(r, rctx)
		if len(path) > 1 && path[len(path)-1] == '/' {
			newPath := path[:len(path)-1]
			if rctx != nil {
				rctx.RoutePath = newPath
			}
			stripRequestPath(r)
		}
		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(fn)
}

// RedirectSlashes is a middleware that will match request paths with a trailing
// slash and redirect to the same full request path, less the trailing slash.
//
// NOTE: RedirectSlashes middleware is *incompatible* with http.FileServer,
// see https://github.com/go-chi/chi/issues/343
func RedirectSlashes(next http.Handler) http.Handler {
	fn := func(w http.ResponseWriter, r *http.Request) {
		rctx := chi.RouteContext(r.Context())
		path := routePath(r, rctx)

		if len(path) > 1 && path[len(path)-1] == '/' {
			// Inside a mounted router or Route() block the routing path is
			// relative to the mount point. Redirect to the full request path
			// so the mount prefix is not dropped from the Location.
			if rctx != nil && rctx.RoutePath != "" {
				fullPath := r.URL.Path
				if r.URL.RawPath != "" {
					fullPath = r.URL.RawPath
				}
				if strings.HasSuffix(fullPath, path) {
					path = fullPath
				}
			}

			// Normalize backslashes to forward slashes to prevent "/\evil.com" style redirects
			// that some clients may interpret as protocol-relative.
			path = strings.ReplaceAll(path, `\`, `/`)

			// Collapse leading/trailing slashes and force a single leading slash.
			path = pathpkg.Clean("/" + strings.Trim(path, "/"))

			// Keep the request path views in sync with the redirect target. Middleware
			// and audit handlers that inspect the request after this handler runs
			// then observe the same path that is used in the Location header.
			setRequestPath(r, path)

			if r.URL.RawQuery != "" {
				path = fmt.Sprintf("%s?%s", path, r.URL.RawQuery)
			}
			http.Redirect(w, r, path, 301)
			return
		}

		next.ServeHTTP(w, r)
	}
	return http.HandlerFunc(fn)
}

func routePath(r *http.Request, rctx *chi.Context) string {
	if rctx != nil && rctx.RoutePath != "" {
		return rctx.RoutePath
	}
	if r.URL.RawPath != "" {
		return r.URL.RawPath
	}
	return r.URL.Path
}

// stripRequestPath removes the literal trailing slash from the request path
// views. RawPath is preferred when present so an escaped slash (%2F) remains
// data rather than becoming a path separator.
func stripRequestPath(r *http.Request) {
	if r.URL.RawPath != "" {
		if len(r.URL.RawPath) > 1 && r.URL.RawPath[len(r.URL.RawPath)-1] == '/' {
			r.URL.RawPath = r.URL.RawPath[:len(r.URL.RawPath)-1]
			if len(r.URL.Path) > 1 && r.URL.Path[len(r.URL.Path)-1] == '/' {
				r.URL.Path = r.URL.Path[:len(r.URL.Path)-1]
			}
		}
	} else if len(r.URL.Path) > 1 && r.URL.Path[len(r.URL.Path)-1] == '/' {
		r.URL.Path = r.URL.Path[:len(r.URL.Path)-1]
	}

	if r.RequestURI == "" {
		return
	}

	query := strings.IndexByte(r.RequestURI, '?')
	if query < 0 {
		query = len(r.RequestURI)
	}
	if query > 1 && r.RequestURI[query-1] == '/' {
		r.RequestURI = r.RequestURI[:query-1] + r.RequestURI[query:]
	}
}

func requestURI(r *http.Request, path string) string {
	if r.URL.RawQuery == "" {
		return path
	}
	return path + "?" + r.URL.RawQuery
}

func setRequestPath(r *http.Request, escapedPath string) {
	if strings.IndexByte(escapedPath, '%') < 0 {
		r.URL.Path = escapedPath
		r.URL.RawPath = ""
		r.RequestURI = requestURI(r, escapedPath)
		return
	}

	path := escapedPath
	if unescaped, err := url.PathUnescape(escapedPath); err == nil {
		path = unescaped
	}

	r.URL.Path = path
	if escapedPath != (&url.URL{Path: path}).EscapedPath() {
		r.URL.RawPath = escapedPath
	} else {
		r.URL.RawPath = ""
	}
	r.RequestURI = requestURI(r, escapedPath)
}

// StripPrefix is a middleware that will strip the provided prefix from the
// request path before handing the request over to the next handler.
func StripPrefix(prefix string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.StripPrefix(prefix, next)
	}
}
