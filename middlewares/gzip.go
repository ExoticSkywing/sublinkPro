package middlewares

import (
	"bufio"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	stdpath "path"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, err := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		if err != nil {
			return gzip.NewWriter(io.Discard)
		}
		return w
	},
}

var skipGzipExtensions = map[string]struct{}{
	".png":   {},
	".jpg":   {},
	".jpeg":  {},
	".webp":  {},
	".gif":   {},
	".avif":  {},
	".ico":   {},
	".woff":  {},
	".woff2": {},
	".zip":   {},
	".gz":    {},
	".gzip":  {},
	".br":    {},
	".zst":   {},
	".7z":    {},
	".rar":   {},
	".xz":    {},
	".tgz":   {},
	".mp4":   {},
	".webm":  {},
	".mp3":   {},
	".ogg":   {},
	".pdf":   {},
}

// GzipMiddleware compresses eligible HTTP responses with gzip using a pooled writer.
// It skips streaming/SSE endpoints, pre-compressed subscription endpoints, binary formats,
// HEAD/Upgrade requests, and any response that already carries a Content-Encoding header.
func GzipMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if shouldSkipGzipRequest(c) {
			c.Next()
			return
		}

		origWriter := c.Writer
		gw := &gzipResponseWriter{
			ResponseWriter: origWriter,
			pool:           &gzipWriterPool,
		}
		c.Writer = gw
		defer func() {
			gw.close()
			c.Writer = origWriter
		}()

		c.Next()
	}
}

func shouldSkipGzipRequest(c *gin.Context) bool {
	if c.Request == nil {
		return true
	}
	if c.Request.Method == http.MethodHead {
		return true
	}
	if c.GetHeader("Upgrade") != "" {
		return true
	}
	if !acceptsGzip(c.GetHeader("Accept-Encoding")) {
		return true
	}

	reqPath := c.Request.URL.Path
	// Skip SSE / streaming paths.
	if strings.HasPrefix(reqPath, "/api/sse") || strings.HasSuffix(reqPath, "/api/sse") {
		return true
	}
	// Skip subscription endpoints that manage their own pre-compressed gzip cache.
	if reqPath == "/c" || strings.HasPrefix(reqPath, "/c/") ||
		reqPath == "/d" || strings.HasPrefix(reqPath, "/d/") ||
		reqPath == "/paraspace" || strings.HasPrefix(reqPath, "/paraspace/") {
		return true
	}
	// Skip already-compressed binary asset formats by extension.
	if ext := strings.ToLower(stdpath.Ext(reqPath)); ext != "" {
		if _, skip := skipGzipExtensions[ext]; skip {
			return true
		}
	}

	return false
}

// acceptsGzip checks whether the Accept-Encoding header permits gzip (respecting q=0).
func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		segments := strings.Split(part, ";")
		coding := strings.TrimSpace(segments[0])
		if !strings.EqualFold(coding, "gzip") {
			continue
		}
		allowed := true
		for _, param := range segments[1:] {
			param = strings.TrimSpace(param)
			if len(param) >= 2 && (param[0] == 'q' || param[0] == 'Q') && param[1] == '=' {
				if q, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64); err == nil && q <= 0 {
					allowed = false
				}
			}
		}
		return allowed
	}
	return false
}

func shouldSkipContentType(contentType string) bool {
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if mediaType == "" {
		return false
	}
	if mediaType == "text/event-stream" {
		return true
	}
	if strings.HasPrefix(mediaType, "image/") ||
		strings.HasPrefix(mediaType, "font/") ||
		strings.HasPrefix(mediaType, "video/") ||
		strings.HasPrefix(mediaType, "audio/") {
		return true
	}
	switch mediaType {
	case "application/octet-stream",
		"application/zip",
		"application/gzip",
		"application/x-gzip",
		"application/x-bzip2",
		"application/x-xz",
		"application/x-7z-compressed",
		"application/pdf":
		return true
	default:
		return false
	}
}

func addVaryAcceptEncoding(h http.Header) {
	for _, existing := range h.Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Accept-Encoding") {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

type gzipResponseWriter struct {
	gin.ResponseWriter
	pool    *sync.Pool
	gz      *gzip.Writer
	decided bool
	useGzip bool
}

var (
	_ gin.ResponseWriter = (*gzipResponseWriter)(nil)
	_ http.Flusher       = (*gzipResponseWriter)(nil)
)

// Unwrap exposes the underlying gin.ResponseWriter for http.ResponseController.
func (w *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipResponseWriter) WriteHeaderNow() {
	if !w.decided {
		w.decided = true
		w.useGzip = false
	}
	w.ResponseWriter.WriteHeaderNow()
}

func (w *gzipResponseWriter) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if !w.decided {
		w.decide(data)
	}
	if !w.useGzip {
		return w.ResponseWriter.Write(data)
	}
	return w.gz.Write(data)
}

func (w *gzipResponseWriter) WriteString(s string) (int, error) {
	if len(s) == 0 {
		return 0, nil
	}
	if !w.decided {
		w.decide([]byte(s))
	}
	if !w.useGzip {
		return w.ResponseWriter.WriteString(s)
	}
	return io.WriteString(w.gz, s)
}

func (w *gzipResponseWriter) Flush() {
	if !w.decided {
		w.decided = true
		w.useGzip = false
		w.ResponseWriter.Flush()
		return
	}
	if w.useGzip && w.gz != nil {
		_ = w.gz.Flush()
	}
	w.ResponseWriter.Flush()
}

func (w *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if !w.decided {
		w.decided = true
		w.useGzip = false
	}
	return w.ResponseWriter.Hijack()
}

func (w *gzipResponseWriter) decide(firstChunk []byte) {
	w.decided = true

	// Responses with 1xx, 204, or 304 must not contain a message body.
	status := w.ResponseWriter.Status()
	if (status >= 100 && status < 200) || status == http.StatusNoContent || status == http.StatusNotModified {
		w.useGzip = false
		return
	}

	h := w.ResponseWriter.Header()
	// Never double-compress already encoded responses or byte-range responses.
	if h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" {
		w.useGzip = false
		return
	}

	ct := h.Get("Content-Type")
	if ct == "" {
		ct = http.DetectContentType(firstChunk)
		h.Set("Content-Type", ct)
	}
	if shouldSkipContentType(ct) {
		w.useGzip = false
		return
	}

	w.useGzip = true
	addVaryAcceptEncoding(h)
	h.Set("Content-Encoding", "gzip")
	h.Del("Content-Length")
	h.Del("Accept-Ranges")

	gz := w.pool.Get().(*gzip.Writer)
	gz.Reset(w.ResponseWriter)
	w.gz = gz

	// Commit headers immediately so Written() is true and headers cannot drift.
	w.ResponseWriter.WriteHeaderNow()
}

func (w *gzipResponseWriter) close() {
	if w.gz != nil {
		_ = w.gz.Close()
		w.gz.Reset(io.Discard)
		w.pool.Put(w.gz)
		w.gz = nil
	}
}
