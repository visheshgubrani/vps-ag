// Package secret owns the wrapper type that keeps tokens and secret values out of logs and output.
package secret

import "log/slog"

const redacted = "[redacted]"

// Value holds a secret. Every formatting and encoding path prints [redacted];
// only Reveal returns the raw value.
type Value struct {
	raw string
}

// New wraps raw.
func New(raw string) Value { return Value{raw: raw} }

// Reveal returns the raw value, for the few places that must store or send it.
func (v Value) Reveal() string { return v.raw }

// Empty reports whether the value is unset.
func (v Value) Empty() bool { return v.raw == "" }

// String implements fmt.Stringer.
func (v Value) String() string { return redacted }

// GoString implements fmt.GoStringer, so %#v is redacted too.
func (v Value) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (v Value) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText implements encoding.TextMarshaler, which covers JSON and YAML encoders.
func (v Value) MarshalText() ([]byte, error) { return []byte(redacted), nil }
