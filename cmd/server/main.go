// Command server runs the notary-verify HTTP API.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Ahmeds168/notary-verify-go/internal/api"
	"github.com/Ahmeds168/notary-verify-go/internal/chain"
	"github.com/Ahmeds168/notary-verify-go/internal/ratelimit"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envFloat(key string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(key), 64); err == nil && v > 0 {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	rpcURL := env("RPC_URL", "https://ethereum-sepolia-rpc.publicnode.com")
	contract := env("CONTRACT_ADDRESS", "0x2c6008c33958949E69019797E39C572BB84f6589")
	addr := ":" + env("PORT", "8080")

	// On Vercel, requests come through its proxy (so the client IP is in
	// X-Forwarded-For) and bodies are capped at 4.5 MB.
	onVercel := os.Getenv("VERCEL") == "1"
	maxMB := envFloat("MAX_UPLOAD_MB", 50)
	if onVercel {
		maxMB = 4
	}

	client := chain.New(rpcURL, contract, &http.Client{Timeout: 10 * time.Second})
	srv := api.New(api.Config{MaxUploadBytes: int64(maxMB) << 20}, client, log)
	lim := ratelimit.New(envFloat("RATE_PER_SEC", 5), int(envFloat("RATE_BURST", 20)))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(homePage))
	})
	mux.Handle("/", srv.Routes())

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Wrap(mux, lim, onVercel || os.Getenv("TRUST_PROXY") == "1"),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       2 * time.Minute, // large uploads on slow connections
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Forget idle rate-limit buckets once a minute.
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				lim.Cleanup()
			}
		}
	}()

	go func() {
		log.Info("listening", "addr", addr, "contract", contract)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	log.Info("shutting down, finishing in-flight requests")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown", "err", err)
	}
}

// homePage is a small upload form for trying the API in a browser.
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
<pre id="out">Pick a file to see whether it was notarized.</pre>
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
