package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"
)

const (
	// maxBulk is the largest request that names many files at once.
	maxBulk = 16 << 20
	// minGzip is about what fits into one packet anyway.
	minGzip = 1400
)

// apiWriter lets writeJSON know whether the client takes compressed answers.
type apiWriter struct {
	http.ResponseWriter
	gzip bool
}

func (w *apiWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *apiWriter) Flush() { http.NewResponseController(w.ResponseWriter).Flush() }

var gzips = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return w
}}

func writeJSON(w http.ResponseWriter, v any) error {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	if a, ok := w.(*apiWriter); ok && a.gzip && buf.Len() > minGzip {
		h.Set("Content-Encoding", "gzip")
		h.Set("Vary", "Accept-Encoding")
		z := gzips.Get().(*gzip.Writer)
		defer gzips.Put(z)
		z.Reset(w)
		if _, err := z.Write(buf.Bytes()); err != nil {
			return nil // the client is gone
		}
		z.Close()
		return nil
	}
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.Write(buf.Bytes())
	return nil
}

func readJSON(r *http.Request, v any) error { return decode(r, v, maxJSON) }

// readBulk reads a request that may name thousands of files.
func readBulk(r *http.Request, v any) error { return decode(r, v, maxBulk) }

func decode(r *http.Request, v any, limit int64) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, limit)).Decode(v); err != nil {
		return badRequest("ungültige Anfrage")
	}
	return nil
}
