package main

import (
	"errors"
	"testing"
)

func TestAppDSN(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env     map[string]string
		want    string
		wantErr error
	}{
		"no database":       {env: map[string]string{}},
		"app only":          {env: map[string]string{"DATABASE_URL_APP": "a"}, want: "a"},
		"both":              {env: map[string]string{"DATABASE_URL_APP": "a", "DATABASE_URL": "m"}, want: "a"},
		"same string":       {env: map[string]string{"DATABASE_URL_APP": "a", "DATABASE_URL": "a"}, wantErr: errSameDSN},
		"app missing":       {env: map[string]string{"DATABASE_URL": "m"}, wantErr: errAppDSNRequired},
		"app set but empty": {env: map[string]string{"DATABASE_URL_APP": "", "DATABASE_URL": "m"}, wantErr: errAppDSNRequired},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := appDSN(func(k string) string { return tc.env[k] })
			if got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("appDSN = %q, %v; want %q, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
