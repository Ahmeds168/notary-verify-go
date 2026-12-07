# notary-verify-go

[![CI](https://github.com/Ahmeds168/notary-verify-go/actions/workflows/ci.yml/badge.svg)](https://github.com/Ahmeds168/notary-verify-go/actions/workflows/ci.yml)

A small Go HTTP service that checks whether a file was notarized on the blockchain.

Send it a file (or a SHA-256 hash) and it tells you whether that exact file was recorded by the
[Doc Notary](https://doc-notary.com) smart contract on Ethereum Sepolia, who recorded it and when.
The file is hashed as it streams in and is never stored.

It's a companion service to my Doc Notary project, written in Go as a focused, production-style
service: **standard library only**, no external dependencies.

## API

| Method | Path | What it does |
|---|---|---|
| `GET` | `/v1/records/{hash}` | Look up a SHA-256 hash on-chain |
| `POST` | `/v1/verify` | Upload a file (raw body or multipart field `file`), hash it, look it up |
| `POST` | `/v1/hash` | Return the SHA-256 of an upload, without a chain lookup |
| `GET` | `/v1/stats` | Total documents notarized (cached 30 s) |
| `GET` | `/healthz` | Liveness check (never rate limited) |
| `GET` | `/metrics` | Request, cache and chain-call counters |

```bash
curl -F file=@contract.pdf http://localhost:8080/v1/verify
```
Example response:
```json
{"bytes":48213,"record":{"hash":"0x5891…be03","exists":true,
 "submitter":"0x6b1e…","timestamp":"2026-11-05T09:12:44Z","label":"contract.pdf"}}
```

## Run it

```bash
go run ./cmd/server                      # listens on :8080
docker build -t notary-verify . && docker run -p 8080:8080 notary-verify
```

It also runs on **Vercel** with no config: Vercel's Go preset builds `cmd/server` and runs it on `$PORT`.
On Vercel, uploads are capped at 4 MB (Vercel's request-body limit), and the cache and rate limiter live
per running instance. Opening `/` in a browser shows a small upload form.

| Variable | Default |
|---|---|
| `PORT` | `8080` |
| `RPC_URL` | `https://ethereum-sepolia-rpc.publicnode.com` |
| `CONTRACT_ADDRESS` | `0x2c6008c33958949E69019797E39C572BB84f6589` |
| `MAX_UPLOAD_MB` | `50` |
| `RATE_PER_SEC` / `RATE_BURST` | `5` / `20` per client IP |
| `TRUST_PROXY` | unset. Set to `1` behind a load balancer to rate-limit by `X-Forwarded-For` |

## How it works

```
client ──► middleware (recover → request ID + log → per-IP rate limit)
              │
              ├─ /v1/hash, /v1/verify: stream body → SHA-256 (MaxBytesReader caps size)
              │
              └─ lookup(hash)
                   ├─ cache hit? → answer
                   └─ miss → single-flight group → eth_call verify(bytes32) → decode ABI → cache
```

- **`internal/chain`**: JSON-RPC client. Encodes `verify(bytes32)` and decodes the
  `(address, uint256, string, bool)` result by hand, with bounds checks on every offset and length.
- **`internal/cache`**: generic, size-capped TTL cache (`Cache[K, V]`) with an RWMutex.
- **`internal/ratelimit`**: token bucket per client IP, with periodic cleanup of idle buckets.
- **`internal/api`**: handlers, middleware and a minimal single-flight group.
- **`cmd/server`**: configuration, timeouts and graceful shutdown on SIGTERM.

## Design decisions

- **Two cache lifetimes.** A notarized record can never change on-chain, so hits are cached for 24 hours.
  "Not notarized" can become true a minute later, so misses are cached for 15 seconds only.
  Chain errors are never cached.
- **Single-flight lookups.** If 50 requests arrive at once for the same uncached hash, the node gets
  one `eth_call`, not 50 (covered by `TestConcurrentLookupsShareOneCall`). The shared call is detached
  from the first caller's context, so one client disconnecting doesn't fail the others.
- **Streaming hashes.** Uploads go straight through `sha256` with `io.Copy`, so a 50 MB file uses a few KB
  of memory. Hashing runs at roughly 1 GB/s on a CI runner (`BenchmarkHash1MB`).
- **No dependencies.** The project needs one contract call, so a full Ethereum SDK would add far more
  than it saves. The trade-off is hand-written ABI code, which is why it has the most tests.
- **Safe defaults.** Strict server timeouts, a body-size cap, `X-Forwarded-For` trusted only when
  configured, and a distroless, non-root container image.

## Testing

```bash
go test -race ./...                                       # unit + handler tests
NOTARY_LIVE=1 go test -run TestLiveSepolia -v ./internal/chain   # against the real contract
go test -run x -bench . ./internal/api                    # hashing throughput
```

CI runs formatting, `go vet`, the race-enabled tests, the live Sepolia test, the benchmark and a Docker build
on every push.

## What I'd change next

- Replace the public RPC endpoint with two providers and fail over between them, since a single free node
  is the weakest link.
- Move the cache to Redis if the service ever runs as several instances, so they share hits.
- Export Prometheus metrics with latency histograms instead of plain counters.
- Index `DocumentNotarized` events into a database to answer "everything this address notarized" without
  calling the node each time.

## Related

- [Doc Notary](https://doc-notary.com): the full product (React frontend, Node.js backend, Solidity contract)
- Contract on Sepolia: [`0x2c60…6589`](https://sepolia.etherscan.io/address/0x2c6008c33958949E69019797E39C572BB84f6589)

MIT licensed. Built by [Syed Ahmed Ali Shah](https://ahmedalishah.vercel.app).
