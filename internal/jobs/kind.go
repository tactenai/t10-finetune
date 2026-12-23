// Package jobs is the job machinery the t10 module, the review app and the CLI share: kinds
// and their inputs, lock keys, the run of one claimed job (heartbeat, cancel, log, estimate
// pass, finish) and the confirmation of an estimate. The jobs themselves are rows of the
// store's jobs table (curation).
package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"t10-finetune/internal/ops"
)

// Kind is one kind of job, checked against a host's project scope S.
type Kind[S any] struct {
	// Fields are the input fields the kind accepts.
	Fields []string
	// Defaults are the values a field has when it isn't given, as JSON gives them.
	Defaults map[string]any
	// Types are each given field's type, for a form: bool, int, number, list or string.
	Types map[string]string
	// Check refuses inputs the kind doesn't take, or that name something outside the project.
	Check func(ctx context.Context, sc S, in json.RawMessage) error
	// Run checks the inputs again and runs the operation, in the project's folder.
	Run func(ctx context.Context, sc S, e *ops.Env, in json.RawMessage) (any, error)
	// Fix, for a kind that has it, adds to checked inputs what must not change before it runs.
	Fix func(sc S, in json.RawMessage) (json.RawMessage, error)
}

// NewKind makes a kind whose inputs are defaults overlaid with what was given. Fields tagged
// given:"never" are kept by the host in a job and can't be given by a person.
func NewKind[S, T any](defaults T, check func(context.Context, S, T) error, run func(context.Context, S, *ops.Env, T) (any, error)) Kind[S] {
	given, kept := JSONFields(reflect.TypeFor[T]())
	k := Kind[S]{Fields: given, Defaults: map[string]any{}, Types: FieldTypes(reflect.TypeFor[T]())}
	if b, err := json.Marshal(defaults); err == nil {
		json.Unmarshal(b, &k.Defaults)
	}
	parse := func(ctx context.Context, sc S, in json.RawMessage, fields []string) (T, error) {
		x := defaults
		if err := DecodeInputs(in, fields, &x); err != nil {
			return x, err
		}
		return x, check(ctx, sc, x)
	}
	k.Check = func(ctx context.Context, sc S, in json.RawMessage) error {
		_, err := parse(ctx, sc, in, given)
		return err
	}
	k.Run = func(ctx context.Context, sc S, e *ops.Env, in json.RawMessage) (any, error) {
		x, err := parse(ctx, sc, in, slices.Concat(given, kept))
		if err != nil {
			return nil, err
		}
		return run(ctx, sc, e, x)
	}
	return k
}

// JSONFields are the JSON names of a struct's fields, with its embedded structs' own: those a
// person may give, and those only the host keeps in a job.
func JSONFields(t reflect.Type) (given, kept []string) {
	for _, f := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "" || name == "-":
		case f.Tag.Get("given") == "never":
			kept = append(kept, name)
		default:
			given = append(given, name)
		}
	}
	slices.Sort(given)
	return given, kept
}

// FieldTypes are a struct's JSON fields' types, as a form shows them: bool, int, number, list
// (of strings) or string.
func FieldTypes(t reflect.Type) map[string]string {
	m := map[string]string{}
	for _, f := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" || f.Anonymous {
			continue
		}
		switch f.Type.Kind() {
		case reflect.Bool:
			m[name] = "bool"
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			m[name] = "int"
		case reflect.Float32, reflect.Float64:
			m[name] = "number"
		case reflect.Slice:
			m[name] = "list"
		default:
			m[name] = "string"
		}
	}
	return m
}

// ErrInvalidInputs is for inputs a job's kind doesn't take.
var ErrInvalidInputs = errors.New("invalid inputs")

// FieldError is a problem with one input field, so a form can show it beside that field. It is
// still the error it wraps (ErrInvalidInputs, or not found) for an API.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string { return e.Err.Error() }
func (e *FieldError) Unwrap() error { return e.Err }

// OnField marks err, if any, as a problem with field.
func OnField(field string, err error) error {
	if err == nil {
		return nil
	}
	return &FieldError{field, err}
}

// Invalid is a problem with field's value.
func Invalid(field, format string, a ...any) error {
	return OnField(field, fmt.Errorf("%w: "+format, append([]any{ErrInvalidInputs}, a...)...))
}

// DecodeInputs reads a job's inputs into into, refusing any field but the kind's.
func DecodeInputs(in json.RawMessage, fields []string, into any) error {
	if len(in) == 0 {
		return nil
	}
	var given map[string]json.RawMessage
	if err := json.Unmarshal(in, &given); err != nil {
		return fmt.Errorf("%w: they must be a JSON object", ErrInvalidInputs)
	}
	var unknown []string
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if !slices.Contains(fields, name) {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("%w: this job doesn't take %s (it takes %s)", ErrInvalidInputs, strings.Join(unknown, ", "), strings.Join(fields, ", "))
	}
	if err := json.Unmarshal(in, into); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInputs, err)
	}
	return nil
}

// WithKey is the JSON object in with key set to v, or left out when v is nil.
func WithKey(in json.RawMessage, key string, v any) (json.RawMessage, error) {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if delete(m, key); v != nil {
		m[key] = v
	}
	return json.Marshal(m)
}

// SameJSONObject reports whether a and b hold the same JSON, whatever their spacing and key order.
func SameJSONObject(a, b json.RawMessage) bool {
	var x, y any
	json.Unmarshal(a, &x)
	json.Unmarshal(b, &y)
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return string(xa) == string(ya)
}
