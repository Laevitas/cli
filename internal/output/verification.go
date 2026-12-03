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
	// and unverified fields exist, those keys are recursively stripped from `.data`
	// (or unwrapped top-level payload keys).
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

var envelopeReservedKeys = map[string]bool{
	"meta":        true,
	"metadata":    true,
	"success":     true,
	"count":       true,
	"next_cursor": true,
}

// ApplyVerification inspects meta.verification / metadata.verification (both at
// top level and nested inside a JSON object `.data`), scrubs any private
// metadata keys, sanitizes verification strictly to field -> bool, hoists
// verification into top-level `meta`, and when verifiedOnly is true recursively
// strips unverified field keys from the data payload.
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

	modified := false
	var sanitized map[string]bool

	// Helper to inspect and scrub a meta/metadata JSON object map.
	scrubAndExtract := func(rawObj json.RawMessage) (map[string]json.RawMessage, map[string]bool, bool) {
		var m map[string]json.RawMessage
		if len(bytes.TrimSpace(rawObj)) == 0 || json.Unmarshal(rawObj, &m) != nil || m == nil {
			return nil, nil, false
		}
		changed := false
		for k := range m {
			if isPrivateMetaKey(k) {
				delete(m, k)
				changed = true
			}
		}
		var ver map[string]bool
		if verRaw, ok := m["verification"]; ok {
			ver = sanitizeVerificationMap(verRaw)
			if len(ver) == 0 {
				delete(m, "verification")
				changed = true
			} else if cleanVer, err := json.Marshal(ver); err == nil {
				if !bytes.Equal(bytes.TrimSpace(verRaw), cleanVer) {
					m["verification"] = cleanVer
					changed = true
				}
			}
		}
		return m, ver, changed
	}

	// 1. Scrub top-level "meta" and "metadata" (both may coexist).
	var topMeta map[string]json.RawMessage
	if m, ver, ch := scrubAndExtract(top["meta"]); m != nil {
		topMeta = m
		if ch {
			modified = true
		}
		if len(ver) > 0 {
			sanitized = ver
		}
	}
	var topMetadata map[string]json.RawMessage
	if m, ver, ch := scrubAndExtract(top["metadata"]); m != nil {
		topMetadata = m
		if ch {
			modified = true
		}
		if len(sanitized) == 0 && len(ver) > 0 {
			sanitized = ver
		}
		// If we found verification in metadata, hoist it to top-level meta later
		// and avoid leaving raw/duplicate metadata.verification behind when meta exists.
		if ch {
			if clean, err := json.Marshal(m); err == nil {
				top["metadata"] = clean
			}
		}
	}

	// 2. Inspect nested data.meta / data.metadata when top["data"] is a JSON object
	// (e.g. endpoints returning {"data": {"summary": ..., "meta": {"verification": ...}}}).
	if dataRaw, hasData := top["data"]; hasData {
		dTrim := bytes.TrimSpace(dataRaw)
		if len(dTrim) > 0 && dTrim[0] == '{' {
			var dataObj map[string]json.RawMessage
			if json.Unmarshal(dTrim, &dataObj) == nil && dataObj != nil {
				dataChanged := false
				for _, nestedKey := range []string{"meta", "metadata"} {
					if nestedRaw, ok := dataObj[nestedKey]; ok {
						nm, nver, nch := scrubAndExtract(nestedRaw)
						if nm != nil {
							if len(sanitized) == 0 && len(nver) > 0 {
								sanitized = nver
							}
							if len(nver) > 0 {
								// Hoisted to top-level meta; remove nested verification duplicate.
								delete(nm, "verification")
								nch = true
							}
							if nch {
								dataChanged = true
								if len(nm) == 0 {
									delete(dataObj, nestedKey)
								} else if cleanNM, err := json.Marshal(nm); err == nil {
									dataObj[nestedKey] = cleanNM
								}
							}
						}
					}
				}
				if dataChanged {
					if cleanData, err := json.Marshal(dataObj); err == nil {
						top["data"] = cleanData
						modified = true
					}
				}
			}
		}
	}

	if len(sanitized) > 0 {
		res.Verification = sanitized
		if topMeta == nil {
			topMeta = map[string]json.RawMessage{}
		}
		if cleanVer, err := json.Marshal(sanitized); err == nil {
			topMeta["verification"] = cleanVer
			modified = true
		}
		if topMetadata != nil {
			delete(topMetadata, "verification")
			if len(topMetadata) == 0 {
				delete(top, "metadata")
			} else if cleanMD, err := json.Marshal(topMetadata); err == nil {
				top["metadata"] = cleanMD
			}
		}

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

		if verifiedOnly && len(unverified) > 0 {
			res.WithheldFields = append([]string(nil), unverified...)
			if wfBytes, err := json.Marshal(res.WithheldFields); err == nil {
				topMeta["withheld_fields"] = wfBytes
			}
			if dataRaw, hasData := top["data"]; hasData && len(bytes.TrimSpace(dataRaw)) > 0 {
				top["data"] = stripKeysRaw(dataRaw, dropSet)
			} else {
				// Unwrapped object shape (e.g. options flow: {summary, buckets, notable_trades, metadata})
				for k, v := range top {
					if envelopeReservedKeys[k] {
						continue
					}
					if dropSet[k] {
						delete(top, k)
						continue
					}
					top[k] = stripKeysRaw(v, dropSet)
				}
			}
			modified = true
		}
	}

	if topMeta != nil && modified {
		if len(topMeta) == 0 {
			delete(top, "meta")
		} else if cleanMeta, err := json.Marshal(topMeta); err == nil {
			top["meta"] = cleanMeta
		}
	}

	if modified {
		if updated, err := json.Marshal(top); err == nil {
			res.Data = updated
		}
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
// field -> bool, stripping any internal IDs (metric:..., conflict:..., issue:...)
// or extra descriptor fields.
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
	if strings.HasPrefix(low, "metric:") || strings.HasPrefix(low, "conflict:") || strings.HasPrefix(low, "issue:") {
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
