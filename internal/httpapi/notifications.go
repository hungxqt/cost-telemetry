package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"github.com/hungxqt/cost-telemetry/internal/notify"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// NotificationService manages channels; *notify.Service implements it.
type NotificationService interface {
	List(ctx context.Context, tenant tenancy.ID) ([]notify.Channel, error)
	Create(ctx context.Context, tenant tenancy.ID, actor notify.Actor, in notify.ChannelInput) (notify.Channel, string, error)
	Update(ctx context.Context, tenant tenancy.ID, actor notify.Actor, id string, p notify.ChannelPatch) (notify.Channel, error)
	Delete(ctx context.Context, tenant tenancy.ID, actor notify.Actor, id string) error
	Test(ctx context.Context, tenant tenancy.ID, actor notify.Actor, id string) (string, error)
	Deliveries(ctx context.Context, tenant tenancy.ID, limit int) ([]notify.Delivery, error)
}

// channelHandlers manage notification channels and list deliveries.
type channelHandlers struct {
	serviceBase
	channels NotificationService
}

func notifyActor(r *http.Request) notify.Actor {
	p := PrincipalFrom(r.Context())
	return notify.Actor{UserID: p.UserID, RequestID: RequestID(r.Context())}
}

func (h channelHandlers) listChannels(w http.ResponseWriter, r *http.Request) {
	list, err := h.channels.List(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": list, "event_types": notify.EventTypes})
}

func (h channelHandlers) createChannel(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := requireUser(w, r); !ok {
		return
	}
	var in notify.ChannelInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	c, secret, err := h.channels.Create(r.Context(), tenantOf(r), notifyActor(r), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := map[string]any{"channel": c}
	if secret != "" {
		out["signing_secret"] = secret
	}
	writeJSON(w, http.StatusCreated, out)
}

func (h channelHandlers) updateChannel(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := requireUser(w, r); !ok {
		return
	}
	var p notify.ChannelPatch
	if err := decodeJSON(r, &p); err != nil {
		h.fail(w, r, err)
		return
	}
	c, err := h.channels.Update(r.Context(), tenantOf(r), notifyActor(r), r.PathValue("channel_id"), p)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h channelHandlers) deleteChannel(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := requireUser(w, r); !ok {
		return
	}
	if err := h.channels.Delete(r.Context(), tenantOf(r), notifyActor(r), r.PathValue("channel_id")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h channelHandlers) testChannel(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := requireUser(w, r); !ok {
		return
	}
	id, err := h.channels.Test(r.Context(), tenantOf(r), notifyActor(r), r.PathValue("channel_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"event_id": id})
}

func (h channelHandlers) listDeliveries(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 500 {
			h.fail(w, r, invalidInput{"limit must be an integer in [1, 500]"})
			return
		}
		limit = n
	}
	list, err := h.channels.Deliveries(r.Context(), tenantOf(r), limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": list})
}
