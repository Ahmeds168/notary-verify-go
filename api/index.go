// Package handler is the Vercel serverless entry point. Vercel's Go runtime
// calls Handler for every request; locally and in Docker, cmd/server runs the
// same routes as a normal long-running server.
package handler

import (
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Ahmeds168/notary-verify-go/internal/api"
	"github.com/Ahmeds168/notary-verify-go/internal/chain"
	"github.com/Ahmeds168/notary-verify-go/internal/ratelimit"
)

var (
	once sync.Once
	app  http.Handler
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// build runs once per warm function instance, so the cache, rate limiter and
// single-flight group are reused across requests that land on it.
func build() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	client := chain.New(
		env("RPC_URL", "https://ethereum-sepolia-rpc.publicnode.com"),
		env("CONTRACT_ADDRESS", "0x2c6008c33958949E69019797E39C572BB84f6589"),
		&http.Client{Timeout: 8 * time.Second},
	)
	// Vercel caps request bodies at 4.5 MB, so uploads are limited to 4 MB here.
	srv := api.New(api.Config{MaxUploadBytes: 4 << 20}, client, log)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(homePage))
	})
	mux.Handle("/", srv.Routes())
	// Behind Vercel's proxy the real client IP is in X-Forwarded-For.
	app = srv.Wrap(mux, ratelimit.New(5, 20), true)
}

// Handler serves every request (vercel.json rewrites all paths here).
func Handler(w http.ResponseWriter, r *http.Request) {
	once.Do(build)
	// Requests arrive as /api/index?path=...; restore the original path.
	if p := r.URL.Query().Get("path"); p != "" || strings.HasPrefix(r.URL.Path, "/api/index") {
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		r.URL.Path = p
		q := r.URL.Query()
		q.Del("path")
		r.URL.RawQuery = q.Encode()
	}
	app.ServeHTTP(w, r)
}

const homePage = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>notary-verify-go</title>
<style>body{font:16px/1.6 system-ui,sans-serif;max-width:720px;margin:40px auto;padding:0 20px;color:#1b1b1f}
code{background:#f1f2f4;padding:2px 6px;border-radius:6px}pre{background:#f1f2f4;padding:12px;border-radius:10px;overflow:auto}
form{border:1px solid #ddd;border-radius:12px;padding:16px;margin:20px 0}button{font:inherit;padding:8px 16px;border-radius:8px;border:0;background:#2563eb;color:#fff;cursor:pointer}
#out{white-space:pre-wrap}</style></head><body>
<h1>notary-verify-go</h1>
<p>A Go service that checks whether a file was notarized by the
<a href="https://doc-notary.com">Doc Notary</a> smart contract on Ethereum Sepolia.
The file is hashed as it streams in and is never stored.
<a href="https://github.com/Ahmeds168/notary-verify-go">Source on GitHub</a>.</p>
<form id="f"><input type="file" name="file" required> <button>Verify file</button></form>
<pre id="out">Pick a file (up to 4 MB) to see whether it was notarized.</pre>
<h2>API</h2>
<ul>
<li><code>GET /v1/records/{sha256}</code>: look up a hash</li>
<li><code>POST /v1/verify</code>: upload a file (multipart field <code>file</code>)</li>
<li><code>POST /v1/hash</code>: SHA-256 of an upload</li>
<li><code>GET /v1/stats</code>: <a href="/v1/stats">total documents notarized</a></li>
<li><code>GET /healthz</code>, <code>GET /metrics</code></li>
</ul>
<script>
document.getElementById('f').onsubmit=async e=>{e.preventDefault();const o=document.getElementById('out');o.textContent='Checking...';
try{const r=await fetch('/v1/verify',{method:'POST',body:new FormData(e.target)});o.textContent=JSON.stringify(await r.json(),null,2)}catch(err){o.textContent='Error: '+err}};
</script></body></html>`
