package interviews

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

func (s *Service) dispatchNotification(ctx context.Context, q *db.Queries, userID uuid.UUID, eventType, title, body, dedupeKey, aggregateType string, aggregateID uuid.UUID, payload map[string]any) error {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if err := q.InsertOutboxEvent(ctx, db.InsertOutboxEventParams{
		EventType:     eventType,
		AggregateType: aggregateType,
		AggregateID:   pgtype.UUID{Bytes: aggregateID, Valid: true},
		DedupeKey:     dedupeKey,
		Payload:       payloadBytes,
	}); err != nil {
		return err
	}
	return q.InsertNotification(ctx, db.InsertNotificationParams{
		UserID:    pgtype.UUID{Bytes: userID, Valid: true},
		EventType: eventType,
		Title:     title,
		Body:      body,
		DedupeKey: dedupeKey,
	})
}
