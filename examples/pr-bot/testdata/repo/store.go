package ledger

import (
	"fmt"
	"slices"
	"sync"
)

// Payment is one settled bill. Paid holds what each payer put in.
type Payment struct {
	ID       string
	Owner    string
	Paid     []int
	Refunded int
}

// Store keeps payments in memory. It is safe for concurrent use.
type Store struct {
	mu       sync.Mutex
	payments map[string]Payment
}

func NewStore(ps ...Payment) *Store {
	s := &Store{payments: map[string]Payment{}}
	for _, p := range ps {
		s.Put(p)
	}
	return s
}

// Get returns a copy of a payment.
func (s *Store) Get(id string) (Payment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.payments[id]
	if !ok {
		return Payment{}, fmt.Errorf("no payment %q", id)
	}
	p.Paid = slices.Clone(p.Paid)
	return p, nil
}

// Put replaces a payment.
func (s *Store) Put(p Payment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payments[p.ID] = p
}

// Update changes a payment while no one else can read or write it. If change
// returns an error, nothing is stored.
func (s *Store) Update(id string, change func(*Payment) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.payments[id]
	if !ok {
		return fmt.Errorf("no payment %q", id)
	}
	p.Paid = slices.Clone(p.Paid)
	if err := change(&p); err != nil {
		return err
	}
	s.payments[id] = p
	return nil
}
