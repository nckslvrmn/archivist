package api

import "testing"

func TestUnmaskSensitiveFieldsKeepsBlankSecrets(t *testing.T) {
	old := map[string]any{"bucket": "b", "secret_access_key": "REAL-SECRET", "access_key_id": "AKIAREAL"}

	cases := []struct {
		name string
		in   map[string]any
		want string
	}{
		// The form handler drops empty values, so a secret left blank never
		// reaches the map at all.
		{name: "blank secret omitted", in: map[string]any{"bucket": "b"}, want: "REAL-SECRET"},
		{name: "masked secret", in: map[string]any{"bucket": "b", "secret_access_key": "REA***"}, want: "REAL-SECRET"},
		{name: "new secret", in: map[string]any{"bucket": "b", "secret_access_key": "NEW-SECRET"}, want: "NEW-SECRET"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := unmaskSensitiveFields(tc.in, old)
			if got["secret_access_key"] != tc.want {
				t.Errorf("secret_access_key = %v, want %q", got["secret_access_key"], tc.want)
			}
		})
	}
}
