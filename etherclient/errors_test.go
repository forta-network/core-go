package etherclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"
)

const testTrace = `{"type":"CALL"}`

// newFailOnceClient returns a client of a server that answers the first request with
// fail and every later one with a trace, and the number of requests the server got.
func newFailOnceClient(t *testing.T, fail func(w http.ResponseWriter, id json.RawMessage)) (*etherClient, *atomic.Int32) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if requests.Add(1) == 1 {
			fail(w, req.ID)
			return
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, testTrace)
	}))
	t.Cleanup(srv.Close)

	client, err := DialContext(context.Background(), srv.URL)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	client.SetRetryInterval(10 * time.Millisecond)
	return client, &requests
}

// jsonRPCError answers a request with a JSON-RPC error.
func jsonRPCError(status, code int, message string) func(http.ResponseWriter, json.RawMessage) {
	return func(w http.ResponseWriter, id json.RawMessage) {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q}}`, id, code, message)
	}
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestDebugTraceCall_RefusedCallIsNotRetried(t *testing.T) {
	tests := []struct {
		name    string
		code    int
		message string
	}{
		{"rejected code, unknown message", -32003, "some new rule"},
		{"invalid params code, unknown message", -32602, "invalid argument 0: hex string has length 2, want 40 for common.Address"},
		{"insufficient funds", -32000, "tracing failed: insufficient funds for gas * price + value: address 0xf1 have 0 want 1"},
		{"blob fee cap, geth and reth", -32000, "max fee per blob gas less than block blob gas fee"},
		{"blob fee cap, erigon", -32000, "tracing failed: max fee per blob gas too low: address 0xf1, maxFeePerBlobGas: 1 < blobGasPrice: 2"},
		{"upper case message", -32000, "EIP-7702 transaction with empty auth list"},
		{"revert", 3, "execution reverted: paused"},
		{"blob hash version, arbitrum", -32000, "tracing failed: blob 0 has invalid hash version"},
		{"set code without authorizations, erigon", -32000, "tracing failed: SetCode transaction must have at least one authorization"},
		{"set code that creates a contract, erigon", -32000, "tracing failed: contract creation not allowed with type4 txs"},
		{"crash, erigon", -32000, "method handler crashed"},
		{"crash, arbitrum", -32000, "tracing panicked: runtime error: invalid memory address or nil pointer dereference"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := require.New(t)
			client, requests := newFailOnceClient(t, jsonRPCError(http.StatusOK, tt.code, tt.message))

			var result json.RawMessage
			err := client.DebugTraceCall(testContext(t), &TraceCallTransaction{}, "latest", TraceCallConfig{}, &result)

			// A second request would succeed.
			r.Equal(int32(1), requests.Load())
			var rpcErr rpc.Error
			r.ErrorAs(err, &rpcErr)
			r.Equal(tt.code, rpcErr.ErrorCode())
			r.Equal(tt.message, rpcErr.Error())
		})
	}
}

func TestDebugTraceCall_OtherFailuresAreRetried(t *testing.T) {
	tests := []struct {
		name string
		fail func(w http.ResponseWriter, id json.RawMessage)
	}{
		{"connection closed without an answer", func(http.ResponseWriter, json.RawMessage) { panic(http.ErrAbortHandler) }},
		{"HTTP 502", func(w http.ResponseWriter, _ json.RawMessage) { w.WriteHeader(http.StatusBadGateway) }},
		{"refusal text in an HTTP 500", jsonRPCError(http.StatusInternalServerError, -32000, "insufficient funds")},
		{"header not found", jsonRPCError(http.StatusOK, -32000, "header not found")},
		{"block not found", jsonRPCError(http.StatusOK, -32014, "block #1000000000 not found")},
		{"execution timeout", jsonRPCError(http.StatusOK, -32015, "execution timeout")},
		{"request timed out", jsonRPCError(http.StatusOK, -32002, "request timed out")},
		{"rate limit", jsonRPCError(http.StatusOK, -32005, "limit exceeded")},
		{"internal error", jsonRPCError(http.StatusOK, -32603, "internal error")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := require.New(t)
			client, requests := newFailOnceClient(t, tt.fail)

			var result json.RawMessage
			err := client.DebugTraceCall(testContext(t), &TraceCallTransaction{}, "latest", TraceCallConfig{}, &result)

			r.NoError(err)
			r.Equal(int32(2), requests.Load())
			r.JSONEq(testTrace, string(result))
		})
	}
}

// The state of the node can make it refuse a transaction that is already mined, so
// another try can succeed.
func TestDebugTraceTransaction_RefusalIsRetried(t *testing.T) {
	r := require.New(t)
	client, requests := newFailOnceClient(t, jsonRPCError(http.StatusOK, -32003, "tracing failed: insufficient funds"))

	var result json.RawMessage
	err := client.DebugTraceTransaction(testContext(t), "0x01", TraceCallConfig{}, &result)

	r.NoError(err)
	r.Equal(int32(2), requests.Load())
	r.JSONEq(testTrace, string(result))
}
