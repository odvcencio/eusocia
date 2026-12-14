package stdio

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	eusocia "github.com/odvcencio/eusocia"
)

// Handler is implemented by an out-of-process adapter binary. The host
// (Runner) speaks NDJSON MessageEnvelopes over the adapter's
// stdin/stdout; ServeStdio adapts a Handler to that wire protocol.
//
// Prepare reports readiness for the ABI version in the request. Invoke
// executes one node, may stream progress via emit, and returns the
// terminal result. Returning a non-nil error from Invoke is converted to
// an infra_error result unless the handler already supplied a status.
type Handler interface {
	Prepare(ctx context.Context, req eusocia.AdapterPrepareRequest) (eusocia.AdapterPrepareResponse, error)
	Invoke(ctx context.Context, req eusocia.AdapterInvokeRequest, emit func(eusocia.AdapterEvent)) (eusocia.AdapterResult, error)
}

// HandlerFuncs adapts plain functions to Handler. A nil PrepareFunc
// reports ready; a nil InvokeFunc reports infra_error.
type HandlerFuncs struct {
	PrepareFunc func(ctx context.Context, req eusocia.AdapterPrepareRequest) (eusocia.AdapterPrepareResponse, error)
	InvokeFunc  func(ctx context.Context, req eusocia.AdapterInvokeRequest, emit func(eusocia.AdapterEvent)) (eusocia.AdapterResult, error)
}

// Prepare implements Handler.
func (f HandlerFuncs) Prepare(ctx context.Context, req eusocia.AdapterPrepareRequest) (eusocia.AdapterPrepareResponse, error) {
	if f.PrepareFunc == nil {
		return eusocia.AdapterPrepareResponse{Ready: true}, nil
	}
	return f.PrepareFunc(ctx, req)
}

// Invoke implements Handler.
func (f HandlerFuncs) Invoke(ctx context.Context, req eusocia.AdapterInvokeRequest, emit func(eusocia.AdapterEvent)) (eusocia.AdapterResult, error) {
	if f.InvokeFunc == nil {
		return eusocia.AdapterResult{
			Status: eusocia.AdapterStatusInfraError,
			Error:  "adapter handler has no invoke function",
		}, nil
	}
	return f.InvokeFunc(ctx, req, emit)
}

// ServeStdio serves one Handler over NDJSON on r/w until EOF on r or ctx
// is cancelled. It is the whole adapter-side transport: read a
// `prepare` envelope, answer with a `prepare` envelope whose Payload is
// the AdapterPrepareResponse; read an `invoke` envelope, stream any
// `event` envelopes the handler emits, then answer with the terminal
// `result` envelope. Malformed input and unsupported message types are
// returned as errors; a clean EOF returns nil.
//
// ctx cancellation is honoured between messages and is passed to the
// handler; a reader blocked in Read eventually unblocks when its pipe
// is closed (in production the host kills the adapter process).
func ServeStdio(ctx context.Context, r io.Reader, w io.Writer, h Handler) error {
	if h == nil {
		return fmt.Errorf("eusocia stdio: serve: nil handler")
	}
	if r == nil || w == nil {
		return fmt.Errorf("eusocia stdio: serve: nil reader or writer")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var mu sync.Mutex
	writeEnv := func(env eusocia.MessageEnvelope) error {
		data, err := json.Marshal(env)
		if err != nil {
			return fmt.Errorf("eusocia stdio: serve: marshal %q message: %w", env.Type, err)
		}
		data = append(data, '\n')
		mu.Lock()
		defer mu.Unlock()
		if _, err := w.Write(data); err != nil {
			return fmt.Errorf("eusocia stdio: serve: write %q message: %w", env.Type, err)
		}
		return nil
	}

	type readResult struct {
		line []byte
		err  error
	}
	lines := make(chan readResult, 1)
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer close(lines)
		br := bufio.NewReader(r)
		send := func(rr readResult) bool {
			select {
			case lines <- rr:
				return true
			case <-ctx.Done():
				return false
			case <-done:
				return false
			}
		}
		for {
			line, err := readLine(br)
			if len(line) > 0 {
				if !send(readResult{line: line}) {
					return
				}
			}
			if err != nil {
				_ = send(readResult{err: err})
				return
			}
		}
	}()

	serveOne := func(line []byte) error {
		line = trimLine(line)
		if len(line) == 0 {
			return nil
		}
		var env eusocia.MessageEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			return fmt.Errorf("eusocia stdio: serve: malformed NDJSON message: %w", err)
		}
		typ := env.Type
		if typ == "" {
			switch {
			case env.Prepare != nil:
				typ = eusocia.AdapterMessagePrepare
			case env.Invoke != nil:
				typ = eusocia.AdapterMessageInvoke
			}
		}

		switch typ {
		case eusocia.AdapterMessagePrepare:
			req := eusocia.AdapterPrepareRequest{}
			if env.Prepare != nil {
				req = *env.Prepare
			}
			var resp eusocia.AdapterPrepareResponse
			if req.Version != "" && req.Version != eusocia.AdapterVersion {
				resp = eusocia.AdapterPrepareResponse{
					Ready: false,
					Error: fmt.Sprintf("unsupported adapter version %q, want %q", req.Version, eusocia.AdapterVersion),
				}
			} else {
				rsp, err := h.Prepare(ctx, req)
				resp = rsp
				if err != nil {
					resp.Ready = false
					if resp.Error == "" {
						resp.Error = err.Error()
					}
				}
			}
			payload, err := json.Marshal(resp)
			if err != nil {
				return fmt.Errorf("eusocia stdio: serve: marshal prepare response: %w", err)
			}
			return writeEnv(eusocia.MessageEnvelope{Type: eusocia.AdapterMessagePrepare, Payload: payload})

		case eusocia.AdapterMessageInvoke:
			if env.Invoke == nil {
				return writeEnv(eusocia.MessageEnvelope{
					Type: eusocia.AdapterMessageResult,
					Result: &eusocia.AdapterResult{
						Status: eusocia.AdapterStatusInfraError,
						Error:  "missing invoke request",
					},
				})
			}
			var writeErrMu sync.Mutex
			var writeErr error
			emit := func(ev eusocia.AdapterEvent) {
				writeErrMu.Lock()
				failed := writeErr != nil
				writeErrMu.Unlock()
				if failed {
					return
				}
				evCopy := ev
				if err := writeEnv(eusocia.MessageEnvelope{Type: eusocia.AdapterMessageEvent, Event: &evCopy}); err != nil {
					writeErrMu.Lock()
					if writeErr == nil {
						writeErr = err
					}
					writeErrMu.Unlock()
				}
			}
			result, herr := h.Invoke(ctx, *env.Invoke, emit)
			writeErrMu.Lock()
			werr := writeErr
			writeErrMu.Unlock()
			if werr != nil {
				return werr
			}
			if herr != nil {
				if result.Status == "" {
					result.Status = eusocia.AdapterStatusInfraError
				}
				if result.Error == "" {
					result.Error = herr.Error()
				}
			}
			if result.Status == "" {
				result.Status = eusocia.AdapterStatusInfraError
				if result.Error == "" {
					result.Error = "adapter returned empty status"
				}
			}
			resCopy := result
			return writeEnv(eusocia.MessageEnvelope{Type: eusocia.AdapterMessageResult, Result: &resCopy})

		default:
			return fmt.Errorf("eusocia stdio: serve: unsupported message type %q", env.Type)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case lr, ok := <-lines:
			if !ok {
				return nil
			}
			if lr.err != nil {
				if errors.Is(lr.err, io.EOF) {
					return nil
				}
				return fmt.Errorf("eusocia stdio: serve: read message: %w", lr.err)
			}
			if err := serveOne(lr.line); err != nil {
				return err
			}
		}
	}
}

func trimLine(line []byte) []byte {
	return []byte(strings.TrimSpace(string(line)))
}
