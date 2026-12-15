// Package controller adapts HTTP requests to service calls. Request and
// response bodies are the payload types defined by api/openapi.yaml.
package controller

import (
	"errors"
	"net/http"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
)

// Browsers keep their refresh token in an HttpOnly cookie that page
// scripts can't read, sent only to the auth endpoints, and SameSite=Strict
// so no other site's requests carry it (api/PROTOCOL.md §11.1).
const (
	SessionCookieName = "gosync_refresh"
	sessionCookiePath = "/api/v1/auth"
)

type AuthController struct {
	auth        *service.AuthService
	invitations *service.InvitationService
	// secureCookie sets the cookie's Secure flag: off only for plain-HTTP
	// deployments (COOKIE_SECURE=false).
	secureCookie bool
}

func NewAuthController(auth *service.AuthService, invitations *service.InvitationService, secureCookie bool) *AuthController {
	return &AuthController{auth: auth, invitations: invitations, secureCookie: secureCookie}
}

// Register handles POST /auth/register.
func (c *AuthController) Register(w http.ResponseWriter, r *http.Request) error {
	var req payload.RegisterRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}

	reg, err := c.auth.Register(r.Context(), dto.RegisterInput{
		Email: req.Email, Name: req.Name, Password: req.Password, Invitation: req.Invitation,
	})
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusCreated, payload.FromRegistration(reg))
}

// Invitation handles POST /auth/invitation: who a valid invitation is for.
func (c *AuthController) Invitation(w http.ResponseWriter, r *http.Request) error {
	var req payload.InvitationLookupRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	email, expires, err := c.invitations.Lookup(r.Context(), req.Invitation)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.InvitationLookupResponse{Email: email, ExpiresAt: expires})
}

// Login handles POST /auth/login.
func (c *AuthController) Login(w http.ResponseWriter, r *http.Request) error {
	var req payload.LoginRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}

	tokens, err := c.auth.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		return err
	}
	return c.writeTokens(w, tokens, req.RefreshInCookie)
}

// Refresh handles POST /auth/refresh. A refresh token in the body is
// answered in the body; without one, the session cookie's is used and
// the new one goes back in the cookie.
func (c *AuthController) Refresh(w http.ResponseWriter, r *http.Request) error {
	var req payload.RefreshRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	token, fromCookie := req.RefreshToken, false
	if token == "" {
		ck, err := r.Cookie(SessionCookieName)
		if err != nil || ck.Value == "" {
			return apperror.UnauthorizedReason("no refresh token in the body or session cookie", apperror.ReasonMissingToken)
		}
		token, fromCookie = ck.Value, true
	}

	tokens, err := c.auth.Refresh(r.Context(), token)
	if err != nil {
		var ae *apperror.AppError
		if fromCookie && errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			c.clearCookie(w) // a dead session: stop the browser sending it
		}
		return err
	}
	return c.writeTokens(w, tokens, fromCookie)
}

// Logout handles POST /auth/logout: it revokes the refresh token in the
// body, or else the session cookie's, and clears the cookie.
func (c *AuthController) Logout(w http.ResponseWriter, r *http.Request) error {
	var req payload.RefreshRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	token := req.RefreshToken
	if ck, err := r.Cookie(SessionCookieName); token == "" && err == nil {
		token = ck.Value
	}
	c.clearCookie(w)

	if token != "" {
		if err := c.auth.Logout(r.Context(), middleware.MustUserID(r), token); err != nil {
			return err
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (c *AuthController) writeTokens(w http.ResponseWriter, tokens dto.AuthTokens, inCookie bool) error {
	if inCookie {
		http.SetCookie(w, c.cookie(tokens.RefreshToken, int(c.auth.RefreshTTL().Seconds())))
		tokens.RefreshToken = ""
	}
	w.Header().Set("Cache-Control", "no-store")
	return httputil.WriteJSON(w, http.StatusOK, payload.FromAuthTokens(tokens))
}

func (c *AuthController) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, c.cookie("", -1))
}

func (c *AuthController) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    value,
		Path:     sessionCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   c.secureCookie,
		SameSite: http.SameSiteStrictMode,
	}
}
