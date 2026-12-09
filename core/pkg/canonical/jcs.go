// Package canonical implements RFC 8785 JSON Canonicalization Scheme (JCS)
// for the subset of JSON that Oprelease.ai release objects use.
//
// Restrictions beyond RFC 8785, chosen so that every value has exactly one
// byte representation and no parser can disagree about it:
//   - numbers must be integers in the IEEE-754 safe range (|n| <= 2^53-1);
//     floats are rejected rather than formatted.
//   - duplicate object keys are rejected (RFC 8259 leaves them undefined).
//   - input must be valid UTF-8.
package canonical

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const maxSafeInt = 1<<53 - 1

var (
	ErrInvalidUTF8   = errors.New("canonical: input is not valid UTF-8")
	ErrDuplicateKey  = errors.New("canonical: duplicate object key")
	ErrNonInteger    = errors.New("canonical: only integer numbers are allowed")
	ErrUnsafeInteger = errors.New("canonical: integer outside IEEE-754 safe range")
	ErrTrailingData  = errors.New("canonical: trailing data after JSON value")
)

// Marshal encodes v with encoding/json and returns its canonical form.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return Canonicalize(bytes.TrimRight(buf.Bytes(), "\n"))
}

// Canonicalize parses raw JSON strictly and re-emits it in canonical form.
func Canonicalize(raw []byte) ([]byte, error) {
	val, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := encode(&out, val); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Parse decodes raw JSON into generic values (map[string]any, []any, string,
// json.Number, bool, nil), rejecting duplicate keys and invalid UTF-8.
func Parse(raw []byte) (any, error) {
	if !utf8.Valid(raw) {
		return nil, ErrInvalidUTF8
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	val, err := parseValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrTrailingData
	}
	return val, nil
}

// StrictUnmarshal decodes raw JSON into v after checking that it is free of
// duplicate keys and unknown fields. Use it for every security-relevant decode.
func StrictUnmarshal(raw []byte, v any) error {
	if _, err := Parse(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return ErrTrailingData
	}
	return nil
}

func parseValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := map[string]any{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k := kt.(string)
				if _, dup := obj[k]; dup {
					return nil, fmt.Errorf("%w: %q", ErrDuplicateKey, k)
				}
				v, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				obj[k] = v
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				v, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
		return nil, fmt.Errorf("canonical: unexpected delimiter %v", t)
	default:
		return tok, nil
	}
}

func encode(w *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		w.WriteString("null")
	case bool:
		if t {
			w.WriteString("true")
		} else {
			w.WriteString("false")
		}
	case json.Number:
		s := t.String()
		if strings.ContainsAny(s, ".eE") {
			return fmt.Errorf("%w: %s", ErrNonInteger, s)
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n > maxSafeInt || n < -maxSafeInt {
			return fmt.Errorf("%w: %s", ErrUnsafeInteger, s)
		}
		w.WriteString(strconv.FormatInt(n, 10)) // normalises "-0" to "0"
	case string:
		encodeString(w, t)
	case []any:
		w.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				w.WriteByte(',')
			}
			if err := encode(w, e); err != nil {
				return err
			}
		}
		w.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return lessUTF16(keys[i], keys[j]) })
		w.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				w.WriteByte(',')
			}
			encodeString(w, k)
			w.WriteByte(':')
			if err := encode(w, t[k]); err != nil {
				return err
			}
		}
		w.WriteByte('}')
	default:
		return fmt.Errorf("canonical: unsupported type %T", v)
	}
	return nil
}

// lessUTF16 orders keys by UTF-16 code units as RFC 8785 §3.2.3 requires.
func lessUTF16(a, b string) bool {
	ua, ub := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}

func encodeString(w *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	w.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			w.WriteString(`\"`)
		case '\\':
			w.WriteString(`\\`)
		case '\b':
			w.WriteString(`\b`)
		case '\f':
			w.WriteString(`\f`)
		case '\n':
			w.WriteString(`\n`)
		case '\r':
			w.WriteString(`\r`)
		case '\t':
			w.WriteString(`\t`)
		default:
			if r < 0x20 {
				w.WriteString(`\u00`)
				w.WriteByte(hex[r>>4])
				w.WriteByte(hex[r&0xf])
			} else {
				w.WriteRune(r)
			}
		}
	}
	w.WriteByte('"')
}
