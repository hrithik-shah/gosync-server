// Package apperror defines the errors handlers return. Each one carries
// the HTTP status, the machine-readable code and the optional details that
// make up the API's error body (api/PROTOCOL.md §7).
package apperror

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// Code is the machine-readable error code sent as the "code" field.
type Code string

// Codes from api/PROTOCOL.md §7. Clients branch on these, so never rename one.
const (
	CodeInvalidRequest      Code = "invalid_request"
	CodeInvalidName         Code = "invalid_name"
	CodeInvalidTag          Code = "invalid_tag"
	CodeInvalidParent       Code = "invalid_parent"
	CodeInvalidTarget       Code = "invalid_target"
	CodeMissingDeviceID     Code = "missing_device_id"
	CodeUnauthorized        Code = "unauthorized"
	CodeForbidden           Code = "forbidden"
	CodeDeviceRevoked       Code = "device_revoked"
	CodeDeviceNotOwned      Code = "device_not_owned"
	CodeNotFound            Code = "not_found"
	CodeMethodNotAllowed    Code = "method_not_allowed"
	CodeConflict            Code = "conflict"
	CodeNameConflict        Code = "name_conflict"
	CodeIDConflict          Code = "id_conflict"
	CodeEmailTaken          Code = "email_taken"
	CodeCycle               Code = "cycle"
	CodeParentDeleted       Code = "parent_deleted"
	CodeFileDeleted         Code = "file_deleted"
	CodeDirectoryDeleted    Code = "directory_deleted"
	CodeContentMissing      Code = "content_missing"
	CodeContentMismatch     Code = "content_mismatch"
	CodeFileConflict        Code = "file_conflict"
	CodeQuotaExceeded       Code = "quota_exceeded"
	CodeLengthRequired      Code = "length_required"
	CodeRangeNotSatisfiable Code = "range_not_satisfiable"
	CodeCursorExpired       Code = "cursor_expired"
	CodeVersionSquashed     Code = "version_squashed"
	CodePrecondition        Code = "precondition_failed"
	CodePayloadTooLarge     Code = "payload_too_large"
	CodeRateLimited         Code = "rate_limited"
	CodeLastOwner           Code = "last_owner"
	CodeLastLibrary         Code = "last_library"
	CodeAlreadyMember       Code = "already_member"
	CodeLastAdmin           Code = "last_admin"
	CodeOwnAccount          Code = "own_account"
	CodeAccountDisabled     Code = "account_disabled"
	CodeRegistrationClosed  Code = "registration_closed"
	CodeInvalidInvitation   Code = "invalid_invitation"
	CodeEmailLinkRequired   Code = "email_link_required"
	CodeEmailUnverified     Code = "email_unverified"
	CodeEmailDisabled       Code = "email_disabled"
	CodeInvalidLink         Code = "invalid_link"
	CodeWrongPassword       Code = "wrong_password"
	CodeTwoFactorRequired   Code = "two_factor_required"
	CodeInternal            Code = "internal_error"
	CodeUnavailable         Code = "unavailable"
)

// Reasons sent in details.reason on 401 responses, so a client can tell
// "refresh your token" apart from "log in again".
const (
	ReasonMissingToken = "missing_token"
	ReasonInvalidToken = "invalid_token"
	ReasonTokenExpired = "token_expired"

	// ReasonInvalidCredentials is sent by login for a wrong email or password.
	ReasonInvalidCredentials = "invalid_credentials"
	// ReasonInvalidCode is a wrong sign-in code; the challenge still
	// works. ReasonInvalidChallenge is one that expired, was used, or had
	// too many wrong codes: sign in again (PROTOCOL.md §18.6).
	ReasonInvalidCode      = "invalid_code"
	ReasonInvalidChallenge = "invalid_challenge"
)

// AppError is an error that knows how it should be rendered to the client.
type AppError struct {
	Status  int
	Code    Code
	Message string
	Details map[string]any

	// RetryAfter, if positive, is sent as the Retry-After header.
	RetryAfter time.Duration

	// Err is the underlying cause. It is logged, never sent to the client.
	Err error
}

func (e *AppError) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

func (e *AppError) Unwrap() error {
	return e.Err
}

// WithDetail sets one entry in the error's details and returns the error.
func (e *AppError) WithDetail(key string, value any) *AppError {
	if e.Details == nil {
		e.Details = make(map[string]any)
	}
	e.Details[key] = value
	return e
}

// New builds an AppError. Prefer the named constructors below.
func New(status int, code Code, msg string) *AppError {
	return &AppError{Status: status, Code: code, Message: msg}
}

// ── generic ──────────────────────────────────────────────────────────

func BadRequest(msg string) *AppError {
	return New(http.StatusBadRequest, CodeInvalidRequest, msg)
}

func Unauthorized(msg string) *AppError {
	return New(http.StatusUnauthorized, CodeUnauthorized, msg)
}

func Forbidden(msg string) *AppError {
	return New(http.StatusForbidden, CodeForbidden, msg)
}

func NotFound(msg string) *AppError {
	return New(http.StatusNotFound, CodeNotFound, msg)
}

// Conflict is a 409 without a specific code. New code should use one of
// the specific constructors (NameConflict, IDConflict, ...) instead, since
// clients branch on the code.
func Conflict(msg string) *AppError {
	return New(http.StatusConflict, CodeConflict, msg)
}

func Internal(msg string, err error) *AppError {
	return &AppError{Status: http.StatusInternalServerError, Code: CodeInternal, Message: msg, Err: err}
}

// Unavailable is a 503: a dependency such as the database is down.
func Unavailable(msg string, err error) *AppError {
	return &AppError{Status: http.StatusServiceUnavailable, Code: CodeUnavailable, Message: msg, Err: err}
}

// ── 400 ──────────────────────────────────────────────────────────────

func InvalidName(msg string) *AppError {
	return New(http.StatusBadRequest, CodeInvalidName, msg)
}

func InvalidTag(msg string) *AppError {
	return New(http.StatusBadRequest, CodeInvalidTag, msg)
}

func InvalidParent(msg string) *AppError {
	return New(http.StatusBadRequest, CodeInvalidParent, msg)
}

func InvalidTarget(msg string) *AppError {
	return New(http.StatusBadRequest, CodeInvalidTarget, msg)
}

func MissingDeviceID() *AppError {
	return New(http.StatusBadRequest, CodeMissingDeviceID, "X-Device-ID header is required")
}

// ── 401 / 403 ────────────────────────────────────────────────────────

// UnauthorizedReason is a 401 with details.reason set to one of the
// Reason* constants.
func UnauthorizedReason(msg, reason string) *AppError {
	return Unauthorized(msg).WithDetail("reason", reason)
}

func DeviceRevoked() *AppError {
	return New(http.StatusForbidden, CodeDeviceRevoked, "this device has been revoked")
}

func DeviceNotOwned() *AppError {
	return New(http.StatusForbidden, CodeDeviceNotOwned, "device is not registered to this user")
}

// ── 405 / 409 / 410 / 412 / 413 / 429 ────────────────────────────────

func MethodNotAllowed() *AppError {
	return New(http.StatusMethodNotAllowed, CodeMethodNotAllowed, "method not allowed")
}

// NameConflict reports a live item that already has the requested name.
// existingType is "file" or "directory".
func NameConflict(existingType string, existingID uuid.UUID) *AppError {
	return New(http.StatusConflict, CodeNameConflict, "an item with this name already exists in this directory").
		WithDetail("existing_type", existingType).
		WithDetail("existing_id", existingID)
}

func IDConflict(msg string) *AppError {
	return New(http.StatusConflict, CodeIDConflict, msg)
}

func EmailTaken() *AppError {
	return New(http.StatusConflict, CodeEmailTaken, "an account with this email already exists")
}

// LastOwner refuses a change that would leave a library without an
// owner (PROTOCOL.md §16).
func LastOwner() *AppError {
	return New(http.StatusConflict, CodeLastOwner, "a library must keep at least one owner")
}

// LastLibrary refuses deleting the only library the caller owns.
func LastLibrary() *AppError {
	return New(http.StatusConflict, CodeLastLibrary, "you can't delete the only library you own")
}

// LastAdmin refuses a change that would leave the server without an
// active admin (PROTOCOL.md §18.2).
func LastAdmin() *AppError {
	return New(http.StatusConflict, CodeLastAdmin, "the server must keep at least one active admin")
}

// OwnAccount refuses an admin disabling or deleting their own account.
func OwnAccount() *AppError {
	return New(http.StatusConflict, CodeOwnAccount, "you can't disable or delete your own account")
}

// AccountDisabled: an admin disabled this account (PROTOCOL.md §18.2).
func AccountDisabled() *AppError {
	return New(http.StatusForbidden, CodeAccountDisabled, "this account is disabled")
}

// RegistrationClosed: signing up needs an invitation (PROTOCOL.md §18.4).
func RegistrationClosed() *AppError {
	return New(http.StatusForbidden, CodeRegistrationClosed, "signing up needs an invitation from an admin")
}

// InvalidInvitation: no invitation has this token, or it expired or was
// used or withdrawn (PROTOCOL.md §18.4).
func InvalidInvitation() *AppError {
	return New(http.StatusNotFound, CodeInvalidInvitation, "this invitation isn't valid: it may have expired, been used or been withdrawn")
}

// EmailLinkRequired: where the server sends email, signing up starts by
// asking for a link (PROTOCOL.md §18.5).
func EmailLinkRequired() *AppError {
	return New(http.StatusForbidden, CodeEmailLinkRequired, "sign up with your email address: we email you a link to finish")
}

// EmailUnverified: the account's address isn't confirmed yet; a link to
// confirm it was emailed (PROTOCOL.md §18.5).
func EmailUnverified() *AppError {
	return New(http.StatusForbidden, CodeEmailUnverified, "confirm your email address with the link we emailed you, then sign in")
}

// EmailDisabled: the request needs email, which this server doesn't send.
func EmailDisabled() *AppError {
	return New(http.StatusConflict, CodeEmailDisabled, "this server doesn't send email")
}

// InvalidLink: no emailed link has this token, or it expired or was used.
func InvalidLink() *AppError {
	return New(http.StatusNotFound, CodeInvalidLink, "this link isn't valid: it may have expired or been used")
}

// WrongPassword: a signed-in change that needs the password got the
// wrong one.
func WrongPassword() *AppError {
	return New(http.StatusForbidden, CodeWrongPassword, "the password is wrong").
		WithDetail("field", "password")
}

// TwoFactorRequired: the server asks every account for sign-in codes
// (REQUIRE_TWO_FACTOR), so they can't be turned off.
func TwoFactorRequired() *AppError {
	return New(http.StatusConflict, CodeTwoFactorRequired, "this server asks every account for a sign-in code")
}

func AlreadyMember(userID uuid.UUID) *AppError {
	return New(http.StatusConflict, CodeAlreadyMember, "this user is already a member of the library").
		WithDetail("user_id", userID)
}

func Cycle() *AppError {
	return New(http.StatusConflict, CodeCycle, "cannot move a directory into itself or one of its descendants")
}

func ParentDeleted() *AppError {
	return New(http.StatusConflict, CodeParentDeleted, "target parent directory is deleted")
}

func FileDeleted() *AppError {
	return New(http.StatusConflict, CodeFileDeleted, "file is deleted; restore it first")
}

func DirectoryDeleted() *AppError {
	return New(http.StatusConflict, CodeDirectoryDeleted, "directory is deleted; restore it first")
}

// ContentMissing: a version uses content its library hasn't uploaded
// (PROTOCOL.md §10.1).
func ContentMissing(hashes []string) *AppError {
	return New(http.StatusConflict, CodeContentMissing, "content not uploaded to this library; upload it, then retry").
		WithDetail("missing", hashes)
}

// VersionSquashed: a newer version from the same device replaced this
// one, and its content is gone (PROTOCOL.md §13.5).
func VersionSquashed(into uuid.UUID) *AppError {
	return New(http.StatusGone, CodeVersionSquashed, "this version was replaced by a newer one; fetch the file's current version").
		WithDetail("squashed_into", into)
}

// ContentMismatch: uploaded bytes don't match the hash or Content-Length.
func ContentMismatch(actualHash string, actualSize int64) *AppError {
	return New(http.StatusBadRequest, CodeContentMismatch, "uploaded bytes don't match the hash in the URL").
		WithDetail("actual_hash", actualHash).
		WithDetail("actual_size", actualSize)
}

// FileConflict: the file has several heads, so "its content" is ambiguous.
func FileConflict(heads []uuid.UUID) *AppError {
	return New(http.StatusConflict, CodeFileConflict, "file is in conflict; download a head by version").
		WithDetail("heads", heads)
}

// Quota scopes, in details.scope: the library's own limit, or that of
// the account its storage counts against (PROTOCOL.md §18.3).
const (
	QuotaLibrary = "library"
	QuotaOwner   = "owner"
)

func QuotaExceeded(scope string, quota, used int64) *AppError {
	msg := "upload would exceed the library's quota"
	if scope == QuotaOwner {
		msg = "upload would exceed the storage quota of the library's owner"
	}
	return New(http.StatusForbidden, CodeQuotaExceeded, msg).
		WithDetail("scope", scope).
		WithDetail("quota_bytes", quota).
		WithDetail("used_bytes", used)
}

func LengthRequired() *AppError {
	return New(http.StatusLengthRequired, CodeLengthRequired, "upload needs a Content-Length")
}

func RangeNotSatisfiable() *AppError {
	return New(http.StatusRequestedRangeNotSatisfiable, CodeRangeNotSatisfiable, "no requested range overlaps the content")
}

func CursorExpired() *AppError {
	return New(http.StatusGone, CodeCursorExpired, "events after this cursor were pruned; do a Merkle sync")
}

// PreconditionFailed reports an If-Match mismatch. current is the resource
// as it is now, so the client can decide what to do without another GET.
func PreconditionFailed(current any) *AppError {
	return New(http.StatusPreconditionFailed, CodePrecondition, "resource changed since it was last read").
		WithDetail("current", current)
}

func PayloadTooLarge(limit int64) *AppError {
	return New(http.StatusRequestEntityTooLarge, CodePayloadTooLarge, fmt.Sprintf("request body exceeds %d bytes", limit)).
		WithDetail("limit_bytes", limit)
}

func RateLimited(retryAfter time.Duration) *AppError {
	e := New(http.StatusTooManyRequests, CodeRateLimited, "too many requests")
	e.RetryAfter = retryAfter
	return e
}

// Wrap converts any error into an AppError. It finds an AppError anywhere
// in the chain, maps a few well-known standard-library errors, and
// otherwise returns a 500 that keeps err as its (logged) cause.
func Wrap(err error) *AppError {
	if err == nil {
		return nil
	}

	var ae *AppError
	if errors.As(err, &ae) {
		return ae
	}

	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return PayloadTooLarge(mbe.Limit)
	}

	return Internal("internal server error", err)
}
