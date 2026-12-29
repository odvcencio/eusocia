package ledger

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
)

// RefundHandler serves POST /refunds?payment=ID&cents=N.
type RefundHandler struct {
	Store  *Store
	Payout Payout
	Log    *log.Logger
}

func (h *RefundHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("payment")
	cents, _ := strconv.Atoi(r.URL.Query().Get("cents"))
	p, err := h.Store.Get(id)
	if err != nil {
		http.Error(w, "No such payment.", http.StatusNotFound)
		return
	}
	total := 0
	for _, c := range p.Paid {
		total += c
	}
	if p.Refunded+cents > total {
		http.Error(w, "Refund is too large.", http.StatusBadRequest)
		return
	}
	for i, c := range Refund(cents, p.Paid) {
		h.Payout(fmt.Sprintf("%s-%d", id, i), id, i, c)
	}
	p.Refunded += cents
	h.Store.Put(p)
	h.Log.Printf("Refunded %d on %s for %s", cents, id, r.Header.Get("Authorization"))
	fmt.Fprintln(w, "ok")
}
