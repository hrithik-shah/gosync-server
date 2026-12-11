// Package controller adapts HTTP requests to service calls. Request and
// response bodies are the payload types defined by api/openapi.yaml.
package controller

import (
	"net/http"

	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
)

type AuthController struct {
	auth *service.AuthService
}

func NewAuthController(auth *service.AuthService) *AuthController {
	return &AuthController{auth: auth}
}

// Register handles POST /auth/register.
func (c *AuthController) Register(w http.ResponseWriter, r *http.Request) error {
	var req payload.RegisterRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}

	reg, err := c.auth.Register(r.Context(), dto.RegisterInput{Email: req.Email, Name: req.Name, Password: req.Password})
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusCreated, payload.FromRegistration(reg))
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
	return httputil.WriteJSON(w, http.StatusOK, payload.FromAuthTokens(tokens))
}

// Refresh handles POST /auth/refresh.
func (c *AuthController) Refresh(w http.ResponseWriter, r *http.Request) error {
	var req payload.RefreshRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}

	tokens, err := c.auth.Refresh(r.Context(), req.RefreshToken)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromAuthTokens(tokens))
}

// Logout handles POST /auth/logout.
func (c *AuthController) Logout(w http.ResponseWriter, r *http.Request) error {
	var req payload.RefreshRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}

	if err := c.auth.Logout(r.Context(), middleware.MustUserID(r), req.RefreshToken); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
