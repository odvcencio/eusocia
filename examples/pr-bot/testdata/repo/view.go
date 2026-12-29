package ledger

import (
	"encoding/json"
	"net/http"
)

// Payout sends cents to one payer of a payment. Once a call with a key has
// succeeded, another call with that key does nothing and returns nil. After an
// error, call again with the same key.
type Payout func(key, payment string, payer, cents int) error

// ViewHandler serves GET /payments?payment=ID. The gateway in front of it
// signs users in and sets X-User.
type ViewHandler struct{ Store *Store }

func (h *ViewHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p, err := h.Store.Get(r.URL.Query().Get("payment"))
	// One answer for both, so nobody can probe for other people's payments.
	if err != nil || p.Owner != r.Header.Get("X-User") {
		http.Error(w, "no such payment", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p)
}
