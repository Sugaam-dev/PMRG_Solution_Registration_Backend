package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Run reconciles provider evidence using bounded, database-backed leases. It never creates orders.
func (s *Service) Run(ctx context.Context) {
	if s.provider == nil {
		return
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			work, cancel := context.WithTimeout(ctx, 25*time.Second)
			s.poll(work)
			cancel()
		}
	}
}

func (s *Service) poll(ctx context.Context) {
	e, err := s.q.ClaimPaymentEvent(ctx, s.cfg.Provider)
	if err == nil {
		if err := s.processEvent(ctx, e); err != nil && s.logger != nil {
			s.logger.Warn("payment_event_processing_pending", "fingerprint", e.Fingerprint, "attempt", e.Attempts)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) && s.logger != nil {
		s.logger.Warn("payment_event_claim_failed")
	}
	o, err := s.q.ClaimPaymentOrderCheck(ctx, s.cfg.Provider)
	if err == nil {
		if _, err := s.reconcileOrder(ctx, o); err != nil && s.logger != nil {
			s.logger.Warn("payment_order_reconciliation_pending", "order", uid(o.ID))
		}
	} else if !errors.Is(err, pgx.ErrNoRows) && s.logger != nil {
		s.logger.Warn("payment_order_claim_failed")
	}
}
