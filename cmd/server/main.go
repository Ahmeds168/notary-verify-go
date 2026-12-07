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

	client := chain.New(rpcURL, contract, &http.Client{Timeout: 10 * time.Second})
	srv := api.New(api.Config{MaxUploadBytes: int64(envFloat("MAX_UPLOAD_MB", 50)) << 20}, client, log)
	lim := ratelimit.New(envFloat("RATE_PER_SEC", 5), int(envFloat("RATE_BURST", 20)))

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Wrap(srv.Routes(), lim, os.Getenv("TRUST_PROXY") == "1"),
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
