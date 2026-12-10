package claudesdk

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jdpedrie/psmith/claudesdk/internal/cli"
	"github.com/jdpedrie/psmith/claudesdk/internal/subprocess"
)

// ErrNoMoreMessages indicates the message iterator has no more messages.
var ErrNoMoreMessages = errors.New("no more messages")

// Query executes a one-shot query with automatic cleanup.
// This follows the Python SDK pattern but uses dependency injection for transport.
func Query(ctx context.Context, prompt string, opts ...Option) (MessageIterator, error) {
	options := NewOptions(opts...)

	// For one-shot queries, create a transport that passes prompt as CLI argument
	// This matches the Python SDK behavior where prompt is passed via --print flag
	transport, err := createQueryTransport(prompt, options)
	if err != nil {
		return nil, fmt.Errorf("failed to create query transport: %w", err)
	}

	return queryWithTransportAndOptions(ctx, prompt, transport, options)
}

// QueryWithTransport executes a query with a custom transport.
// The transport parameter is required and must not be nil.
func QueryWithTransport(
	ctx context.Context,
	prompt string,
	transport Transport,
	opts ...Option,
) (MessageIterator, error) {
	if transport == nil {
		return nil, fmt.Errorf("transport is required")
	}

	options := NewOptions(opts...)
	return queryWithTransportAndOptions(ctx, prompt, transport, options)
}

// Internal helper functions
func queryWithTransportAndOptions(
	ctx context.Context,
	prompt string,
	transport Transport,
	options *Options,
) (MessageIterator, error) {
	if transport == nil {
		return nil, fmt.Errorf("transport is required")
	}

	// Create iterator that manages the transport lifecycle
	return &queryIterator{
		transport: transport,
		prompt:    prompt,
		ctx:       ctx,
		options:   options,
	}, nil
}

// queryIterator implements MessageIterator for simple queries
type queryIterator struct {
	transport Transport
	prompt    string
	ctx       context.Context
	options   *Options
	started   bool
	msgChan   <-chan Message
	errChan   <-chan error
	mu        sync.Mutex
	closed    bool
	closeOnce sync.Once
}

func (qi *queryIterator) Next(_ context.Context) (Message, error) {
	qi.mu.Lock()
	if qi.closed {
		qi.mu.Unlock()
		return nil, ErrNoMoreMessages
	}

	// Initialize on first call
	if !qi.started {
		if err := qi.start(); err != nil {
			qi.mu.Unlock()
			return nil, err
		}
		qi.started = true
	}
	qi.mu.Unlock()

	// Read from message channels. Both channels are closed together when
	// the stream ends, and messages may still be buffered at that point
	// (a fast-exiting CLI finishes before the consumer's first read), so
	// buffered messages are always preferred and a closed error channel
	// is not itself an error — it just drops out of the select.
	for {
		select {
		case msg, ok := <-qi.msgChan:
			if !ok {
				qi.markClosed()
				return nil, ErrNoMoreMessages
			}
			return msg, nil
		default:
		}

		if qi.errChan == nil {
			msg, ok := <-qi.msgChan
			if !ok {
				qi.markClosed()
				return nil, ErrNoMoreMessages
			}
			return msg, nil
		}

		select {
		case msg, ok := <-qi.msgChan:
			if !ok {
				qi.markClosed()
				return nil, ErrNoMoreMessages
			}
			return msg, nil
		case err, ok := <-qi.errChan:
			if ok && err != nil {
				qi.markClosed()
				return nil, err
			}
			// Closed (or nil) error channel: keep draining messages.
			qi.errChan = nil
		case <-qi.ctx.Done():
			qi.markClosed()
			return nil, qi.ctx.Err()
		}
	}
}

func (qi *queryIterator) markClosed() {
	qi.mu.Lock()
	qi.closed = true
	qi.mu.Unlock()
}

func (qi *queryIterator) Close() error {
	var err error
	qi.closeOnce.Do(func() {
		qi.mu.Lock()
		qi.closed = true
		qi.mu.Unlock()
		if qi.transport != nil {
			err = qi.transport.Close()
		}
	})
	return err
}

func (qi *queryIterator) start() error {
	// Connect to transport
	if err := qi.transport.Connect(qi.ctx); err != nil {
		return fmt.Errorf("failed to connect transport: %w", err)
	}

	// Get message channels
	msgChan, errChan := qi.transport.ReceiveMessages(qi.ctx)
	qi.msgChan = msgChan
	qi.errChan = errChan

	// Send the prompt
	userMsg := &UserMessage{Content: qi.prompt}
	streamMsg := StreamMessage{
		Type:    "request",
		Message: userMsg,
	}

	if err := qi.transport.SendMessage(qi.ctx, streamMsg); err != nil {
		return fmt.Errorf("failed to send message: %w", err)
	}

	return nil
}

// createQueryTransport creates a transport for one-shot queries with prompt as CLI argument.
func createQueryTransport(prompt string, options *Options) (Transport, error) {
	cliPath, err := resolveCLIPath(options)
	if err != nil {
		return nil, err
	}

	return subprocess.NewWithPrompt(cliPath, options, prompt), nil
}

// resolveCLIPath honors the WithCLIPath option before falling back to
// PATH/known-location discovery.
func resolveCLIPath(options *Options) (string, error) {
	if options != nil && options.CLIPath != nil && *options.CLIPath != "" {
		return *options.CLIPath, nil
	}
	return findCLI()
}

// findCLI is a variable so tests can simulate a machine without the CLI.
var findCLI = cli.FindCLI
