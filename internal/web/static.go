package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

type asset struct {
	data, zipped []byte
	kind, etag   string
}

// static serves the web interface compressed. The build puts a hash into the
// names below assets/, so browsers may keep those for good; everything else is
// checked with the server every time.
func static(ui fs.FS) http.Handler {
	var cache sync.Map
	load := func(name string) (*asset, error) {
		if a, ok := cache.Load(name); ok {
			return a.(*asset), nil
		}
		data, err := fs.ReadFile(ui, name)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		a := &asset{data: data, kind: mime.TypeByExtension(path.Ext(name)), etag: hex.EncodeToString(sum[:12])}
		if a.kind == "" {
			a.kind = http.DetectContentType(data)
		}
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		zw.Write(data)
		zw.Close()
		if buf.Len() < len(data) {
			a.zipped = buf.Bytes()
		}
		cache.Store(name, a)
		return a, nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		a, err := load(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", a.kind)
		h.Set("Vary", "Accept-Encoding")
		if strings.HasPrefix(name, "assets/") {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		data, etag := a.data, a.etag
		if a.zipped != nil && acceptsGzip(r) {
			h.Set("Content-Encoding", "gzip")
			data, etag = a.zipped, etag+"-gz"
			r.Header.Del("Range")
		}
		h.Set("ETag", `"`+etag+`"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	})
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(name, "gzip") {
			q := strings.TrimSpace(params)
			return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
		}
	}
	return false
}
