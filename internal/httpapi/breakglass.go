package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// BreakglassService signs in with emergency credentials; *identity.Service implements it.
type BreakglassService interface {
	BreakglassLogin(ctx context.Context, tenant tenancy.ID, email, password, code, requestID string) (string, time.Duration, error)
	CreateSessionFor(ctx context.Context, tenant tenancy.ID, userID, userAgent string, maxAge time.Duration) (string, time.Time, error)
}

// breakglassHandlers sign in with emergency credentials.
type breakglassHandlers struct {
	serviceBase
	breakglass BreakglassService
	auth       AuthConfig
}

type breakglassRequest struct {
	Tenant   string `json:"tenant"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Code     string `json:"code"`
}

// breakglassLogin signs in with emergency credentials (ADR-0008). Every
// failure answers the same 401, so the response does not reveal whether an
// account exists or is locked.
func (h breakglassHandlers) breakglassLogin(w http.ResponseWriter, r *http.Request) {
	if h.breakglass == nil {
		writeProblem(w, r, http.StatusNotFound, "breakglass_disabled", "Break-glass sign-in is not enabled.")
		return
	}
	if r.Header.Get(csrfHeader) != "1" {
		writeProblem(w, r, http.StatusForbidden, "csrf", "The request lacks the "+csrfHeader+" header.")
		return
	}
	var req breakglassRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	tenant := h.auth.DefaultTenant
	if req.Tenant != "" {
		id, err := tenancy.ParseID(req.Tenant)
		if err != nil {
			h.fail(w, r, invalidInput{"tenant is not a valid tenant ID"})
			return
		}
		tenant = id
	}
	if tenant == "" || len(req.Email) > 320 || len(req.Password) > 256 || len(req.Code) > 16 {
		h.fail(w, r, invalidInput{"tenant, email, password and code are required"})
		return
	}
	userID, maxAge, err := h.breakglass.BreakglassLogin(r.Context(), tenant, req.Email, req.Password, req.Code, RequestID(r.Context()))
	if err != nil {
		if !errors.Is(err, identity.ErrBreakglassDenied) && !errors.Is(err, identity.ErrBreakglassLocked) {
			h.logger.ErrorContext(r.Context(), "break-glass sign-in failed", slog.Any("error", err))
		}
		h.logger.WarnContext(r.Context(), "break-glass sign-in refused", slog.String("tenant_id", tenant.String()),
			slog.String("alarm", "login_failure"))
		writeProblem(w, r, http.StatusUnauthorized, "invalid_credentials", "The credentials are not valid.")
		return
	}
	cookie, expires, err := h.breakglass.CreateSessionFor(r.Context(), tenant, userID, r.UserAgent(), maxAge)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logger.WarnContext(r.Context(), "break-glass sign-in", slog.String("tenant_id", tenant.String()),
		slog.String("user_id", userID), slog.String("alarm", "breakglass_used"))
	// Secure is false only with CT_ENVIRONMENT=local (config refuses it elsewhere).
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: cookie, Path: "/", Expires: expires, //nolint:gosec // see above
		HttpOnly: true, Secure: h.auth.CookieSecure, SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}
