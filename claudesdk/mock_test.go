package claudesdk

import (
	"context"
	"sync"
	"testing"
	"time"
)

// guard bounds waits that only expire when the code under test is broken.
const guard = 20 * time.Second

type mockTransport struct {
	mu sync.Mutex

	connectErr error
	sendErr    error
	closeErr   error
	controlErr error

	connects   int
	closes     int
	interrupts int
	sent       []StreamMessage
	sendNotify chan struct{}
	model      *string
	mode       string
	rewound    string

	msgs      chan Message
	errs      chan error
	nilErrs   bool
	validator *StreamValidator
}

func newMock() *mockTransport {
	return &mockTransport{
		msgs:       make(chan Message, 8),
		errs:       make(chan error, 8),
		sendNotify: make(chan struct{}, 32),
	}
}

func (m *mockTransport) Connect(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connects++
	return m.connectErr
}

func (m *mockTransport) SendMessage(_ context.Context, msg StreamMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	m.sendNotify <- struct{}{}
	return m.sendErr
}

func (m *mockTransport) ReceiveMessages(context.Context) (<-chan Message, <-chan error) {
	if m.nilErrs {
		return m.msgs, nil
	}
	return m.msgs, m.errs
}

func (m *mockTransport) Interrupt(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.interrupts++
	return m.controlErr
}

func (m *mockTransport) SetModel(_ context.Context, model *string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.model = model
	return m.controlErr
}

func (m *mockTransport) SetPermissionMode(_ context.Context, mode string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = mode
	return m.controlErr
}

func (m *mockTransport) RewindFiles(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rewound = id
	return m.controlErr
}

func (m *mockTransport) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closes++
	return m.closeErr
}

func (m *mockTransport) GetValidator() *StreamValidator { return m.validator }

func (m *mockTransport) sentMessages() []StreamMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]StreamMessage(nil), m.sent...)
}

func (m *mockTransport) counts() (connects, closes, interrupts int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connects, m.closes, m.interrupts
}

func (m *mockTransport) waitSend(t *testing.T) {
	t.Helper()
	select {
	case <-m.sendNotify:
	case <-time.After(guard):
		t.Fatal("transport never received a message")
	}
}

func cancelledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
