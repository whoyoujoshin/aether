package x402

// The bazaar extension (x402 specs/extensions/bazaar.md): a resource
// server describes its endpoint in each 402 (an example request and
// response, and a JSON Schema for them) and may name itself on
// resource (serviceName, tags, iconUrl). The facilitator that settles a
// payment, such as Coinbase's, catalogs it for discovery; Coinbase's
// Bazaar lists only what its facilitator settled.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

// BazaarExtension is the extension's key in PaymentRequired.Extensions.
const BazaarExtension = "bazaar"

// BazaarSpec describes one paid endpoint, as an operator writes it (a
// JSON file per service).
type BazaarSpec struct {
	// Method is GET, HEAD or DELETE (query parameters) or POST, PUT or
	// PATCH (a body).
	Method string `json:"method"`
	// QueryParams are example query parameters, Body an example body
	// (BodyType json, form-data or text).
	QueryParams map[string]string `json:"queryParams,omitempty"`
	BodyType    string            `json:"bodyType,omitempty"`
	Body        map[string]any    `json:"body,omitempty"`
	// Required names the query parameters or body fields a call must
	// have.
	Required []string `json:"required,omitempty"`
	// Output is the response: its type ("json", "text") and an example.
	Output *BazaarOutput `json:"output,omitempty"`

	// Service metadata on the 402's resource.
	ServiceName string   `json:"serviceName,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	IconURL     string   `json:"iconUrl,omitempty"`
}

// BazaarOutput describes a response.
type BazaarOutput struct {
	Type    string `json:"type"`
	Example any    `json:"example,omitempty"`
}

// LoadBazaarSpec reads and checks a spec file.
func LoadBazaarSpec(path string) (*BazaarSpec, error) {
	bz, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s BazaarSpec
	dec := json.NewDecoder(strings.NewReader(string(bz)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := s.Extension(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}

func queryMethod(m string) bool { return m == "GET" || m == "HEAD" || m == "DELETE" }
func bodyMethod(m string) bool  { return m == "POST" || m == "PUT" || m == "PATCH" }

// Extension is the bazaar extension's value: {info, schema}.
func (s *BazaarSpec) Extension() (map[string]any, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	input := map[string]any{"type": "http", "method": s.Method}
	inputProps := map[string]any{
		"type":    map[string]any{"type": "string", "const": "http"},
		"headers": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
	}
	inputRequired := []string{"type", "method"}
	if queryMethod(s.Method) {
		inputProps["method"] = map[string]any{"type": "string", "enum": []string{"GET", "HEAD", "DELETE"}}
		props := map[string]any{}
		for k := range s.QueryParams {
			props[k] = map[string]any{"type": "string"}
		}
		qp := map[string]any{"type": "object", "properties": props}
		if len(s.Required) > 0 {
			qp["required"] = s.Required
		}
		inputProps["queryParams"] = qp
		if len(s.QueryParams) > 0 {
			input["queryParams"] = s.QueryParams
		}
	} else {
		inputProps["method"] = map[string]any{"type": "string", "enum": []string{"POST", "PUT", "PATCH"}}
		inputProps["bodyType"] = map[string]any{"type": "string", "enum": []string{"json", "form-data", "text"}}
		props := map[string]any{}
		for k, v := range s.Body {
			props[k] = map[string]any{"type": jsonType(v)}
		}
		body := map[string]any{"type": "object", "properties": props}
		if len(s.Required) > 0 {
			body["required"] = s.Required
		}
		inputProps["body"] = body
		inputProps["queryParams"] = map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
		inputRequired = append(inputRequired, "bodyType", "body")
		input["bodyType"], input["body"] = s.BodyType, s.Body
	}
	info := map[string]any{"input": input}
	props := map[string]any{
		"input": map[string]any{"type": "object", "properties": inputProps, "required": inputRequired, "additionalProperties": false},
	}
	if s.Output != nil {
		info["output"] = s.Output
		out := map[string]any{"type": map[string]any{"type": "string"}}
		if s.Output.Example != nil {
			out["example"] = map[string]any{"type": jsonType(s.Output.Example)}
		}
		props["output"] = map[string]any{"type": "object", "properties": out, "required": []string{"type"}}
	}
	schema := map[string]any{
		"$schema":    "https://json-schema.org/draft/2020-12/schema",
		"type":       "object",
		"properties": props,
		"required":   []string{"input"},
	}
	return map[string]any{"info": info, "schema": schema}, nil
}

func jsonType(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64, int, int64:
		return "number"
	case []any:
		return "array"
	case nil:
		return "null"
	}
	return "object"
}

func (s *BazaarSpec) check() error {
	switch {
	case queryMethod(s.Method):
		if s.BodyType != "" || s.Body != nil {
			return fmt.Errorf("a %s endpoint takes query parameters, not a body", s.Method)
		}
		for _, r := range s.Required {
			if _, ok := s.QueryParams[r]; !ok {
				return fmt.Errorf("required %q has no example in queryParams", r)
			}
		}
	case bodyMethod(s.Method):
		if s.BodyType != "json" && s.BodyType != "form-data" && s.BodyType != "text" {
			return fmt.Errorf("a %s endpoint needs bodyType json, form-data or text", s.Method)
		}
		if s.Body == nil {
			return fmt.Errorf("a %s endpoint needs an example body", s.Method)
		}
		for _, r := range s.Required {
			if _, ok := s.Body[r]; !ok {
				return fmt.Errorf("required %q has no example in body", r)
			}
		}
	default:
		return fmt.Errorf("method %q: want GET, HEAD, DELETE, POST, PUT or PATCH", s.Method)
	}
	if s.Output != nil && s.Output.Type == "" {
		return errors.New("output needs a type, e.g. json")
	}
	// The spec's rules for resource metadata: a facilitator drops what
	// fails them, so refuse it here rather than have it vanish.
	if s.ServiceName != "" && !ValidServiceName(s.ServiceName) {
		return fmt.Errorf("serviceName %q: printable ASCII, at most 32 characters", s.ServiceName)
	}
	if len(s.Tags) > 5 {
		return errors.New("at most 5 tags")
	}
	seen := map[string]bool{}
	for _, t := range s.Tags {
		if !ValidServiceName(t) || seen[strings.ToLower(t)] {
			return fmt.Errorf("tag %q: printable ASCII, at most 32 characters, no duplicates", t)
		}
		seen[strings.ToLower(t)] = true
	}
	if s.IconURL != "" && !ValidIconURL(s.IconURL) {
		return fmt.Errorf("iconUrl %q: an absolute http(s) URL on a named host", s.IconURL)
	}
	return nil
}

// ValidServiceName is the spec's rule for serviceName and each tag:
// non-empty printable ASCII, at most 32 characters.
func ValidServiceName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// ValidIconURL is the spec's rule for iconUrl: an absolute http(s) URL of
// at most 2048 characters, no userinfo, on a host that isn't an IP
// literal, a loopback name or all digits.
func ValidIconURL(s string) bool {
	if len(s) > 2048 {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return false
	}
	host, err := url.PathUnescape(u.Hostname())
	if err != nil || host == "" || net.ParseIP(host) != nil {
		return false
	}
	switch strings.ToLower(host) {
	case "localhost", "localhost.localdomain", "ip6-localhost", "ip6-loopback":
		return false
	}
	if strings.HasPrefix(strings.ToLower(host), "0x") || strings.Trim(host, "0123456789") == "" {
		return false
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}
