package mail

import (
	"context"
	"strings"
	"sync"
)

// Memory keeps what it's asked to send, for tests. Set Fail to make
// sending fail.
type Memory struct {
	mu   sync.Mutex
	sent []Message
	fail error
}

func (m *Memory) Send(_ context.Context, msg Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	m.sent = append(m.sent, msg)
	return nil
}

// SetFail makes every send fail with err; nil sends again.
func (m *Memory) SetFail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = err
}

// To returns the messages sent to address, oldest first.
func (m *Memory) To(address string) []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Message
	for _, msg := range m.sent {
		if strings.EqualFold(msg.To, address) {
			out = append(out, msg)
		}
	}
	return out
}

// Count is how many messages were sent.
func (m *Memory) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}
