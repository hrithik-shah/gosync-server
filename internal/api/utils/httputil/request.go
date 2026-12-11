package httputil

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"

	"gosync/internal/api/apperror"
)

// DecodeOptional is DecodeAndValidate for an optional body: an empty
// body leaves dst untouched.
func DecodeOptional(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return decodeError(err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return DecodeAndValidate(r, dst)
}

func badParam(name, rule, msg string) error {
	return apperror.BadRequest(msg).WithDetail("field", name).WithDetail("rule", rule)
}

// QueryInt parses an integer query parameter in [min, max]. A missing
// parameter is def, or an error if required.
func QueryInt(r *http.Request, name string, def, min, max int64, required bool) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		if required {
			return 0, badParam(name, "required", name+" is required")
		}
		return def, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, badParam(name, "type", name+" must be an integer")
	}
	if n < min {
		return 0, badParam(name, "min", name+" is too small")
	}
	if n > max {
		return 0, badParam(name, "max", name+" is too large")
	}
	return n, nil
}

// QueryBool parses a boolean query parameter ("true"/"false"/"1"/"0").
func QueryBool(r *http.Request, name string) (bool, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return false, badParam(name, "type", name+" must be true or false")
	}
	return b, nil
}

// IfMatchSeq parses an If-Match header carrying an updated_seq ETag,
// `"42"` (also W/"42" or 42). Absent or `*` means no precondition.
func IfMatchSeq(r *http.Request) (*int64, error) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" || raw == "*" {
		return nil, nil
	}
	raw = strings.Trim(strings.TrimPrefix(raw, "W/"), `"`)
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return nil, badParam("If-Match", "format", `If-Match must be an ETag like "42"`)
	}
	return &n, nil
}

// SetETag sets the ETag header to an updated_seq.
func SetETag(w http.ResponseWriter, seq int64) {
	w.Header().Set("ETag", `"`+strconv.FormatInt(seq, 10)+`"`)
}
