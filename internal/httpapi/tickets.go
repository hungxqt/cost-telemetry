package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/ticket"
)

// TicketService is the API side of tickets; *ticket.Service implements it.
type TicketService interface {
	Create(ctx context.Context, tenant tenancy.ID, actor identity.Actor, in ticket.CreateInput) (ticket.Ticket, error)
	List(ctx context.Context, tenant tenancy.ID, statuses []string, assignee string) ([]ticket.Ticket, error)
	Get(ctx context.Context, tenant tenancy.ID, id string) (ticket.Ticket, error)
	Apply(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id string, u ticket.Update) (ticket.Ticket, error)
	SetItem(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id string, no int32, done bool) (ticket.Ticket, error)
	Rollback(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id, reason string) (ticket.Ticket, error)
	GetSLA(ctx context.Context, tenant tenancy.ID) (map[string]ticket.Target, error)
	SetSLA(ctx context.Context, tenant tenancy.ID, actor identity.Actor, targets map[string]ticket.Target) error
}

// ticketHandlers serve tickets, their checklist, rollback and the SLA targets.
type ticketHandlers struct {
	serviceBase
	tickets TicketService
}

func (h ticketHandlers) listTickets(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	assignee := ""
	if r.URL.Query().Get("mine") == "true" {
		assignee = actor.UserID
	}
	list, err := h.tickets.List(r.Context(), tenantOf(r), splitList(r.URL.Query().Get("status")), assignee)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tickets": list})
}

func (h ticketHandlers) createTicket(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var in ticket.CreateInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.tickets.Create(r.Context(), tenantOf(r), actor, in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (h ticketHandlers) getTicket(w http.ResponseWriter, r *http.Request) {
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	out, err := h.tickets.Get(r.Context(), tenantOf(r), r.PathValue("ticket_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h ticketHandlers) updateTicket(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var u ticket.Update
	if err := decodeJSON(r, &u); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.tickets.Apply(r.Context(), tenantOf(r), actor, p.Permissions, r.PathValue("ticket_id"), u)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type checklistRequest struct {
	Done bool `json:"done"`
}

func (h ticketHandlers) setChecklistItem(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	no, err := strconv.ParseInt(r.PathValue("item_no"), 10, 32)
	var req checklistRequest
	if err != nil || no < 1 {
		err = invalidInput{"item_no must be a positive integer"}
	} else {
		err = decodeJSON(r, &req)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.tickets.SetItem(r.Context(), tenantOf(r), actor, p.Permissions, r.PathValue("ticket_id"), int32(no), req.Done)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type rollbackRequest struct {
	Reason string `json:"reason"`
}

func (h ticketHandlers) rollbackTicket(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var req rollbackRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.tickets.Rollback(r.Context(), tenantOf(r), actor, p.Permissions, r.PathValue("ticket_id"), req.Reason)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h ticketHandlers) getSLA(w http.ResponseWriter, r *http.Request) {
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	out, err := h.tickets.GetSLA(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out})
}

type slaRequest struct {
	Targets map[string]ticket.Target `json:"targets"`
}

func (h ticketHandlers) setSLA(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var req slaRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.tickets.SetSLA(r.Context(), tenantOf(r), actor, req.Targets); err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}
