package command

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/sashabeketov/avito-go-labworks/internal/infra/postgres/transaction"
)

type Repository struct {
	timeout time.Duration
}

func New(timeout time.Duration) *Repository {
	return &Repository{timeout: timeout}
}

func (r *Repository) Register(ctx context.Context, commandID, tripID uuid.UUID) (bool, error) {
	tx, ok := transaction.FromContext(ctx)
	if !ok {
		return false, errors.New("registering a command requires a trip transaction")
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	tag, err := tx.Exec(ctx, `
		INSERT INTO processed_commands (command_id, trip_id)
		VALUES ($1::uuid, $2::uuid)
		ON CONFLICT (command_id) DO NOTHING
	`, commandID.String(), tripID.String())
	if err != nil {
		return false, fmt.Errorf("insert processed command: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
