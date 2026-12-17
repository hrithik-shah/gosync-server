package controller

import (
	"net/http"
	"strings"

	"gosync/internal/api/apperror"
	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/payload"
	"gosync/internal/api/service"
	"gosync/internal/api/utils/httputil"
	"gosync/internal/models"
)

// AccountController serves the signed-in user's account (PROTOCOL.md
// §18.1).
type AccountController struct {
	accounts *service.AccountService
	auth     *service.AuthService
}

func NewAccountController(accounts *service.AccountService, auth *service.AuthService) *AccountController {
	return &AccountController{accounts: accounts, auth: auth}
}

// Update handles PATCH /account: turning sign-in codes on or off, with
// the password (PROTOCOL.md §18.6).
func (c *AccountController) Update(w http.ResponseWriter, r *http.Request) error {
	var req payload.UpdateAccountRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	user := middleware.MustUserID(r)
	if err := c.auth.SetTwoFactor(r.Context(), user, *req.TwoFactor, req.Password); err != nil {
		return err
	}
	a, err := c.accounts.Get(r.Context(), user)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromAccount(a))
}

// Get handles GET /account.
func (c *AccountController) Get(w http.ResponseWriter, r *http.Request) error {
	a, err := c.accounts.Get(r.Context(), middleware.MustUserID(r))
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromAccount(a))
}

// AdminController serves /admin (PROTOCOL.md §18.2). Its routes run
// behind RequireAdmin.
type AdminController struct {
	admin       *service.AdminService
	invitations *service.InvitationService
}

func NewAdminController(admin *service.AdminService, invitations *service.InvitationService) *AdminController {
	return &AdminController{admin: admin, invitations: invitations}
}

const maxQueryBytes = 254

// page reads the q, limit and offset query parameters.
func page(r *http.Request) (dto.Page, error) {
	q := r.URL.Query().Get("q")
	if len(q) > maxQueryBytes {
		return dto.Page{}, apperror.BadRequest("q must be at most 254 bytes").
			WithDetail("field", "q").WithDetail("rule", "max")
	}
	limit, err := httputil.QueryInt(r, "limit", 50, 1, 200, false)
	if err != nil {
		return dto.Page{}, err
	}
	offset, err := httputil.QueryInt(r, "offset", 0, 0, 1<<31-1, false)
	if err != nil {
		return dto.Page{}, err
	}
	return dto.Page{Query: strings.TrimSpace(q), Limit: int(limit), Offset: int(offset)}, nil
}

// Users handles GET /admin/users.
func (c *AdminController) Users(w http.ResponseWriter, r *http.Request) error {
	p, err := page(r)
	if err != nil {
		return err
	}
	users, total, err := c.admin.Users(r.Context(), p)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.ListUsersResponse{Users: payload.FromAdminUsers(users), Total: total})
}

// CreateUser handles POST /admin/users.
func (c *AdminController) CreateUser(w http.ResponseWriter, r *http.Request) error {
	var req payload.CreateUserRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	u, err := c.admin.CreateUser(r.Context(), dto.NewUser{
		RegisterInput: dto.RegisterInput{Email: req.Email, Name: req.Name, Password: req.Password},
		Role:          models.UserRole(req.Role),
		QuotaBytes:    req.QuotaBytes,
	})
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusCreated, payload.FromAdminUser(u))
}

// User handles GET /admin/users/{user_id}.
func (c *AdminController) User(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "user_id")
	if err != nil {
		return err
	}
	u, err := c.admin.User(r.Context(), id)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromAdminUser(u))
}

// UpdateUser handles PATCH /admin/users/{user_id}.
func (c *AdminController) UpdateUser(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "user_id")
	if err != nil {
		return err
	}
	var req payload.UpdateUserRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	if q := req.QuotaBytes.Value; q != nil && *q < 0 {
		return apperror.BadRequest("quota_bytes failed validation: min").
			WithDetail("field", "quota_bytes").WithDetail("rule", "min")
	}
	patch := dto.UserPatch{
		Name: req.Name, Email: req.Email, Password: req.Password, Disabled: req.Disabled, TwoFactor: req.TwoFactor,
		SetQuota: req.QuotaBytes.Set, QuotaBytes: req.QuotaBytes.Value,
	}
	if req.Role != nil {
		role := models.UserRole(*req.Role)
		patch.Role = &role
	}
	u, err := c.admin.UpdateUser(r.Context(), middleware.MustUserID(r), id, patch)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.FromAdminUser(u))
}

// DeleteUser handles DELETE /admin/users/{user_id}.
func (c *AdminController) DeleteUser(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "user_id")
	if err != nil {
		return err
	}
	d, err := c.admin.DeleteUser(r.Context(), middleware.MustUserID(r), id)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.DeleteUserResponse{
		DeletedLibraries: d.DeletedLibraries, TransferredLibraries: d.TransferredLibraries,
	})
}

// Libraries handles GET /admin/libraries.
func (c *AdminController) Libraries(w http.ResponseWriter, r *http.Request) error {
	p, err := page(r)
	if err != nil {
		return err
	}
	libraries, total, err := c.admin.Libraries(r.Context(), p)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.ListAdminLibrariesResponse{
		Libraries: payload.FromAdminLibraries(libraries), Total: total,
	})
}

// Library handles GET /admin/libraries/{library_id}.
func (c *AdminController) Library(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "library_id")
	if err != nil {
		return err
	}
	l, err := c.admin.Library(r.Context(), id)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.AdminLibraryDetail{
		AdminLibrary: payload.FromAdminLibrary(l), Members: payload.FromMembers(l.Members),
	})
}

// DeleteLibrary handles DELETE /admin/libraries/{library_id}.
func (c *AdminController) DeleteLibrary(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "library_id")
	if err != nil {
		return err
	}
	if err := c.admin.DeleteLibrary(r.Context(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Invitations handles GET /admin/invitations.
func (c *AdminController) Invitations(w http.ResponseWriter, r *http.Request) error {
	p, err := page(r)
	if err != nil {
		return err
	}
	invs, total, err := c.invitations.List(r.Context(), p)
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusOK, payload.ListInvitationsResponse{
		Invitations: payload.FromInvitations(invs), Total: total,
	})
}

// CreateInvitation handles POST /admin/invitations.
func (c *AdminController) CreateInvitation(w http.ResponseWriter, r *http.Request) error {
	var req payload.CreateInvitationRequest
	if err := httputil.DecodeAndValidate(r, &req); err != nil {
		return err
	}
	by := middleware.MustUserID(r)
	link, err := c.invitations.Create(r.Context(), &by, dto.NewInvitation{
		Email: req.Email, Role: models.UserRole(req.Role), QuotaBytes: req.QuotaBytes,
	})
	if err != nil {
		return err
	}
	return httputil.WriteJSON(w, http.StatusCreated, payload.CreateInvitationResponse{
		Invitation: payload.FromInvitation(link.Invitation), Token: link.Token, Emailed: link.Emailed,
	})
}

// DeleteInvitation handles DELETE /admin/invitations/{invitation_id}.
func (c *AdminController) DeleteInvitation(w http.ResponseWriter, r *http.Request) error {
	id, err := httputil.ParseUUIDParam(r, "invitation_id")
	if err != nil {
		return err
	}
	if err := c.invitations.Delete(r.Context(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
