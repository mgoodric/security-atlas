package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewClient_Credentials(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "key"), []byte("k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, keyFile, tokenFile, envKey, envToken, wantErr string
	}{
		{name: "key from env", envKey: "k"},
		{name: "key from a ~/ file", keyFile: "~/key"},
		{name: "token from env", envToken: "t"},
		{name: "token file beats the key env", tokenFile: filepath.Join(dir, "key"), envKey: "k"},
		{name: "nothing", wantErr: "ATLAS_API_KEY"},
		{name: "both files", keyFile: "~/key", tokenFile: "~/key", wantErr: "not both"},
		{name: "missing key file", keyFile: "~/absent", wantErr: "API key file not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(envAPIKey, tc.envKey)
			t.Setenv(envBearer, tc.envToken)
			client, err := newClient("http://localhost:8080", tc.keyFile, tc.tokenFile)
			if tc.wantErr == "" {
				if err != nil || client == nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v; want %q", err, tc.wantErr)
			}
		})
	}
}
