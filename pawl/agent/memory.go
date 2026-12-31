package agent

import (
	"slices"
	"sync"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/model"
)

// NewMemory returns a Memory that lasts as long as the program. Write your own
// with two methods to keep conversations in your database.
func NewMemory() Memory { return &memory{all: map[string][]model.Message{}, seen: map[string]bool{}} }

type memory struct {
	mu   sync.Mutex
	all  map[string][]model.Message
	seen map[string]bool
}

func (m *memory) Load(_ *pawl.Ctx, key string, last int) ([]model.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.all[key]
	return slices.Clone(l[max(0, len(l)-last):]), nil
}

func (m *memory) Save(_ *pawl.Ctx, key, id string, ms []model.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.seen[id] {
		m.seen[id] = true
		m.all[key] = append(m.all[key], ms...)
	}
	return nil
}
