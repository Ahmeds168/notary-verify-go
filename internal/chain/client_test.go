package chain

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// encodeVerify builds the ABI encoding the contract returns, so tests can feed
// the decoder exactly what a node would send.
func encodeVerify(submitter string, ts int64, label string, exists bool) []byte {
	pad := func(b []byte) []byte { out := make([]byte, 32); copy(out[32-len(b):], b); return out }
	addr, _ := hex.DecodeString(strings.TrimPrefix(submitter, "0x"))
	var out []byte
	out = append(out, pad(addr)...)
	out = append(out, pad(big.NewInt(ts).Bytes())...)
	out = append(out, pad(big.NewInt(128).Bytes())...) // string starts after the 4 head words
	if exists {
		out = append(out, pad([]byte{1})...)
	} else {
		out = append(out, make([]byte, 32)...)
	}
	out = append(out, pad(big.NewInt(int64(len(label))).Bytes())...)
	data := []byte(label)
	for len(data)%32 != 0 || len(data) == 0 {
		data = append(data, 0)
	}
	return append(out, data...)
}

func TestNormalizeHash(t *testing.T) {
	good := strings.Repeat("ab", 32)
	for _, in := range []string{good, "0x" + good, " 0X" + strings.ToUpper(good) + " "} {
		got, err := NormalizeHash(in)
		if err != nil || got != "0x"+good {
			t.Errorf("NormalizeHash(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0x12", strings.Repeat("zz", 32), good + "00"} {
		if _, err := NormalizeHash(in); err == nil {
			t.Errorf("NormalizeHash(%q) should fail", in)
		}
	}
}

func TestDecodeVerify(t *testing.T) {
	sub := "0x00000000000000000000000000000000000000aa"
	rec, err := DecodeVerify(encodeVerify(sub, 1730800000, "contract.pdf", true))
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Exists || rec.Submitter != sub || rec.Label != "contract.pdf" ||
		rec.Timestamp == nil || !rec.Timestamp.Equal(time.Unix(1730800000, 0)) {
		t.Fatalf("unexpected record: %+v", rec)
	}

	// A long label spans several 32-byte words.
	long := strings.Repeat("x", 70)
	rec, err = DecodeVerify(encodeVerify(sub, 1, long, true))
	if err != nil || rec.Label != long {
		t.Fatalf("long label: %q, %v", rec.Label, err)
	}

	rec, err = DecodeVerify(encodeVerify("0x"+strings.Repeat("0", 40), 0, "", false))
	if err != nil || rec.Exists || rec.Timestamp != nil {
		t.Fatalf("missing record should decode as not existing: %+v %v", rec, err)
	}
}

func TestDecodeVerifyRejectsBadInput(t *testing.T) {
	if _, err := DecodeVerify(make([]byte, 64)); err == nil {
		t.Error("short input should fail")
	}
	b := encodeVerify("0x"+strings.Repeat("11", 20), 5, "hi", true)
	b[2*32+31] = 0xff // string offset now points past the end
	if _, err := DecodeVerify(b); err == nil {
		t.Error("bad offset should fail")
	}
}

func TestVerifyOverRPC(t *testing.T) {
	sub := "0x" + strings.Repeat("12", 20)
	var gotData string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
			Params []json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var call struct{ Data string }
		_ = json.Unmarshal(req.Params[0], &call)
		gotData = call.Data
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": 1,
			"result": "0x" + hex.EncodeToString(encodeVerify(sub, 1700000000, "a.txt", true)),
		})
	}))
	defer srv.Close()

	c := New(srv.URL, "0xContract", srv.Client())
	h := strings.Repeat("cd", 32)
	rec, err := c.Verify(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	if gotData != "0x"+selectorVerify+h {
		t.Errorf("call data = %s", gotData)
	}
	if rec.Hash != "0x"+h || rec.Submitter != sub || rec.Label != "a.txt" {
		t.Errorf("record = %+v", rec)
	}
}

func TestRPCErrorIsReturned(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"execution reverted"}}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL, "0x1", srv.Client()).TotalNotarized(context.Background())
	if err == nil || !strings.Contains(err.Error(), "execution reverted") {
		t.Fatalf("want rpc error, got %v", err)
	}
}

// TestLiveSepolia checks the real Doc Notary contract. It runs only when
// NOTARY_LIVE=1 (CI sets it), because it needs internet access.
func TestLiveSepolia(t *testing.T) {
	if os.Getenv("NOTARY_LIVE") != "1" {
		t.Skip("set NOTARY_LIVE=1 to run against Sepolia")
	}
	rpc := os.Getenv("RPC_URL")
	if rpc == "" {
		rpc = "https://ethereum-sepolia-rpc.publicnode.com"
	}
	c := New(rpc, "0x2c6008c33958949E69019797E39C572BB84f6589", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	total, err := c.TotalNotarized(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 {
		t.Fatal("expected at least one notarized document")
	}
	t.Logf("documents notarized on Sepolia: %d", total)

	// A random hash must come back as not notarized.
	rec, err := c.Verify(ctx, strings.Repeat("f0", 32))
	if err != nil || rec.Exists {
		t.Fatalf("random hash: %+v %v", rec, err)
	}
}
