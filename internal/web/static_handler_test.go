package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStaticFileHandlerCachingAndPrecompressedGzip(t *testing.T) {
	jsPayload := strings.Repeat("export const answer = 42;\n", 40)
	htmlPayload := "<!doctype html><html><body>" + strings.Repeat("<div>telemetry</div>", 30) + "</body></html>"

	memFS := fstest.MapFS{
		"index.html":            &fstest.MapFile{Data: []byte(htmlPayload)},
		"assets/app-ABC123.js":  &fstest.MapFile{Data: []byte(jsPayload)},
		"manifest.json":         &fstest.MapFile{Data: []byte(`{"name":"AI Flight Dashboard"}`)},
	}

	handler := gzipMiddleware(newStaticFileHandler(memFS))

	// 1. Hashed /assets/* must return immutable Cache-Control and pre-compressed gzip.
	reqAsset := httptest.NewRequest(http.MethodGet, "/assets/app-ABC123.js", nil)
	reqAsset.Header.Set("Accept-Encoding", "gzip")
	recAsset := httptest.NewRecorder()
	handler.ServeHTTP(recAsset, reqAsset)

	if recAsset.Code != http.StatusOK {
		t.Fatalf("asset status = %d", recAsset.Code)
	}
	if cc := recAsset.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("expected immutable Cache-Control for /assets/*, got %q", cc)
	}
	if ce := recAsset.Header().Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("expected gzip Content-Encoding for /assets/*, got %q", ce)
	}
	etag := recAsset.Header().Get("ETag")
	if !strings.HasPrefix(etag, "W/\"") {
		t.Fatalf("expected weak ETag for gzipped asset, got %q", etag)
	}
	gr, err := gzip.NewReader(bytes.NewReader(recAsset.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	decoded, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(decoded) != jsPayload {
		t.Fatalf("decoded JS mismatch: err=%v len=%d", err, len(decoded))
	}

	// 2. Matching If-None-Match returns 304 with empty body.
	req304 := httptest.NewRequest(http.MethodGet, "/assets/app-ABC123.js", nil)
	req304.Header.Set("If-None-Match", etag)
	req304.Header.Set("Accept-Encoding", "gzip")
	rec304 := httptest.NewRecorder()
	handler.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("expected 304 with empty body, got code=%d len=%d", rec304.Code, rec304.Body.Len())
	}

	// 3. Root / (index.html) must return no-cache + ETag and decompress cleanly.
	reqRoot := httptest.NewRequest(http.MethodGet, "/", nil)
	reqRoot.Header.Set("Accept-Encoding", "gzip")
	recRoot := httptest.NewRecorder()
	handler.ServeHTTP(recRoot, reqRoot)
	if recRoot.Code != http.StatusOK {
		t.Fatalf("root status = %d", recRoot.Code)
	}
	if cc := recRoot.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("expected no-cache for index.html, got %q", cc)
	}
	if recRoot.Header().Get("ETag") == "" {
		t.Fatal("expected ETag on index.html")
	}
	gr2, err := gzip.NewReader(bytes.NewReader(recRoot.Body.Bytes()))
	if err != nil {
		t.Fatalf("root gzip reader: %v", err)
	}
	rootDecoded, err := io.ReadAll(gr2)
	_ = gr2.Close()
	if err != nil || string(rootDecoded) != htmlPayload {
		t.Fatalf("decoded HTML mismatch: err=%v", err)
	}
}
