package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ahmeds168/notary-verify-go/internal/chain"
	"github.com/Ahmeds168/notary-verify-go/internal/ratelimit"
)

type fakeChain struct {
	known map[string]chain.Record
	calls atomic.Int64
	delay time.Duration
	fail  bool
}

func (f *fakeChain) Verify(ctx context.Context, h string) (chain.Record, error) {
	f.calls.Add(1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	if f.fail {
		return chain.Record{}, errors.New("node down")
	}
	if r, ok := f.known[h]; ok {
		return r, nil
	}
	return chain.Record{Hash: h}, nil
}

func (f *fakeChain) TotalNotarized(ctx context.Context) (uint64, error) { return 42, nil }

func sha(s string) string { b := sha256.Sum256([]byte(s)); return "0x" + hex.EncodeToString(b[:]) }

func newTestServer(fc *fakeChain) (*Server, http.Handler) {
	s := New(Config{MaxUploadBytes: 1024}, fc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return s, s.Wrap(s.Routes(), nil, false)
}

func do(h http.Handler, req *http.Request) (*httptest.ResponseRecorder, map[string]any) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

func TestRecordFoundAndCached(t *testing.T) {
	h := sha("hello")
	fc := &fakeChain{known: map[string]chain.Record{h: {Hash: h, Exists: true, Label: "hello.txt"}}}
	s, srv := newTestServer(fc)

	for i := 0; i < 3; i++ {
		rec, body := do(srv, httptest.NewRequest("GET", "/v1/records/"+strings.TrimPrefix(h, "0x"), nil))
		if rec.Code != 200 || body["exists"] != true || body["label"] != "hello.txt" {
			t.Fatalf("got %d %v", rec.Code, body)
		}
	}
	if fc.calls.Load() != 1 || s.Metrics.CacheHits.Load() != 2 {
		t.Fatalf("chain calls=%d cache hits=%d, want 1 and 2", fc.calls.Load(), s.Metrics.CacheHits.Load())
	}
}

func TestBadHashIs400(t *testing.T) {
	_, srv := newTestServer(&fakeChain{})
	rec, _ := do(srv, httptest.NewRequest("GET", "/v1/records/not-a-hash", nil))
	if rec.Code != 400 {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestHashRawBody(t *testing.T) {
	_, srv := newTestServer(&fakeChain{})
	rec, body := do(srv, httptest.NewRequest("POST", "/v1/hash", strings.NewReader("hello")))
	if rec.Code != 200 || body["hash"] != sha("hello") || body["bytes"] != float64(5) {
		t.Fatalf("got %d %v", rec.Code, body)
	}
}

func TestVerifyMultipartUpload(t *testing.T) {
	h := sha("signed contract")
	_, srv := newTestServer(&fakeChain{known: map[string]chain.Record{h: {Hash: h, Exists: true}}})

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("note", "ignored")
	fw, _ := mw.CreateFormFile("file", "contract.pdf")
	_, _ = fw.Write([]byte("signed contract"))
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/v1/verify", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	rec, body := do(srv, req)
	r, _ := body["record"].(map[string]any)
	if rec.Code != 200 || r["exists"] != true || r["hash"] != h {
		t.Fatalf("got %d %v", rec.Code, body)
	}
}

func TestUploadLimits(t *testing.T) {
	_, srv := newTestServer(&fakeChain{})
	if rec, _ := do(srv, httptest.NewRequest("POST", "/v1/hash", strings.NewReader(strings.Repeat("x", 2000)))); rec.Code != 413 {
		t.Errorf("too large: code = %d", rec.Code)
	}
	if rec, _ := do(srv, httptest.NewRequest("POST", "/v1/hash", strings.NewReader(""))); rec.Code != 400 {
		t.Errorf("empty: code = %d", rec.Code)
	}
}

func TestChainErrorIs502AndNotCached(t *testing.T) {
	fc := &fakeChain{fail: true}
	_, srv := newTestServer(fc)
	path := "/v1/records/" + strings.Repeat("ab", 32)
	if rec, _ := do(srv, httptest.NewRequest("GET", path, nil)); rec.Code != 502 {
		t.Fatalf("code = %d", rec.Code)
	}
	fc.fail = false
	if rec, _ := do(srv, httptest.NewRequest("GET", path, nil)); rec.Code != 200 {
		t.Fatalf("after recovery code = %d", rec.Code)
	}
}

// Many simultaneous requests for one uncached hash should cost one RPC call.
func TestConcurrentLookupsShareOneCall(t *testing.T) {
	fc := &fakeChain{delay: 50 * time.Millisecond}
	_, srv := newTestServer(fc)
	path := "/v1/records/" + strings.Repeat("cd", 32)

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rec, _ := do(srv, httptest.NewRequest("GET", path, nil)); rec.Code != 200 {
				t.Errorf("code = %d", rec.Code)
			}
		}()
	}
	wg.Wait()
	if fc.calls.Load() != 1 {
		t.Fatalf("chain calls = %d, want 1", fc.calls.Load())
	}
}

func TestRateLimit(t *testing.T) {
	s := New(Config{}, &fakeChain{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := s.Wrap(s.Routes(), ratelimit.New(1, 2), false)
	codes := []int{}
	for i := 0; i < 3; i++ {
		rec, _ := do(srv, httptest.NewRequest("GET", "/v1/stats", nil))
		codes = append(codes, rec.Code)
	}
	if codes[0] != 200 || codes[1] != 200 || codes[2] != 429 {
		t.Fatalf("codes = %v", codes)
	}
	if rec, _ := do(srv, httptest.NewRequest("GET", "/healthz", nil)); rec.Code != 200 {
		t.Fatal("health checks are never rate limited")
	}
}

func TestRequestIDAndStats(t *testing.T) {
	_, srv := newTestServer(&fakeChain{})
	rec, body := do(srv, httptest.NewRequest("GET", "/v1/stats", nil))
	if rec.Header().Get("X-Request-ID") == "" || body["total_notarized"] != float64(42) {
		t.Fatalf("got %v %v", rec.Header(), body)
	}
}

func BenchmarkHash1MB(b *testing.B) {
	s, srv := newTestServer(&fakeChain{})
	s.cfg.MaxUploadBytes = 2 << 20
	data := bytes.Repeat([]byte("a"), 1<<20)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/hash", bytes.NewReader(data)))
		if rec.Code != 200 {
			b.Fatal(rec.Code)
		}
	}
}
