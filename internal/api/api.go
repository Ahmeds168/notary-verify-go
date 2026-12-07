// Package api is the HTTP layer: routing, hashing uploads, caching and
// de-duplicating chain lookups.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Ahmeds168/notary-verify-go/internal/cache"
	"github.com/Ahmeds168/notary-verify-go/internal/chain"
)

// Verifier is the part of the chain client the API needs (an interface so
// tests can use a fake instead of a real node).
type Verifier interface {
	Verify(ctx context.Context, hash string) (chain.Record, error)
	TotalNotarized(ctx context.Context) (uint64, error)
}

// Config tunes the server.
type Config struct {
	MaxUploadBytes int64         // largest file accepted for hashing
	FoundTTL       time.Duration // notarized records never change, so cache long
	NotFoundTTL    time.Duration // "not notarized yet" can change, so cache briefly
	ChainTimeout   time.Duration // per lookup
}

// Metrics are simple counters exposed at /metrics.
type Metrics struct {
	Requests    atomic.Int64
	CacheHits   atomic.Int64
	ChainCalls  atomic.Int64
	ChainErrors atomic.Int64
	BytesHashed atomic.Int64
}

// Server holds the handlers' dependencies.
type Server struct {
	cfg     Config
	chain   Verifier
	records *cache.Cache[string, chain.Record]
	flight  group
	log     *slog.Logger
	Metrics Metrics

	statsMu   sync.Mutex
	statsVal  uint64
	statsTime time.Time
}

// New builds a Server.
func New(cfg Config, v Verifier, log *slog.Logger) *Server {
	if cfg.MaxUploadBytes == 0 {
		cfg.MaxUploadBytes = 50 << 20
	}
	if cfg.FoundTTL == 0 {
		cfg.FoundTTL = 24 * time.Hour
	}
	if cfg.NotFoundTTL == 0 {
		cfg.NotFoundTTL = 15 * time.Second
	}
	if cfg.ChainTimeout == 0 {
		cfg.ChainTimeout = 8 * time.Second
	}
	return &Server{cfg: cfg, chain: v, records: cache.New[string, chain.Record](10_000), log: log}
}

// Routes returns the router (Go 1.22+ method and path patterns).
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	mux.HandleFunc("GET /v1/records/{hash}", s.handleRecord)
	mux.HandleFunc("POST /v1/hash", s.handleHash)
	mux.HandleFunc("POST /v1/verify", s.handleVerifyUpload)
	mux.HandleFunc("GET /v1/stats", s.handleStats)
	return mux
}

// GET /v1/records/{hash}: look a SHA-256 hash up on-chain.
func (s *Server) handleRecord(w http.ResponseWriter, r *http.Request) {
	h, err := chain.NormalizeHash(r.PathValue("hash"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rec, err := s.lookup(r.Context(), h)
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not reach the blockchain, please retry")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// POST /v1/hash: return the SHA-256 of an uploaded file without storing it.
func (s *Server) handleHash(w http.ResponseWriter, r *http.Request) {
	h, n, ok := s.hashUpload(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hash": h, "bytes": n})
}

// POST /v1/verify: hash an uploaded file, then look the hash up on-chain.
func (s *Server) handleVerifyUpload(w http.ResponseWriter, r *http.Request) {
	h, n, ok := s.hashUpload(w, r)
	if !ok {
		return
	}
	rec, err := s.lookup(r.Context(), h)
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not reach the blockchain, please retry")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bytes": n, "record": rec})
}

// GET /v1/stats: total documents notarized (cached for 30 seconds).
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if time.Since(s.statsTime) > 30*time.Second {
		ctx, cancel := context.WithTimeout(r.Context(), s.cfg.ChainTimeout)
		defer cancel()
		s.Metrics.ChainCalls.Add(1)
		n, err := s.chain.TotalNotarized(ctx)
		if err != nil {
			s.Metrics.ChainErrors.Add(1)
			s.log.Warn("stats lookup failed", "err", err)
			writeError(w, http.StatusBadGateway, "could not reach the blockchain, please retry")
			return
		}
		s.statsVal, s.statsTime = n, time.Now()
	}
	writeJSON(w, http.StatusOK, map[string]any{"total_notarized": s.statsVal, "as_of": s.statsTime.UTC()})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int64{
		"requests":     s.Metrics.Requests.Load(),
		"cache_hits":   s.Metrics.CacheHits.Load(),
		"chain_calls":  s.Metrics.ChainCalls.Load(),
		"chain_errors": s.Metrics.ChainErrors.Load(),
		"bytes_hashed": s.Metrics.BytesHashed.Load(),
		"cached":       int64(s.records.Len()),
	})
}

// lookup answers from the cache when it can. Concurrent requests for the same
// uncached hash share one RPC call instead of each hitting the node.
func (s *Server) lookup(ctx context.Context, h string) (chain.Record, error) {
	if rec, ok := s.records.Get(h); ok {
		s.Metrics.CacheHits.Add(1)
		return rec, nil
	}
	v, err := s.flight.Do(h, func() (any, error) {
		// Detached from the first caller's context so one client hanging up
		// doesn't cancel the lookup for everyone waiting on it.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.ChainTimeout)
		defer cancel()
		s.Metrics.ChainCalls.Add(1)
		rec, err := s.chain.Verify(cctx, h)
		if err != nil {
			s.Metrics.ChainErrors.Add(1)
			s.log.Warn("chain lookup failed", "hash", h, "err", err)
			return nil, err
		}
		ttl := s.cfg.NotFoundTTL
		if rec.Exists {
			ttl = s.cfg.FoundTTL
		}
		s.records.Set(h, rec, ttl)
		return rec, nil
	})
	if err != nil {
		return chain.Record{}, err
	}
	return v.(chain.Record), nil
}

// hashUpload streams the request body (raw, or the "file" field of a
// multipart form) through SHA-256. Nothing is written to disk or kept in memory.
func (s *Server) hashUpload(w http.ResponseWriter, r *http.Request) (string, int64, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes)
	var src io.Reader = r.Body

	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		mr, err := r.MultipartReader()
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad multipart body")
			return "", 0, false
		}
		for {
			part, err := mr.NextPart()
			if err != nil {
				writeError(w, http.StatusBadRequest, `send the file in a form field named "file"`)
				return "", 0, false
			}
			if part.FormName() == "file" {
				src = part
				break
			}
		}
	}

	sum := sha256.New()
	n, err := io.Copy(sum, src)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "file is too large")
		} else {
			writeError(w, http.StatusBadRequest, "could not read the upload")
		}
		return "", 0, false
	}
	if n == 0 {
		writeError(w, http.StatusBadRequest, "the upload is empty")
		return "", 0, false
	}
	s.Metrics.BytesHashed.Add(n)
	return "0x" + hex.EncodeToString(sum.Sum(nil)), n, true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// group de-duplicates concurrent calls with the same key (a minimal
// version of golang.org/x/sync/singleflight, kept here to stay dependency-free).
type group struct {
	mu sync.Mutex
	m  map[string]*call
}

type call struct {
	wg  sync.WaitGroup
	val any
	err error
}

func (g *group) Do(key string, fn func() (any, error)) (any, error) {
	g.mu.Lock()
	if g.m == nil {
		g.m = map[string]*call{}
	}
	if c, ok := g.m[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err
	}
	c := &call{}
	c.wg.Add(1)
	g.m[key] = c
	g.mu.Unlock()

	c.val, c.err = fn()
	c.wg.Done()

	g.mu.Lock()
	delete(g.m, key)
	g.mu.Unlock()
	return c.val, c.err
}
