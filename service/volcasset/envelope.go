package volcasset

import (
	"net/http"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	contextKeyHeadersApplied = "volcasset.headersApplied"
	contextKeyInbound = "volc_asset_inbound"
	// DefaultRegion is the only region the official asset API serves.
	DefaultRegion   = "cn-beijing"
	jsonContentType = "application/json; charset=utf-8"

	redactedUpstreamListMessage = "upstream asset list request failed"
)

var chinaStandardTime = time.FixedZone("CST", 8*60*60)

// Inbound describes how the client addressed the gateway. Every response
// echoes it in ResponseMetadata exactly like the official endpoint does:
// empty Action/Version/Service/Region values are omitted, which reproduces the
// shorter metadata of the official early (pre-authentication) errors.
type Inbound struct {
	RequestID string
	Action    string
	Version   string
	Service   string
	Region    string
}

// NewRequestID returns an identifier in the official format: a 14-digit China
// Standard Time timestamp followed by 20 upper-case hexadecimal characters.
func NewRequestID() string {
	random := make([]byte, 10)
	if _, err := rand.Read(random); err != nil {
		now := time.Now().UnixNano()
		for i := range random {
			random[i] = byte(now >> (8 * (i % 8)))
		}
	}
	return time.Now().In(chinaStandardTime).Format("20060102150405") + strings.ToUpper(hex.EncodeToString(random))
}

func lookupInbound(c *gin.Context) (Inbound, bool) {
	value, ok := c.Get(contextKeyInbound)
	if !ok {
		return Inbound{}, false
	}
	inbound, ok := value.(Inbound)
	return inbound, ok
}

// SetInbound records the inbound descriptor, keeping an already assigned RequestId.
func SetInbound(c *gin.Context, inbound Inbound) {
	if inbound.RequestID == "" {
		if existing, ok := lookupInbound(c); ok && existing.RequestID != "" {
			inbound.RequestID = existing.RequestID
		} else {
			inbound.RequestID = NewRequestID()
		}
	}
	c.Set(contextKeyInbound, inbound)
}

// GetInbound returns the inbound descriptor. Requests that did not pass the
// signed or Bearer asset middleware default to the official Ark profile.
func GetInbound(c *gin.Context) Inbound {
	if inbound, ok := lookupInbound(c); ok {
		return inbound
	}
	inbound := Inbound{RequestID: NewRequestID(), Action: c.Param("action"), Version: ProfileVersionArk, Service: "ark", Region: DefaultRegion}
	if inbound.Action == "" && c.Request != nil && c.Request.URL != nil {
		inbound.Action = c.Query("Action")
	}
	c.Set(contextKeyInbound, inbound)
	return inbound
}

// Field is one member of a JSON object; ordered slices of fields preserve the
// upstream key order that encoding/json maps would sort away.
type Field struct {
	Key   string
	Value json.RawMessage
}

var errNotObject = errors.New("JSON value is not an object")

// ParseObject splits one JSON object into its members in document order.
func ParseObject(raw []byte) ([]Field, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, errNotObject
	}
	fields := make([]Field, 0)
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil, errNotObject
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		fields = append(fields, Field{Key: key, Value: value})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("trailing data after JSON object")
	}
	return fields, nil
}

// LookupField returns the last member named key, matching encoding/json.
func LookupField(fields []Field, key string) (json.RawMessage, bool) {
	for i := len(fields) - 1; i >= 0; i-- {
		if fields[i].Key == key {
			return fields[i].Value, true
		}
	}
	return nil, false
}

// StringField returns a string member or "" when it is absent or not a string.
func StringField(fields []Field, key string) string {
	raw, ok := LookupField(fields, key)
	if !ok {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

// FilterFields keeps the members whose keys are allowed, in their original order.
func FilterFields(fields []Field, allowed map[string]bool) []Field {
	kept := make([]Field, 0, len(fields))
	for _, field := range fields {
		if allowed[field.Key] {
			kept = append(kept, field)
		}
	}
	return kept
}

// OrderFields reorders fields so keys listed in order come first, in that
// sequence; keys not listed keep their relative order afterwards. Used to
// normalize upstream JSON whose serializer emits map-sorted (alphabetical)
// keys to the official member order.
func OrderFields(fields []Field, order []string) []Field {
	if len(fields) < 2 || len(order) < 2 {
		return fields
	}
	rank := make(map[string]int, len(order))
	for i, key := range order {
		rank[key] = i
	}
	sorted := make([]Field, len(fields))
	copy(sorted, fields)
	sort.SliceStable(sorted, func(i, j int) bool {
		ri, oki := rank[sorted[i].Key]
		rj, okj := rank[sorted[j].Key]
		if oki && okj {
			return ri < rj
		}
		if oki != okj {
			return oki
		}
		return false
	})
	return sorted
}

// EncodeObject writes members in order without re-encoding their values.
func EncodeObject(fields []Field) []byte {
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for i, field := range fields {
		if i > 0 {
			buffer.WriteByte(',')
		}
		key, _ := json.Marshal(field.Key)
		buffer.Write(key)
		buffer.WriteByte(':')
		buffer.Write(field.Value)
	}
	buffer.WriteByte('}')
	return buffer.Bytes()
}

// EncodeArray writes raw elements without re-encoding them.
func EncodeArray(values []json.RawMessage) []byte {
	var buffer bytes.Buffer
	buffer.WriteByte('[')
	for i, value := range values {
		if i > 0 {
			buffer.WriteByte(',')
		}
		buffer.Write(value)
	}
	buffer.WriteByte(']')
	return buffer.Bytes()
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func mustJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return encoded
}

func metadataFields(inbound Inbound, requestID string) []Field {
	fields := []Field{{Key: "RequestId", Value: mustJSON(requestID)}}
	for _, item := range []struct{ key, value string }{
		{"Action", inbound.Action}, {"Version", inbound.Version}, {"Service", inbound.Service}, {"Region", inbound.Region},
	} {
		if item.value != "" {
			fields = append(fields, Field{Key: item.key, Value: mustJSON(item.value)})
		}
	}
	return fields
}

func envelope(metadata []Field, errorObject, result json.RawMessage) []byte {
	if errorObject != nil {
		metadata = append(metadata, Field{Key: "Error", Value: errorObject})
	}
	top := []Field{{Key: "ResponseMetadata", Value: EncodeObject(metadata)}}
	if result != nil {
		top = append(top, Field{Key: "Result", Value: result})
	}
	return EncodeObject(top)
}

func writeJSON(c *gin.Context, status int, body []byte) {
	applyOfficialResponseHeaders(c, status, body)
	c.Data(status, jsonContentType, body)
	c.Abort()
}

// envelopeHeaderInfo reads the RequestId and the gateway/business class of an
// official envelope without decoding the whole body.
func envelopeHeaderInfo(body []byte) (requestID string, gatewayClass bool) {
	fields, err := ParseObject(body)
	if err != nil {
		return "", false
	}
	rawMetadata, ok := LookupField(fields, "ResponseMetadata")
	if !ok {
		return "", false
	}
	metadata, err := ParseObject(rawMetadata)
	if err != nil {
		return "", false
	}
	var id string
	if rawID, ok := LookupField(metadata, "RequestId"); ok {
		_ = json.Unmarshal(rawID, &id)
	}
	gateway := false
	if rawError, ok := LookupField(metadata, "Error"); ok && !isJSONNull(rawError) {
		if errorFields, err := ParseObject(rawError); err == nil {
			if rawCodeN, ok := LookupField(errorFields, "CodeN"); ok && !isJSONNull(rawCodeN) {
				gateway = true
			}
		}
	}
	return id, gateway
}

// applyOfficialResponseHeaders reproduces the official gateway header set
// (probe23/probe24): gateway errors (with CodeN) carry X-Tt-Logid and never
// CORS headers; business responses carry X-TT-LOGID and, when the request has
// an Origin, Access-Control-Allow-Origin: *. "Vary: Accept-Encoding" follows
// the status: present on 200/403/404, absent on 400/401. NewAPI identifying
// headers are removed so the endpoint does not leak the relay.
func applyOfficialResponseHeaders(c *gin.Context, status int, body []byte) {
	if c.GetBool(contextKeyHeadersApplied) {
		return
	}
	headers := c.Writer.Header()
	headers.Del("X-Oneapi-Request-Id")
	headers.Del("X-New-Api-Version")
	requestID, gateway := envelopeHeaderInfo(body)
	if requestID == "" {
		return
	}
	origin := ""
	if c.Request != nil {
		origin = c.Request.Header.Get("Origin")
	}
	if status == http.StatusBadRequest || status == http.StatusUnauthorized {
		headers.Del("Vary")
	} else {
		headers.Set("Vary", "Accept-Encoding")
	}
	headers.Del("Access-Control-Allow-Credentials")
	if gateway {
		headers.Del("Access-Control-Allow-Origin")
		headers["X-Tt-Logid"] = []string{requestID}
		return
	}
	headers["X-TT-LOGID"] = []string{requestID}
	if origin != "" {
		headers.Set("Access-Control-Allow-Origin", "*")
	} else {
		headers.Del("Access-Control-Allow-Origin")
	}
}

// WriteOptionsRequest answers an OPTIONS request with the official fixed
// OptionRequest envelope (200, metadata RequestId+Error only) plus the
// official CORS headers when an Origin is present.
func WriteOptionsRequest(c *gin.Context) {
	SetInbound(c, Inbound{RequestID: NewRequestID()})
	body := envelope([]Field{{Key: "RequestId", Value: mustJSON(GetInbound(c).RequestID)}},
		EncodeObject([]Field{
			{Key: "CodeN", Value: mustJSON(100022)},
			{Key: "Code", Value: mustJSON("OptionRequest")},
			{Key: "Message", Value: mustJSON("This is options Request.")},
		}), nil)
	headers := c.Writer.Header()
	headers.Del("X-Oneapi-Request-Id")
	headers.Del("X-New-Api-Version")
	headers["X-Tt-Logid"] = []string{GetInbound(c).RequestID}
	headers.Set("Vary", "Accept-Encoding")
	if c.Request != nil && c.Request.Header.Get("Origin") != "" {
		headers.Set("Access-Control-Allow-Headers", "X-TT-Access, Content-Type, accept, content-disposition, content-range, Cache-Control, X-Use-Boe, X-Date, Authorization, x-security-token, X-Content-Sha256")
		headers.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		headers.Set("Access-Control-Allow-Origin", "*")
	}
	c.Set(contextKeyHeadersApplied, true)
	c.Data(http.StatusOK, jsonContentType, body)
	c.Abort()
}

// WriteContractError writes an official error envelope. Gateway-level errors
// carry {CodeN,Code,Message}; business errors carry {Code,Message,Data}.
// Stage reproduces the official metadata key sets: stage 1 (header-parse
// failures) omits Service/Region even when the scope is known.
func WriteContractError(c *gin.Context, contractErr *ContractError) {
	inbound := GetInbound(c)
	if contractErr.Stage == 1 {
		inbound.Service = ""
		inbound.Region = ""
	}
	writeJSON(c, contractErr.Status, envelope(metadataFields(inbound, inbound.RequestID), contractErr.errorObject(), nil))
}

// WriteError returns a business-level error envelope with Data=null; it is
// used for gateway-specific failures that have no official counterpart.
func WriteError(c *gin.Context, status int, code, message string) {
	WriteContractError(c, &ContractError{Status: status, Code: code, Message: message})
}

// WriteGatewayError returns an official gateway-level error (with CodeN).
func WriteGatewayError(c *gin.Context, status, codeN int, code, message string) {
	WriteContractError(c, &ContractError{Status: status, CodeN: codeN, Code: code, Message: message})
}

// WriteResult returns a successful official envelope around result.
func WriteResult(c *gin.Context, status int, result json.RawMessage) {
	inbound := GetInbound(c)
	writeJSON(c, status, envelope(metadataFields(inbound, inbound.RequestID), nil, result))
}

// WriteRawEnvelope writes an already complete official envelope body.
func WriteRawEnvelope(c *gin.Context, status int, body []byte) {
	writeJSON(c, status, body)
}

// RewriteUpstreamEnvelope rebuilds an upstream response in the official
// layout: ResponseMetadata echoes the inbound request while keeping the
// upstream RequestId and Error object; Result passes through transform.
// Unknown top-level and metadata members are dropped.
func RewriteUpstreamEnvelope(c *gin.Context, body []byte, redactErrorMessage, requireResult bool,
	transform func(json.RawMessage) (json.RawMessage, error)) ([]byte, error) {
	fields, err := ParseObject(body)
	if err != nil {
		return nil, errors.New("invalid upstream response")
	}
	inbound := GetInbound(c)
	requestID := inbound.RequestID
	var errorObject json.RawMessage
	if rawMetadata, ok := LookupField(fields, "ResponseMetadata"); ok && !isJSONNull(rawMetadata) {
		metadata, err := ParseObject(rawMetadata)
		if err != nil {
			return nil, errors.New("invalid upstream response metadata")
		}
		if rawID, ok := LookupField(metadata, "RequestId"); ok {
			var upstreamID string
			if err := json.Unmarshal(rawID, &upstreamID); err != nil {
				return nil, errors.New("invalid upstream request ID")
			}
			if upstreamID != "" {
				requestID = upstreamID
			}
		}
		if rawError, ok := LookupField(metadata, "Error"); ok && !isJSONNull(rawError) {
			errorFields, err := ParseObject(rawError)
			if err != nil {
				return nil, errors.New("invalid upstream response error")
			}
			rawCode, ok := LookupField(errorFields, "Code")
			var code string
			if !ok || json.Unmarshal(rawCode, &code) != nil {
				return nil, errors.New("invalid upstream response error code")
			}
			if redactErrorMessage {
				redacted := []Field{{Key: "Code", Value: rawCode}, {Key: "Message", Value: mustJSON(redactedUpstreamListMessage)}}
				if _, hasData := LookupField(errorFields, "Data"); hasData {
					redacted = append(redacted, Field{Key: "Data", Value: json.RawMessage("null")})
				}
				errorFields = redacted
			}
			errorObject = EncodeObject(errorFields)
		}
	}
	var result json.RawMessage
	if rawResult, ok := LookupField(fields, "Result"); ok && !isJSONNull(rawResult) {
		result = rawResult
		if transform != nil {
			if result, err = transform(rawResult); err != nil {
				return nil, err
			}
		}
	} else if requireResult && errorObject == nil {
		return nil, errors.New("upstream response has no result or error")
	}
	return envelope(metadataFields(inbound, requestID), errorObject, result), nil
}
