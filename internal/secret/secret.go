package secret

import "log/slog"

type Secret string

func (Secret) String() string               { return "<secret>" }
func (Secret) GoString() string             { return "<secret>" }
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"<secret>"`), nil }
func (Secret) LogValue() slog.Value         { return slog.StringValue("<secret>") }

func (s Secret) Reveal() string { return string(s) }
