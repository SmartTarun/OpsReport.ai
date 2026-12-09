package canonical

import (
	"errors"
	"testing"
)

func TestCanonicalize_RFC8785Vectors(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"whitespace and key order", `{ "b" : 1, "a" : [true, false, null] }`, `{"a":[true,false,null],"b":1}`},
		// RFC 8785 §3.2.2.2 string escaping example.
		{"string escaping", `{"string":"\u20ac$\u000F\u000aA'\u0042\u0022\u005c\\\"\/"}`,
			"{\"string\":\"€$\\u000f\\nA'B\\\"\\\\\\\\\\\"/\"}"},
		// RFC 8785 §3.2.3 sort order example: UTF-16 code-unit ordering.
		{"utf16 key ordering",
			`{"\u20ac":"Euro Sign","\r":"Carriage Return","\ufb33":"Hebrew Letter Dalet With Dagesh","1":"One","\ud83d\ude00":"Emoji: Grinning Face","\u0080":"Control","\u00f6":"Latin Small Letter O With Diaeresis"}`,
			"{\"\\r\":\"Carriage Return\",\"1\":\"One\",\"\u0080\":\"Control\",\"\u00f6\":\"Latin Small Letter O With Diaeresis\",\"\u20ac\":\"Euro Sign\",\"\U0001F600\":\"Emoji: Grinning Face\",\"\ufb33\":\"Hebrew Letter Dalet With Dagesh\"}"},
		{"html not escaped", `{"x":"<a&b>"}`, `{"x":"<a&b>"}`},
		{"negative zero normalised", `[-0, 9007199254740991]`, `[0,9007199254740991]`},
		{"nested", `{"z":{"y":[{"b":2,"a":1}]},"a":""}`, `{"a":"","z":{"y":[{"a":1,"b":2}]}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Canonicalize([]byte(c.in))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(got) != c.want {
				t.Fatalf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestCanonicalize_Rejects(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want error
	}{
		{"duplicate key", []byte(`{"a":1,"a":2}`), ErrDuplicateKey},
		{"nested duplicate key", []byte(`{"x":{"k":1,"k":1}}`), ErrDuplicateKey},
		{"float", []byte(`{"a":1.5}`), ErrNonInteger},
		{"exponent", []byte(`{"a":1e3}`), ErrNonInteger},
		{"unsafe integer", []byte(`{"a":9007199254740992}`), ErrUnsafeInteger},
		{"invalid utf8", []byte("{\"a\":\"\xff\"}"), ErrInvalidUTF8},
		{"trailing data", []byte(`{"a":1} {"b":2}`), ErrTrailingData},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Canonicalize(c.in)
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestCanonicalize_Idempotent(t *testing.T) {
	in := []byte(`{"b":[3,2,1],"a":{"d":"\u00e9","c":null}}`)
	once, err := Canonicalize(in)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := Canonicalize(once)
	if err != nil {
		t.Fatal(err)
	}
	if string(once) != string(twice) {
		t.Fatalf("not idempotent: %s vs %s", once, twice)
	}
}

func TestStrictUnmarshal_RejectsUnknownFieldsAndDuplicates(t *testing.T) {
	type T struct {
		A string `json:"a"`
	}
	var v T
	if err := StrictUnmarshal([]byte(`{"a":"x","b":1}`), &v); err == nil {
		t.Fatal("expected unknown field rejection")
	}
	if err := StrictUnmarshal([]byte(`{"a":"x","a":"y"}`), &v); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("expected duplicate key rejection, got %v", err)
	}
	if err := StrictUnmarshal([]byte(`{"a":"x"}`), &v); err != nil || v.A != "x" {
		t.Fatalf("valid decode failed: %v %+v", err, v)
	}
}
