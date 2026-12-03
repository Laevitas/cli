package output

import (
	"bytes"
	"encoding/json"
	"io"
	"sort"
	"strings"
)

// VerificationResult carries the sanitized verification state extracted from
// an API response's meta.verification (or metadata.verification) block.
type VerificationResult struct {
	// Data is the possibly modified raw JSON response. When verifiedOnly is true
	// and unverified fields exist, those keys are recursively stripped from `.data`.
	Data []byte

	// Verification maps metric field name -> verified bool. Any internal IDs
	// or non-boolean annotations from upstream metadata are stripped.
	Verification map[string]bool

	// WithheldFields lists sorted field names stripped from `.data` because
	// verified == false while verified-only mode was active.
	WithheldFields []string

	// UnverifiedFields lists all sorted field names where verified == false.
	// Used in human table mode (when verified-only is false) to mark headers.
	UnverifiedFields []string
}

// ApplyVerification inspects meta.verification (or metadata.verification) on raw
// JSON bytes, sanitizes the map to strictly field -> bool (removing any internal
// metric/conflict identifiers), and when verifiedOnly is true recursively strips
// unverified field keys from `.data`.
//
// If raw has no verification metadata or is not a JSON object, it returns raw
// unchanged with empty maps/slices.
func ApplyVerification(raw []byte, verifiedOnly bool) VerificationResult {
	res := VerificationResult{Data: raw}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return res
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return res
	}

	metaKey := ""
	var metaRaw json.RawMessage
	if m, ok := top["meta"]; ok && len(bytes.TrimSpace(m)) > 0 {
		metaKey = "meta"
		metaRaw = m
	} else if m, ok := top["metadata"]; ok && len(bytes.TrimSpace(m)) > 0 {
		metaKey = "metadata"
		metaRaw = m
	}
	if metaKey == "" {
		return res
	}

	var metaMap map[string]json.RawMessage
	if err := json.Unmarshal(metaRaw, &metaMap); err != nil {
		return res
	}

	verRaw, hasVer := metaMap["verification"]
	if !hasVer || len(bytes.TrimSpace(verRaw)) == 0 {
		return res
	}

	sanitized := sanitizeVerificationMap(verRaw)
	if len(sanitized) == 0 {
		return res
	}
	res.Verification = sanitized

	dropSet := make(map[string]bool)
	var unverified []string
	for field, ok := range sanitized {
		if !ok {
			unverified = append(unverified, field)
			dropSet[field] = true
		}
	}
	sort.Strings(unverified)
	res.UnverifiedFields = unverified

	// Rewrite meta.verification to the strictly sanitized field -> bool map and
	// remove any internal definition/conflict keys from meta.
	if cleanVer, err := json.Marshal(sanitized); err == nil {
		metaMap["verification"] = cleanVer
	}
	for k := range metaMap {
		if isPrivateMetaKey(k) {
			delete(metaMap, k)
		}
	}

	if verifiedOnly && len(unverified) > 0 {
		res.WithheldFields = append([]string(nil), unverified...)
		if wfBytes, err := json.Marshal(res.WithheldFields); err == nil {
			metaMap["withheld_fields"] = wfBytes
		}
		if dataRaw, ok := top["data"]; ok && len(bytes.TrimSpace(dataRaw)) > 0 {
			top["data"] = stripKeysRaw(dataRaw, dropSet)
		}
	}

	if cleanMeta, err := json.Marshal(metaMap); err == nil {
		top[metaKey] = cleanMeta
	}

	if updated, err := json.Marshal(top); err == nil {
		res.Data = updated
	}
	return res
}

// SanitizeMetaMap scrubs private/internal keys from an arbitrary meta map and
// replaces any verification field with a clean field -> bool map.
func SanitizeMetaMap(meta map[string]interface{}) {
	if meta == nil {
		return
	}
	for k := range meta {
		if isPrivateMetaKey(k) {
			delete(meta, k)
		}
	}
	if rawVer, ok := meta["verification"]; ok {
		if b, err := json.Marshal(rawVer); err == nil {
			clean := sanitizeVerificationMap(b)
			if len(clean) > 0 {
				meta["verification"] = clean
			} else {
				delete(meta, "verification")
			}
		}
	}
}

// sanitizeVerificationMap parses upstream verification payloads into strictly
// field -> bool, stripping any internal IDs (metric:..., conflict:...) or
// extra descriptor fields.
func sanitizeVerificationMap(raw json.RawMessage) map[string]bool {
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	out := make(map[string]bool, len(entries))
	for k, v := range entries {
		if k == "" || isPrivateIdentifier(k) {
			continue
		}
		var b bool
		if err := json.Unmarshal(v, &b); err == nil {
			out[k] = b
			continue
		}
		// Tolerate object entries like {"verified": true, ...} while dropping
		// all non-boolean annotations.
		var obj struct {
			Verified *bool `json:"verified"`
		}
		if err := json.Unmarshal(v, &obj); err == nil && obj.Verified != nil {
			out[k] = *obj.Verified
		}
	}
	return out
}

func isPrivateMetaKey(k string) bool {
	return isPrivateIdentifier(k)
}

func isPrivateIdentifier(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if strings.Contains(low, "ontology") {
		return true
	}
	if strings.HasPrefix(low, "metric:") || strings.HasPrefix(low, "conflict:") {
		return true
	}
	return false
}

// stripKeysRaw recursively removes any object keys present in drop from raw
// JSON, preserving key order and exact numeric literals.
func stripKeysRaw(raw json.RawMessage, drop map[string]bool) json.RawMessage {
	if len(drop) == 0 {
		return raw
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw
	}
	switch trimmed[0] {
	case '{':
		return stripKeysObject(trimmed, drop)
	case '[':
		return stripKeysArray(trimmed, drop)
	default:
		return raw
	}
}

func stripKeysObject(raw []byte, drop map[string]bool) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return raw
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return raw
	}

	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return raw
		}
		key, ok := keyTok.(string)
		if !ok {
			return raw
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			if err == io.EOF {
				break
			}
			return raw
		}
		if drop[key] {
			continue
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		kb, err := json.Marshal(key)
		if err != nil {
			return raw
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(stripKeysRaw(val, drop))
	}
	// Consume closing '}'
	_, _ = dec.Token()
	buf.WriteByte('}')
	return buf.Bytes()
}

func stripKeysArray(raw []byte, drop map[string]bool) json.RawMessage {
	var elems []json.RawMessage
	if err := json.Unmarshal(raw, &elems); err != nil {
		return raw
	}
	var buf bytes.Buffer
	buf.WriteByte('[')
	for i, elem := range elems {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(stripKeysRaw(elem, drop))
	}
	buf.WriteByte(']')
	return buf.Bytes()
}
