package server

import (
	"net/http"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/store"
)

func (s *Server) myUsage(w http.ResponseWriter, r *http.Request, u store.User) error {
	ctx := r.Context()
	q, err := s.db.EffectiveQuota(ctx, u.ID)
	if err != nil {
		return err
	}
	snapshot := contract.QuotaSnapshot{AsOf: time.Now().UTC(), Preset: q.Preset}
	if ext, ok := s.gateway.(contract.GatewayQuotaExt); ok {
		snapshot, err = ext.QueryQuotaSnapshot(ctx, u.ID)
		if err != nil {
			return errGateway
		}
	}
	// These are the only user-visible string fields supplied by C1.
	// Reject unexpected values instead of forwarding diagnostic text.
	switch snapshot.Preset {
	case "", contract.PresetInvited, contract.PresetTrusted, contract.PresetAdmin, contract.PresetCustom:
	default:
		return errGateway
	}
	for _, window := range snapshot.Windows {
		switch window.Kind {
		case "rolling_5h", "rolling_7d", "rolling_30d", "daily_api", "root_budget":
		default:
			return errGateway
		}
	}
	snapshot.Status = u.Status
	if snapshot.Windows == nil {
		snapshot.Windows = []contract.QuotaWindowSnapshot{}
	}
	limit := int(contract.QuotaUnlimited)
	if q.MaxActiveRoots != nil {
		limit = *q.MaxActiveRoots
	}
	snapshot.ActiveRoots = contract.CounterSnapshot{Used: s.turns.ActiveRootCount(u.ID), Limit: limit, Unlimited: limit < 0}
	reply(w, 200, snapshot)
	return nil
}

func (s *Server) myTurnUsage(w http.ResponseWriter, r *http.Request, u store.User) error {
	id := r.PathValue("root_turn_id")
	if err := s.db.CheckRootTurn(r.Context(), u.ID, id); err != nil {
		return err
	}
	ext, ok := s.gateway.(contract.GatewayQuotaExt)
	if !ok {
		return errGateway
	}
	summary, err := ext.QueryTurnUsage(r.Context(), u.ID, id)
	if err != nil || summary.RootTurnID != id {
		return errGateway
	}
	switch summary.CostSource {
	case "", contract.CostProviderReported, contract.CostPriceTable, contract.CostReservation, contract.CostUnpriced:
	default:
		return errGateway
	}
	reply(w, 200, summary)
	return nil
}
