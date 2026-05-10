package store

import (
	"context"
	"sync"

	"chat-app/internal/models"
)

// InMemoryStore is an in-memory implementation of MessageStore.
// Chat room history is capped at maxPerRoom messages per room.
// Private message history is stored using a canonical key derived from
// the two participants' usernames.
type InMemoryStore struct {
	mu         sync.RWMutex
	rooms      map[string][]models.Message // chat history per room
	privates   map[string][]models.Message // private history, key = canonicalKey(a,b)
	maxPerRoom int
}

// NewInMemoryStore creates a new InMemoryStore.
// If maxPerRoom is <= 0, it defaults to 500.
func NewInMemoryStore(maxPerRoom int) *InMemoryStore {
	if maxPerRoom <= 0 {
		maxPerRoom = 500
	}
	return &InMemoryStore{
		rooms:      make(map[string][]models.Message),
		privates:   make(map[string][]models.Message),
		maxPerRoom: maxPerRoom,
	}
}

// Save persists a chat message. Private messages are stored under the
// canonical key of the sender and recipient. Room messages are capped at
// maxPerRoom, discarding the oldest when the limit is exceeded.
func (s *InMemoryStore) Save(ctx context.Context, msg models.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if msg.Private {
		key := canonicalKey(msg.Username, msg.To)
		s.privates[key] = append(s.privates[key], msg)
	} else {
		s.rooms[msg.Room] = append(s.rooms[msg.Room], msg)
		if len(s.rooms[msg.Room]) > s.maxPerRoom {
			// Trim oldest messages, keeping only the last maxPerRoom.
			s.rooms[msg.Room] = s.rooms[msg.Room][len(s.rooms[msg.Room])-s.maxPerRoom:]
		}
	}

	return nil
}

// LoadHistory returns the last `limit` messages for the given room,
// in ascending chronological order (oldest first).
func (s *InMemoryStore) LoadHistory(ctx context.Context, room string, limit int) ([]models.Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	msgs := s.rooms[room]
	if msgs == nil {
		return []models.Message{}, nil
	}

	if len(msgs) <= limit {
		result := make([]models.Message, len(msgs))
		copy(result, msgs)
		return result, nil
	}

	slice := msgs[len(msgs)-limit:]
	result := make([]models.Message, len(slice))
	copy(result, slice)
	return result, nil
}

// LoadPrivateHistory returns the last `limit` private messages exchanged
// between userA and userB, in ascending chronological order (oldest first).
// The canonical key ensures symmetry: LoadPrivateHistory(ctx, a, b, n) ==
// LoadPrivateHistory(ctx, b, a, n).
func (s *InMemoryStore) LoadPrivateHistory(ctx context.Context, userA, userB string, limit int) ([]models.Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	key := canonicalKey(userA, userB)
	msgs := s.privates[key]
	if msgs == nil {
		return []models.Message{}, nil
	}

	if len(msgs) <= limit {
		result := make([]models.Message, len(msgs))
		copy(result, msgs)
		return result, nil
	}

	slice := msgs[len(msgs)-limit:]
	result := make([]models.Message, len(slice))
	copy(result, slice)
	return result, nil
}

// canonicalKey returns a deterministic key for a pair of usernames by
// sorting them lexicographically. This guarantees that
// canonicalKey(a, b) == canonicalKey(b, a) for all inputs.
func canonicalKey(a, b string) string {
	if a <= b {
		return a + ":" + b
	}
	return b + ":" + a
}
