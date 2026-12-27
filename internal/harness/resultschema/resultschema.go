// Package resultschema is the small JSON Schema subset a sub-agent's result is
// checked against (H6.1a). It is deliberately not a general validator: the
// supported keywords are the ones a model reliably writes for a result
// (shape, required fields, sizes, ranges, enums), and everything else is
// refused when the schema is compiled instead of being silently ignored, so a
// caller never believes a constraint is enforced when it is not.
//
// No third-party dependency: the subset is small and the failure messages are
// written for a model that has to fix its own output.
package resultschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits. They bound the cost of both compiling a schema and checking a result
// against it, and what the room database keeps.
const (
	MaxSchemaBytes = 16 << 10
	MaxDepth       = 8
	MaxProperties  = 200
	MaxResultBytes = 256 << 10
	// MaxErrors is how many problems one Validate reports; a model fixes a
	// handful at a time and a longer list only burns its context.
	MaxErrors = 10
	// MaxDescriptionChars bounds one "description": it reaches the sub-agent as
	// part of its tool definition, so it is not free text.
	MaxDescriptionChars = 500
	// maxNumberChars and maxExponent keep an exact comparison cheap: a number
	// is expanded to a rational, so neither its digits nor its exponent may
	// grow without bound.
	maxNumberChars = 1000
	maxExponent    = 1000
	// maxDecodeDepth is the nesting the strict decoder follows (the same bound
	// encoding/json uses).
	maxDecodeDepth = 10000
)

// Schema is a compiled schema; safe for concurrent use.
type Schema struct{ root *node }

type node struct {
	typ       string // "" = any type
	props     map[string]*node
	propNames []string // sorted: error order must not depend on map order
	required  []string
	addlProps *bool
	items     *node
	enum      []any
	minItems  *int
	maxItems  *int
	minLength *int
	maxLength *int
	minimum   *bound
	maximum   *bound
	hasEnum   bool
}

// bound is a minimum or maximum, exact; text is how the schema wrote it.
type bound struct {
	value *big.Rat
	text  string
}

var allowedKeys = map[string]bool{
	"type": true, "properties": true, "required": true, "additionalProperties": true,
	"items": true, "enum": true, "description": true,
	"minItems": true, "maxItems": true, "minLength": true, "maxLength": true,
	"minimum": true, "maximum": true,
}

var validTypes = map[string]bool{
	"object": true, "array": true, "string": true, "number": true,
	"integer": true, "boolean": true, "null": true,
}

// dupKeyError says an object repeated a key: encoding/json would silently keep
// the last one, and a schema or a result must not hide a value that way.
type dupKeyError struct{ path, key string }

func (e *dupKeyError) Error() string { return fmt.Sprintf("%s: duplicate key %q", e.path, e.key) }

// decodeJSON reads one JSON value, keeping numbers exact (json.Number) and
// refusing an object that repeats a key.
func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := decodeValue(dec, "$", 1)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder, path string, depth int) (any, error) {
	if depth > maxDecodeDepth {
		return nil, errors.New("exceeded max depth")
	}
	tok, err := dec.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := keyTok.(string)
			if _, dup := obj[key]; dup {
				return nil, &dupKeyError{path: path, key: key}
			}
			val, err := decodeValue(dec, joinPath(path, key), depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = val
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return obj, nil
	case '[':
		list := []any{}
		for dec.More() {
			val, err := decodeValue(dec, fmt.Sprintf("%s[%d]", path, len(list)), depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, val)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return list, nil
	}
	return nil, fmt.Errorf("unexpected %q", delim)
}

// schemaDecodeError words a decode failure for the model that wrote the schema.
func schemaDecodeError(err error) error {
	var dup *dupKeyError
	if errors.As(err, &dup) {
		return fmt.Errorf("schema has a repeated key: %w", err)
	}
	return fmt.Errorf("schema is not valid JSON: %w", err)
}

// parseNumber is n as an exact rational. A number with more than
// maxNumberChars characters or an exponent beyond maxExponent is refused, so
// that checking it can never be made expensive.
func parseNumber(n json.Number) (*big.Rat, error) {
	text := n.String()
	if len(text) > maxNumberChars {
		return nil, fmt.Errorf("number has more than %d characters", maxNumberChars)
	}
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		exp := strings.TrimLeft(text[i+1:], "+-")
		if len(exp) > 4 {
			return nil, fmt.Errorf("number exponent is beyond %d", maxExponent)
		}
		if e, err := strconv.Atoi(exp); err != nil || e > maxExponent {
			return nil, fmt.Errorf("number exponent is beyond %d", maxExponent)
		}
	}
	r, ok := new(big.Rat).SetString(text)
	if !ok {
		return nil, fmt.Errorf("%q is not a number", text)
	}
	return r, nil
}

// Normalize returns raw as compact JSON with object keys sorted, so two
// spellings of one schema compare equal and the stored form is byte-stable.
func Normalize(raw []byte) (string, error) {
	v, err := decodeJSON(raw)
	if err != nil {
		return "", schemaDecodeError(err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

type compiler struct{ properties int }

// Compile checks raw against the supported subset and returns the schema.
// The error text is for the model that wrote the schema, hence English.
func Compile(raw []byte) (*Schema, error) {
	if len(raw) > MaxSchemaBytes {
		return nil, fmt.Errorf("schema is larger than 16 KiB (%d bytes)", len(raw))
	}
	v, err := decodeJSON(raw)
	if err != nil {
		return nil, schemaDecodeError(err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("schema must be a JSON object")
	}
	c := &compiler{}
	n, err := c.node(obj, "$", 1)
	if err != nil {
		return nil, err
	}
	if n.typ != "object" {
		return nil, errors.New(`root schema must have "type": "object"`)
	}
	return &Schema{root: n}, nil
}

func (c *compiler) node(obj map[string]any, path string, depth int) (*node, error) {
	if depth > MaxDepth {
		return nil, fmt.Errorf("%s: schema depth is more than %d levels", path, MaxDepth)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !allowedKeys[k] {
			return nil, fmt.Errorf("unsupported: %s (at %s)", k, path)
		}
	}
	n := &node{}
	if v, ok := obj["type"]; ok {
		s, isString := v.(string)
		if !isString {
			return nil, fmt.Errorf(`%s: "type" must be a single string`, path)
		}
		if !validTypes[s] {
			return nil, fmt.Errorf(`%s: unknown type %q`, path, s)
		}
		n.typ = s
	}
	if v, ok := obj["description"]; ok {
		text, isString := v.(string)
		if !isString {
			return nil, fmt.Errorf(`%s: "description" must be a string`, path)
		}
		if utf8.RuneCountInString(text) > MaxDescriptionChars {
			return nil, fmt.Errorf(`%s: "description" is longer than %d characters`, path, MaxDescriptionChars)
		}
		// The text becomes part of a tool definition: no line breaks or other
		// control characters to hide instructions in.
		if strings.ContainsFunc(text, unicode.IsControl) {
			return nil, fmt.Errorf(`%s: "description" contains a control character`, path)
		}
	}
	if v, ok := obj["properties"]; ok {
		props, isObj := v.(map[string]any)
		if !isObj {
			return nil, fmt.Errorf(`%s: "properties" must be an object`, path)
		}
		n.props = make(map[string]*node, len(props))
		for name := range props {
			n.propNames = append(n.propNames, name)
		}
		sort.Strings(n.propNames)
		for _, name := range n.propNames {
			c.properties++
			if c.properties > MaxProperties {
				return nil, fmt.Errorf("schema has more than %d properties", MaxProperties)
			}
			sub, isObj := props[name].(map[string]any)
			if !isObj {
				return nil, fmt.Errorf("%s: property schema must be an object", joinPath(path, name))
			}
			child, err := c.node(sub, joinPath(path, name), depth+1)
			if err != nil {
				return nil, err
			}
			n.props[name] = child
		}
	}
	if v, ok := obj["required"]; ok {
		list, isList := v.([]any)
		if !isList {
			return nil, fmt.Errorf(`%s: "required" must be an array of strings`, path)
		}
		for _, item := range list {
			s, isString := item.(string)
			if !isString {
				return nil, fmt.Errorf(`%s: "required" must be an array of strings`, path)
			}
			n.required = append(n.required, s)
		}
	}
	if v, ok := obj["additionalProperties"]; ok {
		b, isBool := v.(bool)
		if !isBool {
			return nil, fmt.Errorf(`%s: "additionalProperties" must be a boolean (a schema is not supported)`, path)
		}
		n.addlProps = &b
	}
	if v, ok := obj["items"]; ok {
		sub, isObj := v.(map[string]any)
		if !isObj {
			return nil, fmt.Errorf(`%s: "items" must be a single schema object (tuple form is not supported)`, path)
		}
		child, err := c.node(sub, path+"[]", depth+1)
		if err != nil {
			return nil, err
		}
		n.items = child
	}
	if v, ok := obj["enum"]; ok {
		list, isList := v.([]any)
		if !isList || len(list) == 0 {
			return nil, fmt.Errorf(`%s: "enum" must be a non-empty array of primitive values`, path)
		}
		for _, item := range list {
			switch x := item.(type) {
			case json.Number:
				if _, err := parseNumber(x); err != nil {
					return nil, fmt.Errorf(`%s: "enum" number %s is out of range: %v`, path, x, err)
				}
			case string, bool, nil:
			default:
				return nil, fmt.Errorf(`%s: "enum" values must be strings, numbers, booleans or null`, path)
			}
		}
		n.enum, n.hasEnum = list, true
	}
	var err error
	if n.minItems, err = nonNegInt(obj, "minItems", path); err != nil {
		return nil, err
	}
	if n.maxItems, err = nonNegInt(obj, "maxItems", path); err != nil {
		return nil, err
	}
	if n.minLength, err = nonNegInt(obj, "minLength", path); err != nil {
		return nil, err
	}
	if n.maxLength, err = nonNegInt(obj, "maxLength", path); err != nil {
		return nil, err
	}
	if n.minimum, err = number(obj, "minimum", path); err != nil {
		return nil, err
	}
	if n.maximum, err = number(obj, "maximum", path); err != nil {
		return nil, err
	}
	if n.minItems != nil && n.maxItems != nil && *n.minItems > *n.maxItems {
		return nil, fmt.Errorf("%s: minItems is greater than maxItems", path)
	}
	if n.minLength != nil && n.maxLength != nil && *n.minLength > *n.maxLength {
		return nil, fmt.Errorf("%s: minLength is greater than maxLength", path)
	}
	if n.minimum != nil && n.maximum != nil && n.minimum.value.Cmp(n.maximum.value) > 0 {
		return nil, fmt.Errorf("%s: minimum is greater than maximum", path)
	}
	return n, nil
}

func nonNegInt(obj map[string]any, key, path string) (*int, error) {
	v, ok := obj[key]
	if !ok {
		return nil, nil
	}
	if num, isNum := v.(json.Number); isNum {
		if r, err := parseNumber(num); err == nil && r.IsInt() && r.Sign() >= 0 && r.Cmp(big.NewRat(1<<31, 1)) < 0 {
			i := int(r.Num().Int64())
			return &i, nil
		}
	}
	return nil, fmt.Errorf("%s: %q must be a non-negative integer", path, key)
}

func number(obj map[string]any, key, path string) (*bound, error) {
	v, ok := obj[key]
	if !ok {
		return nil, nil
	}
	if num, isNum := v.(json.Number); isNum {
		if r, err := parseNumber(num); err == nil {
			return &bound{value: r, text: num.String()}, nil
		}
	}
	return nil, fmt.Errorf("%s: %q must be a number", path, key)
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// joinPath renders $.a.b for plain names and $["a b"] for any other.
func joinPath(path, name string) string {
	if identRe.MatchString(name) {
		return path + "." + name
	}
	return path + "[" + strconv.Quote(name) + "]"
}

// Validate checks one JSON document against the schema and returns what is
// wrong with it, at most MaxErrors lines of "<path>: <reason>". Empty means
// valid.
func (s *Schema) Validate(raw []byte) []string {
	if len(raw) > MaxResultBytes {
		return []string{"$: result is larger than 256 KiB"}
	}
	v, err := decodeJSON(raw)
	var dup *dupKeyError
	if errors.As(err, &dup) {
		return []string{dup.Error()}
	}
	if err != nil {
		return []string{"$: not valid JSON: " + err.Error()}
	}
	r := &report{}
	s.root.validate(v, "$", r)
	return r.errs
}

type report struct{ errs []string }

func (r *report) full() bool { return len(r.errs) >= MaxErrors }

func (r *report) add(path, format string, args ...any) {
	if !r.full() {
		r.errs = append(r.errs, path+": "+fmt.Sprintf(format, args...))
	}
}

// kind names v's JSON type; num is v's exact value when v is a number.
func kind(v any, num *big.Rat) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if num != nil && num.IsInt() {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}

func (n *node) validate(v any, path string, r *report) {
	if r.full() {
		return
	}
	var num *big.Rat
	if text, isNum := v.(json.Number); isNum {
		var err error
		if num, err = parseNumber(text); err != nil {
			r.add(path, "%v", err)
			return
		}
	}
	got := kind(v, num)
	if n.typ != "" {
		ok := got == n.typ || (n.typ == "number" && got == "integer")
		if !ok {
			r.add(path, "expected %s, got %s", n.typ, got)
			return
		}
	}
	if n.hasEnum && !inEnum(n.enum, v, num) {
		r.add(path, "not one of the allowed enum values")
	}
	switch x := v.(type) {
	case map[string]any:
		n.validateObject(x, path, r)
	case []any:
		if n.minItems != nil && len(x) < *n.minItems {
			r.add(path, "fewer than minItems %d", *n.minItems)
		}
		if n.maxItems != nil && len(x) > *n.maxItems {
			r.add(path, "more than maxItems %d", *n.maxItems)
		}
		if n.items != nil {
			for i, item := range x {
				n.items.validate(item, fmt.Sprintf("%s[%d]", path, i), r)
			}
		}
	case string:
		length := utf8.RuneCountInString(x)
		if n.minLength != nil && length < *n.minLength {
			r.add(path, "shorter than minLength %d", *n.minLength)
		}
		if n.maxLength != nil && length > *n.maxLength {
			r.add(path, "longer than maxLength %d", *n.maxLength)
		}
	case json.Number:
		if n.minimum != nil && num.Cmp(n.minimum.value) < 0 {
			r.add(path, "less than minimum %s", n.minimum.text)
		}
		if n.maximum != nil && num.Cmp(n.maximum.value) > 0 {
			r.add(path, "greater than maximum %s", n.maximum.text)
		}
	}
}

func (n *node) validateObject(obj map[string]any, path string, r *report) {
	for _, name := range n.required {
		if _, ok := obj[name]; !ok {
			r.add(joinPath(path, name), "required property is missing")
		}
	}
	for _, name := range n.propNames {
		if val, ok := obj[name]; ok {
			n.props[name].validate(val, joinPath(path, name), r)
		}
	}
	if n.addlProps != nil && !*n.addlProps {
		names := make([]string, 0, len(obj))
		for name := range obj {
			if _, declared := n.props[name]; !declared {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			r.add(joinPath(path, name), "additional property is not allowed")
		}
	}
}

func inEnum(enum []any, v any, num *big.Rat) bool {
	for _, e := range enum {
		if en, ok := e.(json.Number); ok {
			if num == nil {
				continue
			}
			if want, err := parseNumber(en); err == nil && want.Cmp(num) == 0 {
				return true
			}
			continue
		}
		if e == v {
			return true
		}
	}
	return false
}
