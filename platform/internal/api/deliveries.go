package api

import (
	"net/http"
	"time"

	"github.com/google/uuid"
)

type deliveryJSON struct {
	ID        int64      `json:"id"`
	Trigger   string     `json:"trigger"`
	EventID   string     `json:"event_id,omitempty"`
	Outcome   string     `json:"outcome"`
	Reason    string     `json:"reason,omitempty"`
	RunID     *uuid.UUID `json:"run_id,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

func (s *Server) listDeliveries(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := page(r.URL.Query())
	if err != nil {
		s.fail(w, err)
		return
	}
	list, total, err := s.Store.Deliveries(r.Context(), limit, offset)
	if err != nil {
		s.internal(w, err)
		return
	}
	out := make([]deliveryJSON, 0, len(list))
	for _, d := range list {
		out = append(out, deliveryJSON(d))
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": out, "total": total})
}
