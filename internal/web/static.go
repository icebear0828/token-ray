package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
)

type cachedStaticAsset struct {
	raw         []byte
	gzipBytes   []byte
	etag        string
	contentType string
	immutable   bool
	compressible bool
}

type staticFileHandler struct {
	fsys     fs.FS
	fallback http.Handler
	mu       sync.RWMutex
	cache    map[string]*cachedStaticAsset
}

func newStaticFileHandler(staticFS fs.FS) http.Handler {
	return &staticFileHandler{
		fsys:     staticFS,
		fallback: http.FileServer(http.FS(staticFS)),
		cache:    make(map[string]*cachedStaticAsset),
	}
}

func (h *staticFileHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.fallback.ServeHTTP(w, r)
		return
	}

	cleaned := path.Clean("/" + r.URL.Path)
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == "" {
		rel = "index.html"
	}

	asset, ok := h.loadAsset(rel)
	if !ok {
		h.fallback.ServeHTTP(w, r)
		return
	}

	if asset.immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("ETag", asset.etag)
	if ifNoneMatchMatches(r.Header.Values("If-None-Match"), asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	if asset.contentType != "" {
		w.Header().Set("Content-Type", asset.contentType)
	}

	if r.Method != http.MethodHead && asset.compressible && len(asset.gzipBytes) > 0 && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		if !strings.HasPrefix(asset.etag, "W/") {
			w.Header().Set("ETag", "W/"+asset.etag)
		}
		_, _ = w.Write(asset.gzipBytes)
		return
	}

	if r.Method != http.MethodHead {
		_, _ = w.Write(asset.raw)
	}
}

func (h *staticFileHandler) loadAsset(rel string) (*cachedStaticAsset, bool) {
	h.mu.RLock()
	if asset, ok := h.cache[rel]; ok {
		h.mu.RUnlock()
		return asset, true
	}
	h.mu.RUnlock()

	f, err := h.fsys.Open(rel)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return nil, false
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, false
	}

	ext := strings.ToLower(path.Ext(rel))
	contentType := mime.TypeByExtension(ext)
	if contentType == "" {
		contentType = http.DetectContentType(raw)
	}

	sum := sha256.Sum256(raw)
	var etagBuf [34]byte
	etagBuf[0] = '"'
	hex.Encode(etagBuf[1:33], sum[:16])
	etagBuf[33] = '"'

	compressible := isCompressibleStaticExt(ext) && len(raw) >= 256
	var gz []byte
	if compressible {
		var buf bytes.Buffer
		gw := gzipWriterPool.Get().(*gzip.Writer)
		gw.Reset(&buf)
		_, werr := gw.Write(raw)
		cerr := gw.Close()
		gw.Reset(io.Discard)
		gzipWriterPool.Put(gw)
		if werr == nil && cerr == nil && buf.Len() < len(raw) {
			gz = buf.Bytes()
		}
	}

	asset := &cachedStaticAsset{
		raw:          raw,
		gzipBytes:    gz,
		etag:         string(etagBuf[:]),
		contentType:  contentType,
		immutable:    strings.HasPrefix(rel, "assets/"),
		compressible: compressible,
	}

	h.mu.Lock()
	if existing, ok := h.cache[rel]; ok {
		h.mu.Unlock()
		return existing, true
	}
	h.cache[rel] = asset
	h.mu.Unlock()
	return asset, true
}

func isCompressibleStaticExt(ext string) bool {
	switch ext {
	case ".html", ".js", ".mjs", ".css", ".json", ".svg", ".txt", ".xml":
		return true
	default:
		return false
	}
}
