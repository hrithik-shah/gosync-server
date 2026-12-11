package testutil

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"

	"gosync/api"
)

// APIClient calls a test server's /api/v1 endpoints and checks every
// exchange against api/openapi.yaml: the request must match its
// operation, and the response must be one the operation declares (status
// included) with a body matching its schema. A mismatch fails the test.
type APIClient struct {
	t       testing.TB
	baseURL string
	router  routers.Router
	http    *http.Client
}

// NewAPIClient returns a client for the server at baseURL (its root, as
// httptest.Server.URL gives it).
func NewAPIClient(t testing.TB, baseURL string) *APIClient {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(api.OpenAPI)
	if err != nil {
		t.Fatalf("loading openapi.yaml: %v", err)
	}
	if err := doc.Validate(loader.Context); err != nil {
		t.Fatalf("openapi.yaml is invalid: %v", err)
	}
	doc.Servers = openapi3.Servers{{URL: baseURL + "/api/v1"}}

	r, err := legacy.NewRouter(doc)
	if err != nil {
		t.Fatalf("building contract router: %v", err)
	}
	return &APIClient{t: t, baseURL: baseURL, router: r, http: &http.Client{}}
}

// Request describes one API call. Path is relative to /api/v1.
type Request struct {
	Method string
	Path   string
	// Body is sent as JSON. A string or []byte is sent as is.
	Body any
	// ContentType defaults to application/json when there is a body.
	ContentType string
	Token       string
	Headers     map[string]string
	// Invalid marks a request that deliberately breaks the contract (to
	// test the server's rejection), so only the response is checked.
	Invalid bool
}

type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Do sends the request and checks both sides against the contract.
func (c *APIClient) Do(r Request) *Response {
	c.t.Helper()
	req := c.newRequest(r)

	route, params, err := c.router.FindRoute(req)
	if err != nil {
		c.t.Fatalf("%s %s is not in the contract: %v", r.Method, r.Path, err)
	}
	reqInput := &openapi3filter.RequestValidationInput{
		Request:    req,
		PathParams: params,
		Route:      route,
		Options:    &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc, MultiError: true},
	}
	if !r.Invalid {
		if err := openapi3filter.ValidateRequest(context.Background(), reqInput); err != nil {
			c.t.Errorf("request %s %s violates the contract: %v", r.Method, r.Path, err)
		}
	}

	resp := c.send(c.newRequest(r))

	err = openapi3filter.ValidateResponse(context.Background(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: reqInput,
		Status:                 resp.Status,
		Header:                 resp.Header,
		Body:                   io.NopCloser(bytes.NewReader(resp.Body)),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true, MultiError: true},
	})
	if err != nil {
		c.t.Errorf("response %d to %s %s violates the contract: %v\nbody: %s", resp.Status, r.Method, r.Path, err, resp.Body)
	}
	return resp
}

// Raw sends a request to any server path (not just the API) without
// contract checks: for health checks, unknown routes and the like.
func (c *APIClient) Raw(method, path string, body io.Reader, headers map[string]string) *Response {
	c.t.Helper()
	req, err := http.NewRequest(method, c.baseURL+path, body)
	if err != nil {
		c.t.Fatalf("building request: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return c.send(req)
}

func (c *APIClient) newRequest(r Request) *http.Request {
	c.t.Helper()
	var body io.Reader
	switch b := r.Body.(type) {
	case nil:
	case string:
		body = strings.NewReader(b)
	case []byte:
		body = bytes.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			c.t.Fatalf("encoding request body: %v", err)
		}
		body = bytes.NewReader(data)
	}

	req, err := http.NewRequest(r.Method, c.baseURL+"/api/v1"+r.Path, body)
	if err != nil {
		c.t.Fatalf("building request: %v", err)
	}
	if body != nil {
		ct := r.ContentType
		if ct == "" {
			ct = "application/json"
		}
		req.Header.Set("Content-Type", ct)
	}
	if r.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.Token)
	}
	for k, v := range r.Headers {
		req.Header.Set(k, v)
	}
	return req
}

func (c *APIClient) send(req *http.Request) *Response {
	c.t.Helper()
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("reading response: %v", err)
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data}
}

// Want fails the test unless the response has the given status.
func (r *Response) Want(t testing.TB, status int) *Response {
	t.Helper()
	if r.Status != status {
		t.Fatalf("status %d, want %d; body: %s", r.Status, status, r.Body)
	}
	return r
}

// JSON decodes the response body into v.
func (r *Response) JSON(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decoding response body %q: %v", r.Body, err)
	}
}

// ErrorBody is the API's error response.
type ErrorBody struct {
	Error     string         `json:"error"`
	Code      string         `json:"code"`
	Details   map[string]any `json:"details"`
	RequestID string         `json:"request_id"`
}

// Expect fails the test unless the response has the given status and,
// for errors, the given code. It returns the decoded error body (zero
// for successes).
func (r *Response) Expect(t testing.TB, status int, code string) ErrorBody {
	t.Helper()
	var e ErrorBody
	if r.Status != status {
		t.Fatalf("status %d, want %d; body: %s", r.Status, status, r.Body)
	}
	if code != "" {
		r.JSON(t, &e)
		if e.Code != code {
			t.Fatalf("error code %q, want %q; body: %s", e.Code, code, r.Body)
		}
	}
	return e
}
