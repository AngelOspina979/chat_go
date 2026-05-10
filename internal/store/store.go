package store

import (
	"context"

	"chat-app/internal/models"
)

// MessageStore abstracts message persistence.
// Implementations include InMemoryStore and future SQLiteStore.
type MessageStore interface {
	// Save persists a chat message.
	Save(ctx context.Context, msg models.Message) error

	// LoadHistory returns the last `limit` messages for the given room,
	// in ascending chronological order (oldest first).
	LoadHistory(ctx context.Context, room string, limit int) ([]models.Message, error)

	// LoadPrivateHistory returns the last `limit` private messages exchanged
	// between userA and userB, in ascending chronological order (oldest first).
	// Implementations must use the canonical key so that
	// LoadPrivateHistory(ctx, a, b, n) == LoadPrivateHistory(ctx, b, a, n).
	LoadPrivateHistory(ctx context.Context, userA, userB string, limit int) ([]models.Message, error)
}
