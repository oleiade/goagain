package middleware

import (
	"net/http"
	"strings"
)

// ETag returns a middleware that tags 200 responses with a weak ETag built from
// version, and answers 304 when the client already holds it (RFC 9110).
//
// One tag covers every URL, which is only correct for responses that depend on
// nothing but the URL and version. Other statuses pass through untouched: a
// client reusing the tag on an unknown card must get its 404, not a 304.
func ETag(version string) func(http.Handler) http.Handler {
	opaque := `"` + version + `"`
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inm := strings.Join(r.Header.Values("If-None-Match"), ",")
			next.ServeHTTP(&etagWriter{
				ResponseWriter: w,
				etag:           "W/" + opaque,
				// Tags cannot contain quotes, so finding the quoted tag is an
				// exact match. It also ignores W/, as weak comparison requires.
				match: strings.TrimSpace(inm) == "*" || strings.Contains(inm, opaque),
			}, r)
		})
	}
}

type etagWriter struct {
	http.ResponseWriter
	etag        string
	match       bool
	wroteHeader bool
	notModified bool
}

func (w *etagWriter) WriteHeader(status int) {
	w.wroteHeader = true
	if status == http.StatusOK {
		w.Header().Set("ETag", w.etag)
		if w.match {
			w.notModified = true
			w.Header().Del("Content-Type")
			status = http.StatusNotModified
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *etagWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.notModified {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}
