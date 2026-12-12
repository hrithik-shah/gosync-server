package httputil

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"reflect"
	"regexp"
	"strings"

	"github.com/go-playground/validator/v10"

	"gosync/internal/api/apperror"
)

var validate = newValidator()

func newValidator() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	// Report fields by their JSON names ("parent_id"), which is what the
	// client sent, not by Go field names ("ParentDirectoryID").
	v.RegisterTagNameFunc(func(f reflect.StructField) string {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			return ""
		}
		if name == "" {
			return f.Name
		}
		return name
	})
	// sha256hex: 64 lowercase hex characters, the contract's Hash.
	// ("hexadecimal" would also accept a 0x prefix and uppercase.)
	_ = v.RegisterValidation("sha256hex", func(fl validator.FieldLevel) bool {
		return sha256Hex.MatchString(fl.Field().String())
	})
	return v
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// DecodeAndValidate decodes a JSON request body into dst, then runs
// struct-tag validation on it. Failures become:
//   - 413 payload_too_large if the body exceeds the route's LimitBody cap
//   - 400 invalid_request otherwise, with details.field and details.rule
//     when a single field is at fault
//
// The body must be declared as application/json. Browsers send that type
// cross-site only after a CORS preflight, which this API never grants, so
// another site can't post JSON-shaped form data here (login CSRF).
//
// Unknown fields are ignored, so newer clients can send fields an older
// server doesn't know yet (api/PROTOCOL.md §9).
func DecodeAndValidate(r *http.Request, dst any) error {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return apperror.BadRequest("Content-Type must be application/json").
			WithDetail("field", "Content-Type").
			WithDetail("rule", "media_type")
	}
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		return decodeError(err)
	}

	if err := validate.Struct(dst); err != nil {
		return validationError(err)
	}

	return nil
}

func decodeError(err error) error {
	var mbe *http.MaxBytesError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.As(err, &mbe):
		return apperror.PayloadTooLarge(mbe.Limit)
	case errors.Is(err, io.EOF):
		return apperror.BadRequest("request body is required")
	case errors.As(err, &typeErr) && typeErr.Field != "":
		return apperror.BadRequest(typeErr.Field+" has the wrong type").
			WithDetail("field", typeErr.Field).
			WithDetail("rule", "type")
	default:
		return apperror.BadRequest("request body is not valid JSON")
	}
}

func validationError(err error) error {
	var verrs validator.ValidationErrors
	if !errors.As(err, &verrs) || len(verrs) == 0 {
		// InvalidValidationError: dst wasn't a struct pointer, which is a
		// bug in the handler, not in the request.
		return apperror.Internal("request validation failed", err)
	}

	// Report the first failing field, e.g. "parent_id failed validation: required".
	fe := verrs[0]
	field := jsonPath(fe.Namespace())
	return apperror.BadRequest(field+" failed validation: "+fe.Tag()).
		WithDetail("field", field).
		WithDetail("rule", fe.Tag())
}

// jsonPath drops the root struct name from a validator namespace:
// "CreateFileRequest.version.size" becomes "version.size".
func jsonPath(namespace string) string {
	_, rest, found := strings.Cut(namespace, ".")
	if !found {
		return namespace
	}
	return rest
}
