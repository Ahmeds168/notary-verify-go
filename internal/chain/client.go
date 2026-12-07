// Package chain reads the DocumentNotary smart contract over Ethereum JSON-RPC.
//
// It uses only the standard library: the two calls this service needs are
// encoded and decoded by hand, which keeps the binary small and the ABI
// handling easy to read and test.
package chain

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Function selectors: the first 4 bytes of keccak256 of each signature.
const (
	selectorVerify         = "75e36616" // verify(bytes32)
	selectorTotalNotarized = "f5a45b7f" // totalNotarized()
)

// ErrBadHash is returned when a hash is not 32 bytes of hex.
var ErrBadHash = errors.New("hash must be 64 hex characters (SHA-256), optionally prefixed with 0x")

// Record is what the contract stores for a notarized document.
type Record struct {
	Hash      string     `json:"hash"`
	Exists    bool       `json:"exists"`
	Submitter string     `json:"submitter,omitempty"`
	Timestamp *time.Time `json:"timestamp,omitempty"`
	Label     string     `json:"label,omitempty"`
}

// Client talks to one contract through one RPC endpoint.
type Client struct {
	rpcURL   string
	contract string
	http     *http.Client
	nextID   atomic.Uint64
}

// New returns a client. The http.Client should carry a timeout.
func New(rpcURL, contract string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{rpcURL: rpcURL, contract: strings.ToLower(contract), http: hc}
}

// NormalizeHash checks a hex hash and returns it as lowercase 0x-prefixed hex.
func NormalizeHash(h string) (string, error) {
	h = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(h)), "0x")
	if len(h) != 64 {
		return "", ErrBadHash
	}
	if _, err := hex.DecodeString(h); err != nil {
		return "", ErrBadHash
	}
	return "0x" + h, nil
}

// Verify calls verify(bytes32) and decodes the record.
func (c *Client) Verify(ctx context.Context, hash string) (Record, error) {
	h, err := NormalizeHash(hash)
	if err != nil {
		return Record{}, err
	}
	out, err := c.call(ctx, "0x"+selectorVerify+h[2:])
	if err != nil {
		return Record{}, err
	}
	rec, err := DecodeVerify(out)
	if err != nil {
		return Record{}, err
	}
	rec.Hash = h
	return rec, nil
}

// TotalNotarized returns the contract's document counter.
func (c *Client) TotalNotarized(ctx context.Context) (uint64, error) {
	out, err := c.call(ctx, "0x"+selectorTotalNotarized)
	if err != nil {
		return 0, err
	}
	if len(out) < 32 {
		return 0, fmt.Errorf("short response: %d bytes", len(out))
	}
	n := new(big.Int).SetBytes(out[:32])
	if !n.IsUint64() {
		return 0, errors.New("counter does not fit in uint64")
	}
	return n.Uint64(), nil
}

func (c *Client) call(ctx context.Context, data string) ([]byte, error) {
	var res string
	params := []any{map[string]string{"to": c.contract, "data": data}, "latest"}
	if err := c.rpc(ctx, "eth_call", params, &res); err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimPrefix(res, "0x"))
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

func (c *Client) rpc(ctx context.Context, method string, params any, out any) error {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": c.nextID.Add(1), "method": method, "params": params,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.rpcURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("rpc %s: %w", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("rpc %s: http %d: %s", method, resp.StatusCode, bytes.TrimSpace(b))
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&env); err != nil {
		return fmt.Errorf("rpc %s: decode: %w", method, err)
	}
	if env.Error != nil {
		return env.Error
	}
	return json.Unmarshal(env.Result, out)
}

// DecodeVerify decodes the ABI-encoded return value of
// verify(bytes32) -> (address submitter, uint256 timestamp, string label, bool exists).
//
// Layout: four 32-byte head words (address, uint256, offset of the string, bool),
// then at the offset a 32-byte length followed by the UTF-8 bytes, padded to 32.
func DecodeVerify(b []byte) (Record, error) {
	if len(b) < 4*32 {
		return Record{}, fmt.Errorf("verify: short response (%d bytes)", len(b))
	}
	word := func(i int) []byte { return b[i*32 : (i+1)*32] }

	var r Record
	r.Exists = new(big.Int).SetBytes(word(3)).Sign() != 0
	if !r.Exists {
		return r, nil
	}
	r.Submitter = "0x" + hex.EncodeToString(word(0)[12:])
	ts := new(big.Int).SetBytes(word(1))
	if !ts.IsInt64() {
		return Record{}, errors.New("verify: timestamp out of range")
	}
	t := time.Unix(ts.Int64(), 0).UTC()
	r.Timestamp = &t

	off := new(big.Int).SetBytes(word(2))
	if !off.IsInt64() || off.Int64()+32 > int64(len(b)) {
		return Record{}, errors.New("verify: bad string offset")
	}
	o := int(off.Int64())
	n := new(big.Int).SetBytes(b[o : o+32])
	if !n.IsInt64() || int64(o+32)+n.Int64() > int64(len(b)) {
		return Record{}, errors.New("verify: bad string length")
	}
	r.Label = string(b[o+32 : o+32+int(n.Int64())])
	return r, nil
}
