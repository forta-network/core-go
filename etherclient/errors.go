package etherclient

import (
	"context"
	"errors"
	"strings"

	"github.com/cenkalti/backoff"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/sirupsen/logrus"
)

// any non-retriable failure errors can be listed here
var permanentErrors = []string{
	"method not found",
	"hash is not currently canonical",
	//"unknown block",
	"unable to complete request at this time",
	"503 service unavailable",
	"trace_block is not available",
	"invalid host",
	"receipt was empty",
}

// JSON-RPC error codes that say the call itself is wrong, whatever the message is.
const (
	errCodeTransactionRejected = -32003
	errCodeInvalidParams       = -32602
)

// refusedTraceCallErrors are the messages of a node that refuses to simulate a
// transaction. Many nodes send them with the generic code -32000, which they also
// use for errors that a retry can fix, such as "header not found".
var refusedTraceCallErrors = []string{
	"execution reverted",
	"insufficient funds",
	"intrinsic gas too low",
	"insufficient gas for floor data gas cost",
	"max initcode size exceeded",
	"max fee per gas less than block base fee",
	"max fee per blob gas", // "... too low" or "... less than block blob gas fee"
	"blob transaction missing blob hashes",
	"blob transaction has too many blobs",
	"blob transaction of type create",
	"invalid hash version", // a blob hash
	"eip-7702 transaction with empty auth list",
	"must have at least one authorization", // the same, erigon
	"eip-7702 transaction cannot be used to create contract",
	"contract creation not allowed with type4", // the same, erigon
	// The node crashes on the fields of the transaction, e.g. a blob hash without a fee cap.
	"method handler crashed", // erigon
	"tracing panicked",       // arbitrum
}

// isRefusedTraceCall tells if the node answered that it cannot simulate the
// transaction. The answer is the same on every try. Everything else is not a
// refusal: a transport error, an HTTP error, and a JSON-RPC error about the state
// of the node, such as a block it does not have yet or a timeout.
func isRefusedTraceCall(err error) bool {
	var rpcErr rpc.Error
	if !errors.As(err, &rpcErr) {
		return false
	}
	switch rpcErr.ErrorCode() {
	case errCodeTransactionRejected, errCodeInvalidParams:
		return true
	}
	msg := strings.ToLower(rpcErr.Error())
	for _, refused := range refusedTraceCallErrors {
		if strings.Contains(msg, refused) {
			return true
		}
	}
	return false
}

func isPermanentError(err error) bool {
	if err == nil {
		return false
	}
	for _, pe := range permanentErrors {
		if strings.Contains(strings.ToLower(err.Error()), pe) {
			return true
		}
	}
	return false
}

// handleRetryErr stops the retries of an error that is permanent for every method, or
// for this one according to the optional isPermanent.
func handleRetryErr(ctx context.Context, method string, err error, isPermanent func(error) bool) error {
	if err == nil {
		return nil
	}
	logger := logrus.NewEntry(logrus.StandardLogger())
	if len(method) > 0 {
		logger = logger.WithField("method", method)
	}
	if isPermanentError(err) || (isPermanent != nil && isPermanent(err)) {
		logger.WithError(err).Error("backoff permanent error")
		return backoff.Permanent(err)
	}
	if ctx.Err() != nil {
		logger.WithError(ctx.Err()).Error("context err")
		return backoff.Permanent(ctx.Err())
	}
	logger.WithError(err).Warn("failed...retrying")
	return err
}
